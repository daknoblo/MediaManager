package web

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/i18n"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/quality"
	"github.com/daknoblo/MediaManager/internal/releases"
)

// Feedback says how the last change went.
type Feedback struct {
	Done  string // one of FilesDone
	Error string
}

// FilesDone are the codes of successful changes.
var FilesDone = []string{"scanning", "cancelled", "assigned", "asked", "saved", "folderAdded", "folderSaved", "folderRemoved", "accepted", "named"}

// FilesData is the model of the list of files.
type FilesData struct {
	Layout   Layout
	List     inventory.FileList
	Feedback Feedback
	Root     string
}

// url builds the address of the list with one change to the query.
func (d FilesData) url(change func(*inventory.FileQuery)) string {
	q := d.List.Query
	q.Page = 0
	change(&q)
	return filesURL(q)
}

// LibraryFolders is the value of the filter for folders that means every library.
const LibraryFolders = "library"

func filesURL(q inventory.FileQuery) string {
	out := url.Values{}
	set := func(name string, values ...string) {
		for _, v := range values {
			if v != "" {
				out.Add(name, v)
			}
		}
	}
	set("q", q.Query)
	if q.Library {
		set("folder", LibraryFolders)
	}
	for _, id := range q.Folders {
		set("folder", strconv.FormatInt(id, 10))
	}
	set("show", q.Show)
	set("lines", q.Lines...)
	set("codec", q.Codecs...)
	set("range", q.Ranges...)
	set("language", q.Languages...)
	set("format", q.Formats...)
	set("min", gigabytes(q.Least))
	set("max", gigabytes(q.Most))
	if q.Better {
		set("better", "1")
	}
	if q.Sort != inventory.SortName {
		set("sort", q.Sort)
	}
	if q.Reverse {
		set("reverse", "1")
	}
	set("page", number(q.Page))
	if len(out) == 0 {
		return "/files"
	}
	return "/files?" + out.Encode()
}

// gigabytes is a size the way the filter takes it.
func gigabytes(bytes int64) string {
	if bytes <= 0 {
		return ""
	}
	return strconv.FormatFloat(float64(bytes)/1e9, 'f', -1, 64)
}

// facet is a filter with several values of which one is enough.
type facet struct {
	param   string
	title   string
	options []facetOption
	chosen  int
}

type facetOption struct {
	value, label string
	chosen       bool
	without      string // the address without this value
}

func (d FilesData) facets() []facet {
	t, q := d.Layout.T, d.List.Query
	var out []facet
	add := func(param, title string, values, chosen []string, name func(string) string, set func(*inventory.FileQuery, []string)) {
		f := facet{param: param, title: title}
		for _, v := range chosen {
			if !slices.Contains(values, v) {
				values = append(slices.Clone(values), v) // nothing has it any more, but it still filters
			}
		}
		for _, v := range values {
			o := facetOption{value: v, label: name(v), chosen: slices.Contains(chosen, v)}
			if v == inventory.None {
				o.label = t.T("storage.unknown")
			}
			if o.chosen {
				f.chosen++
				o.without = d.url(func(q *inventory.FileQuery) {
					set(q, slices.DeleteFunc(slices.Clone(chosen), func(c string) bool { return c == v }))
				})
			}
			f.options = append(f.options, o)
		}
		if len(f.options) > 0 {
			out = append(out, f)
		}
	}
	names := map[string]string{LibraryFolders: t.T("files.onlyLibraries")}
	folders := []string{LibraryFolders}
	for _, f := range d.List.Folders {
		id := strconv.FormatInt(f.ID, 10)
		names[id] = f.Path
		folders = append(folders, id)
	}
	var in []string
	if q.Library {
		in = append(in, LibraryFolders)
	}
	for _, id := range q.Folders {
		if v := strconv.FormatInt(id, 10); names[v] != "" {
			in = append(in, v)
		}
	}
	add("folder", t.T("files.folder"), folders, in, func(v string) string { return names[v] }, func(q *inventory.FileQuery, list []string) {
		q.Library, q.Folders = slices.Contains(list, LibraryFolders), nil
		for _, v := range list {
			if id, err := strconv.ParseInt(v, 10, 64); err == nil {
				q.Folders = append(q.Folders, id)
			}
		}
	})
	add("lines", t.T("files.resolution"), d.List.Lines, q.Lines, linesName, func(q *inventory.FileQuery, list []string) { q.Lines = list })
	add("codec", t.T("files.codec"), d.List.Codecs, q.Codecs, codecText, func(q *inventory.FileQuery, list []string) { q.Codecs = list })
	add("range", t.T("files.range"), d.List.Ranges, q.Ranges, rangeText, func(q *inventory.FileQuery, list []string) { q.Ranges = list })
	add("language", t.T("files.language"), d.List.Language, q.Languages, func(v string) string { return languageText(t, v) }, func(q *inventory.FileQuery, list []string) { q.Languages = list })
	add("format", t.T("files.format"), d.List.Formats, q.Formats, strings.ToUpper, func(q *inventory.FileQuery, list []string) { q.Formats = list })
	return out
}

// active are the filters in force, each with the address without it.
func (d FilesData) active() []facetOption {
	t, q := d.Layout.T, d.List.Query
	var out []facetOption
	for _, f := range d.facets() {
		for _, o := range f.options {
			if o.chosen {
				out = append(out, o)
			}
		}
	}
	if q.Least > 0 {
		out = append(out, facetOption{label: t.T("files.from", sizeText(t, q.Least)), without: d.url(func(q *inventory.FileQuery) { q.Least = 0 })})
	}
	if q.Most > 0 {
		out = append(out, facetOption{label: t.T("files.upTo", sizeText(t, q.Most)), without: d.url(func(q *inventory.FileQuery) { q.Most = 0 })})
	}
	if q.Better {
		out = append(out, facetOption{label: t.T("files.better"), without: d.url(func(q *inventory.FileQuery) { q.Better = false })})
	}
	return out
}

func (d FilesData) page(n int) string {
	return d.url(func(q *inventory.FileQuery) { q.Page = n })
}

func (d FilesData) filtered() bool {
	q := d.List.Query
	return q.Query != "" || q.Show != "" || len(d.active()) > 0
}

// FileData is the model of one file.
type FileData struct {
	Layout   Layout
	Loading  bool // searching for releases is set up
	Detail   inventory.FileDetail
	Feedback Feedback
}

// FileReviewData is the model of unclear files.
type FileReviewData struct {
	Layout   Layout
	List     inventory.ReviewList
	Feedback Feedback
}

// ChooseTitleData is the model of the search for the title of a file.
type ChooseTitleData struct {
	Layout   Layout
	Choice   inventory.Choice
	Feedback Feedback
}

// DifferencesData is the model of what servers and folders disagree about.
type DifferencesData struct {
	Layout Layout
	List   []library.Difference
	// Conflicts are files the media server takes for a title of another year.
	Conflicts []inventory.Conflict
}

func (d DifferencesData) section(pick func(library.Difference) bool) []library.Difference {
	var out []library.Difference
	for _, v := range d.List {
		if pick(v) {
			out = append(out, v)
		}
	}
	return out
}

// VersionsData is the model of titles that exist more than once.
type VersionsData struct {
	Layout   Layout
	List     inventory.VersionList
	Title    string // only this one, as TitleChoice writes it
	Feedback Feedback
	AIReady  bool
	Azure    bool
}

func (d VersionsData) address(page int) string {
	q := url.Values{"page": {strconv.Itoa(page)}}
	if d.Title != "" {
		q.Set("title", d.Title)
	}
	return "/versions?" + q.Encode()
}

// versionsOf is where the versions of one title are.
func versionsOf(kind string, id int64) string {
	return "/versions?" + url.Values{"title": {TitleChoice(kind, id)}}.Encode()
}

// waiting reports whether an answer of the language model is still to come.
func (d VersionsData) waiting() bool {
	for _, a := range d.List.Advice {
		if a.State == inventory.AdviceAsked {
			return true
		}
	}
	return false
}

// QualityData is the model of the quality profile.
type QualityData struct {
	Layout   Layout
	Profile  quality.Profile
	Feedback Feedback
	Service  string // the AI service, empty if none is set up
}

// FoldersData is the model of the media folders.
type FoldersData struct {
	Layout   Layout
	List     inventory.FolderList
	Browser  inventory.Browser
	Choose   string // directory whose role is being chosen
	Progress *inventory.Progress
	Feedback Feedback
}

func browseURL(path string) string {
	return link("/folders", "path", path) + "#browser"
}

// crumbs are the steps from the root to a directory.
func crumbs(path string) []inventory.Place {
	var out []inventory.Place
	at := ""
	for part := range strings.SplitSeq(path, "/") {
		if part != "" {
			at = strings.TrimPrefix(at+"/"+part, "/")
			out = append(out, inventory.Place{Name: part, Path: at})
		}
	}
	return out
}

// Administrator reports whether the viewer is an administrator.
func Administrator(ctx context.Context) bool {
	return domain.UserActor(viewer(ctx).User).Administrator()
}

func decimal(t *i18n.Translator, v float64, digits int) string {
	s := strconv.FormatFloat(v, 'f', digits, 64)
	if t.Locale() == "de" {
		s = strings.Replace(s, ".", ",", 1)
	}
	return s
}

// sizeText renders a size the way drives are sold.
func sizeText(t *i18n.Translator, bytes int64) string {
	switch b := float64(bytes); {
	case b >= 1e12:
		return decimal(t, b/1e12, 2) + " TB"
	case b >= 1e9:
		return decimal(t, b/1e9, 1) + " GB"
	case b >= 1e6:
		return decimal(t, b/1e6, 0) + " MB"
	default:
		return decimal(t, b/1e3, 0) + " kB"
	}
}

func lengthText(seconds float64) string {
	minutes := int(seconds/60 + 0.5)
	if minutes < 60 {
		return fmt.Sprintf("%d min", minutes)
	}
	return fmt.Sprintf("%d h %02d min", minutes/60, minutes%60)
}

func rateText(t *i18n.Translator, bits int64) string {
	if bits >= 1e6 {
		return decimal(t, float64(bits)/1e6, 1) + " Mbit/s"
	}
	return decimal(t, float64(bits)/1e3, 0) + " kbit/s"
}

func linesText(lines int) string {
	switch c := inventory.Class(lines); c {
	case 0:
		return ""
	case 2160:
		return "4K"
	case 480:
		return "SD"
	default:
		return strconv.Itoa(c) + "p"
	}
}

var codecNames = map[string]string{"h264": "H.264", "hevc": "HEVC", "av1": "AV1", "vp9": "VP9", "vp8": "VP8", "mpeg4": "MPEG-4", "mpeg2video": "MPEG-2", "mpeg1video": "MPEG-1", "vc1": "VC-1",
	"wmv3": "WMV", "msmpeg4v3": "DivX 3", "aac": "AAC", "ac3": "Dolby Digital", "eac3": "Dolby Digital Plus", "truehd": "Dolby TrueHD", "dts": "DTS", "flac": "FLAC", "opus": "Opus", "mp3": "MP3", "vorbis": "Vorbis",
	"subrip": "SRT", "ass": "ASS", "hdmv_pgs_subtitle": "PGS", "dvd_subtitle": "VobSub", "mov_text": "MP4", "webvtt": "WebVTT", "dvb_subtitle": "DVB"}

func codecText(codec string) string {
	if name, ok := codecNames[codec]; ok {
		return name
	}
	if strings.HasPrefix(codec, "pcm_") {
		return "PCM"
	}
	return strings.ToUpper(codec)
}

func rangeText(r string) string {
	switch r {
	case domain.RangePQ:
		return "HDR10"
	case domain.RangeHLG:
		return "HLG"
	case domain.RangeDV:
		return "Dolby Vision"
	case domain.RangeSDR:
		return "SDR"
	default:
		return ""
	}
}

var spoken = []string{"de", "en", "fr", "es", "it", "ja", "ko", "zh", "nl", "pl", "pt", "ru", "sv", "da", "no", "fi", "tr"}

// languageText names a language in the language of the interface.
func languageText(t *i18n.Translator, code string) string {
	if slices.Contains(spoken, code) {
		return t.T("language." + code)
	}
	if code == "" {
		return t.T("language.unknown")
	}
	return strings.ToUpper(code)
}

func trackText(t *i18n.Translator, a domain.Track) string {
	parts := []string{languageText(t, a.Language)}
	codec := codecText(a.Codec)
	if a.Codec == "dts" && strings.HasPrefix(a.Profile, "DTS") {
		codec = a.Profile
	}
	if codec != "" {
		parts = append(parts, codec)
	}
	if a.Atmos {
		parts = append(parts, "Atmos")
	}
	switch a.Channels {
	case 0:
	case 1:
		parts = append(parts, "Mono")
	case 2:
		parts = append(parts, "Stereo")
	case 6:
		parts = append(parts, "5.1")
	case 8:
		parts = append(parts, "7.1")
	default:
		parts = append(parts, t.T("file.channels", a.Channels))
	}
	if a.Bitrate > 0 {
		parts = append(parts, rateText(t, a.Bitrate))
	}
	if a.Forced {
		parts = append(parts, t.T("file.forced"))
	}
	return strings.Join(parts, " · ")
}

// audioCodes lists the audio languages of a file.
func audioCodes(f *domain.File) string {
	return strings.ToUpper(strings.Join(quality.Languages([]*domain.File{f}), ", "))
}

// techBadges are the properties worth seeing at a glance.
func techBadges(f *domain.File) []string {
	var out []string
	for _, v := range []string{linesText(f.Tech.Lines()), codecText(f.Tech.Codec), rangeText(f.Tech.Range), audioCodes(f)} {
		if v != "" && v != "SDR" {
			out = append(out, v)
		}
	}
	return out
}

// sizeNotes are the codes of notes about a number of bytes.
var sizeNotes = []string{releases.Smaller, releases.Larger, releases.NotSmaller, releases.HardlySmall}

func noteText(t *i18n.Translator, n quality.Note) string {
	args := make([]any, len(n.Args))
	for i, a := range n.Args {
		args[i] = a
		s, ok := a.(string)
		if !ok {
			if bytes, isBytes := a.(int64); isBytes && slices.Contains(sizeNotes, n.Code) {
				args[i] = sizeText(t, bytes)
			}
			if v, isLines := a.(int); isLines && strings.HasSuffix(n.Code, "Height") {
				args[i] = linesText(v)
			}
			continue
		}
		switch {
		case strings.HasSuffix(n.Code, "Range"):
			if args[i] = rangeText(s); s == "" {
				args[i] = t.T("file.unknown")
			}
		case strings.HasSuffix(n.Code, "Language"), n.Code == quality.MoreSubtitles, n.Code == releases.OnlyWritten:
			args[i] = languageText(t, s)
		case n.Code == quality.OtherCodec:
			args[i] = codecText(s)
		}
	}
	return t.T("quality.note."+n.Code, args...)
}

var editions = []string{"directors", "extended", "theatrical", "unrated", "uncut", "final", "ultimate", "special", "imax", "openmatte", "3d", "black-white"}

func editionText(t *i18n.Translator, edition string) string {
	var out []string
	for code := range strings.SplitSeq(edition, "+") {
		if slices.Contains(editions, code) {
			out = append(out, t.T("edition."+code))
		} else if code != "" {
			out = append(out, code)
		}
	}
	return strings.Join(out, ", ")
}

// episodesText renders the episodes of a file: S01E02, S01E02–E04 or S01E02, E05.
func episodesText(season int, episodes []int) string {
	if len(episodes) == 0 {
		return ""
	}
	out := fmt.Sprintf("S%02dE%02d", season, episodes[0])
	for i := 1; i < len(episodes); i++ {
		end := i
		for end < len(episodes) && episodes[end] == episodes[end-1]+1 {
			end++
		}
		if end > i {
			out += fmt.Sprintf("–E%02d", episodes[end-1])
			i = end - 1
			continue
		}
		out += fmt.Sprintf(", E%02d", episodes[i])
	}
	return out
}

func pairsText(pairs [][2]int) string {
	bySeason := map[int][]int{}
	var seasons []int
	for _, p := range pairs {
		if bySeason[p[0]] == nil {
			seasons = append(seasons, p[0])
		}
		bySeason[p[0]] = append(bySeason[p[0]], p[1])
	}
	var out []string
	for _, s := range seasons {
		out = append(out, episodesText(s, bySeason[s]))
	}
	return strings.Join(out, "; ")
}

func fileTitle(f *domain.File) string {
	name := f.TitleName
	if name == "" {
		name = f.Name.Title
	}
	if f.TitleKind == media.MediaSeries {
		if text := episodesText(f.Season, f.Episodes); text != "" {
			name += " " + text
		}
	} else if f.TitleYear > 0 {
		name += " (" + strconv.Itoa(f.TitleYear) + ")"
	}
	return name
}

func groupName(g *inventory.Group) string {
	if g.Kind == media.MediaSeries {
		return g.Name + " " + episodesText(g.Season, g.Episodes)
	}
	if g.Year > 0 {
		return g.Name + " (" + strconv.Itoa(g.Year) + ")"
	}
	return g.Name
}

func filePath(id int64) string { return "/files/" + strconv.FormatInt(id, 10) }

func baseName(path string) string { return path[strings.LastIndexByte(path, '/')+1:] }

func fileState(t *i18n.Translator, f *domain.File) string {
	switch f.Probe {
	case domain.ProbeFailed:
		return t.T("file.failed." + f.ProbeError)
	case domain.ProbeRetry:
		return t.T("file.retry")
	case domain.ProbeNone:
		return t.T("file.pending")
	default:
		return ""
	}
}

// leftText renders the estimated rest of a scan.
func leftText(t *i18n.Translator, left time.Duration) string {
	switch {
	case left <= 0:
		return ""
	case left < time.Minute:
		return t.T("scan.lessThanAMinute")
	case left < 90*time.Minute:
		return t.T("scan.minutes", int(left.Round(time.Minute).Minutes()))
	default:
		return t.T("scan.hours", decimal(t, left.Hours(), 1))
	}
}
