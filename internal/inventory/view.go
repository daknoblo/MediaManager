package inventory

import (
	"cmp"
	"context"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/quality"
)

// viewAge is how long pages may be behind a running scan, which changes something
// every moment.
const viewAge = 4 * time.Second

// view is everything one kind of viewer may know about the files. Hidden files are
// left out before anything is counted or compared.
type view struct {
	version uint64
	mark    string // state of the downloads others must not hear about
	built   time.Time
	files   []*domain.File
	byID    map[int64]*domain.File
	folders map[int64]*folderCount
	groups  []*Group
	groupOf map[int64]*Group
	titles  map[string][]*domain.File
	profile quality.Profile
	totals  Totals
}

type folderCount struct {
	files, unconfirmed int
	size               int64
}

// Totals are the numbers above the lists.
type Totals struct {
	Files    int
	Size     int64
	Titles   int
	Review   int // files a person has to look at
	Pending  int // files that were not examined yet
	Groups   int // titles and episodes with several versions
	Saving   int64
	Suggests int // groups with a suggestion
}

// Group is a title or an episode that exists in several versions.
type Group struct {
	Kind      string
	TMDBID    int64
	Name      string
	Year      int
	Poster    string
	Season    int
	Episodes  []int
	Edition   string
	AdminOnly bool // at least one of the files is hidden from others
	quality.Suggestion
}

// forget drops what was derived from the files.
func (s *Service) forget() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.views)
}

// view returns what somebody may know. It is built at most once per change, and
// only every few seconds during a scan.
func (s *Service) view(ctx context.Context, actor domain.Actor) (*view, error) {
	hidden := actor.Administrator()
	s.mu.Lock()
	defer s.mu.Unlock()
	version := s.store.FilesVersion()
	var secret func(string, time.Time) bool
	mark := ""
	if !hidden && s.concealed != nil {
		var err error
		if secret, mark, err = s.concealed(ctx); err != nil {
			return nil, err
		}
	}
	if v := s.views[hidden]; v != nil && v.mark == mark && (v.version == version || (s.progress != nil && s.now().Sub(v.built) < viewAge)) {
		return v, nil
	}
	files, err := s.current(ctx)
	if err != nil {
		return nil, err
	}
	profile, err := s.profile(ctx)
	if err != nil {
		return nil, err
	}
	if !hidden {
		files = slices.DeleteFunc(files, func(f *domain.File) bool { return f.AdminOnly || (secret != nil && loadedInSecret(f, secret)) })
	}
	v := build(files, profile)
	v.version, v.mark, v.built = version, mark, s.now()
	s.views[hidden] = v
	return v, nil
}

// loadedInSecret reports whether a file lies in a download folder and belongs to a download only
// administrators may know about.
func loadedInSecret(f *domain.File, secret func(at string, since time.Time) bool) bool {
	if f.Role != domain.RoleDownload {
		return false
	}
	for at := f.Folder + "/" + f.Path; len(at) > len(f.Folder); at = path.Dir(at) {
		if secret(at, f.FirstSeen) {
			return true
		}
	}
	return false
}

func build(files []*domain.File, profile quality.Profile) *view {
	v := &view{files: files, byID: map[int64]*domain.File{}, folders: map[int64]*folderCount{}, groupOf: map[int64]*Group{}, titles: map[string][]*domain.File{}, profile: profile}
	for _, f := range files {
		v.byID[f.ID] = f
		n := v.folders[f.FolderID]
		if n == nil {
			n = &folderCount{}
			v.folders[f.FolderID] = n
		}
		n.files++
		n.size += f.Size
		v.totals.Files++
		v.totals.Size += f.Size
		if !f.Confirmed {
			n.unconfirmed++
		}
		if unclear(f) {
			v.totals.Review++
		}
		if f.Probe == domain.ProbeNone || f.Probe == domain.ProbeRetry {
			v.totals.Pending++
		}
		if f.Match.Assigned() && f.TMDBID != 0 {
			key := media.Key(f.TitleKind, f.TMDBID)
			v.titles[key] = append(v.titles[key], f)
		}
	}
	v.totals.Titles = len(v.titles)
	v.groups = versions(files, profile)
	for _, g := range v.groups {
		for _, f := range g.Files {
			v.groupOf[f.File.ID] = g
		}
		v.totals.Groups++
		v.totals.Saving += g.Saving
		if g.Keep != nil {
			v.totals.Suggests++
		}
	}
	return v
}

// Reasons why a file is no version of its title.
const (
	AsideExtra    = "extra"    // a sample, a trailer or an extra
	AsidePart     = "part"     // one of several parts
	AsideShort    = "short"    // much shorter than the title
	AsideDownload = "download" // not sorted into the library yet
)

// Aside returns why a file is not compared with others, or an empty string.
func Aside(f *domain.File) string {
	switch {
	case !f.Name.Kind.Main():
		return AsideExtra
	case f.Role == domain.RoleDownload:
		return AsideDownload
	case part(f):
		return AsidePart
	case f.TitleKind == media.MediaMovie && f.Runtime > 0 && f.Tech.Duration > 0 && f.Tech.Duration < float64(f.Runtime)*60/2:
		return AsideShort
	}
	return ""
}

// Whole reports whether a file was examined and is long enough for its title, so that
// another one can go because of it. Halves of a movie have many names, but only half the
// length. Episodes are often shorter than TMDB says.
func Whole(f *domain.File) bool {
	if f.Probe != domain.ProbeOK || f.Tech.Duration <= 0 || f.Size <= 0 {
		return false
	}
	least := 0.8
	if f.TitleKind == media.MediaSeries {
		least = 0.6
	}
	return f.Runtime <= 0 || f.Tech.Duration >= float64(f.Runtime*60*max(1, len(f.Episodes)))*least
}

// Instead reports whether a file can be the reason that another one goes. TMDB can be wrong
// about the length, so the files are compared with each other as well: by episode, because a
// single one can have a name that sounds like several.
func Instead(stays, goes *domain.File) bool {
	least := 0.9
	if stays.Runtime > 0 {
		least = 0.7
	}
	if len(stays.Episodes) > max(1, len(goes.Episodes)) && goes.Tech.Duration <= 0 {
		return false // nothing says whether it really has all of them
	}
	each := func(f *domain.File) float64 { return f.Tech.Duration / float64(max(1, len(f.Episodes))) }
	return Whole(stays) && stays.Tech.Duration >= goes.Tech.Duration*least && each(stays) >= each(goes)*least
}

// part reports whether a file is only a piece of a movie. "Example Part 2" is one if
// the title it was assigned to does not contain the number.
func part(f *domain.File) bool {
	return f.Name.Part > 0 || (f.Name.Kind == domain.FileMovie && f.Name.MaybePart > 0 && f.TitleName != "" && !naming.Same(f.TitleName, f.Name.Title))
}

// versions finds files with the same content: the same movie or the same episodes in
// the same cut. Titles TMDB does not know never take part: nobody knows how long they are or
// how many episodes there are, so nothing may be deleted because of them.
func versions(files []*domain.File, profile quality.Profile) []*Group {
	index := map[string][]*domain.File{}
	var order []string
	for _, f := range files {
		if !f.Match.Assigned() || f.TMDBID <= 0 || !f.Role.Library() || Aside(f) != "" {
			continue
		}
		key := media.Key(f.TitleKind, f.TMDBID) + "\x00" + f.Name.Edition
		if f.TitleKind == media.MediaSeries {
			if len(f.Episodes) == 0 {
				continue
			}
			key += "\x00" + strconv.Itoa(f.Season)
			for _, n := range f.Episodes {
				key += "," + strconv.Itoa(n)
			}
		}
		if index[key] == nil {
			order = append(order, key)
		}
		index[key] = append(index[key], f)
	}
	var out []*Group
	for _, key := range order {
		for _, list := range byYear(withoutHalves(index[key])) {
			out = append(out, grouped(list, profile))
		}
	}
	slices.SortStableFunc(out, func(a, b *Group) int {
		return cmp.Or(cmp.Compare(b.Saving, a.Saving), cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(a.Season, b.Season), slices.Compare(a.Episodes, b.Episodes))
	})
	return out
}

// byYear splits files that were taken for the same into those whose names agree about the
// year, and leaves out what is alone. If two of them contradict each other, nobody knows
// which of them a file without a year belongs to.
func byYear(files []*domain.File) [][]*domain.File {
	some := func(f *domain.File, in []*domain.File, apart func(a, b *domain.File) bool) bool {
		return slices.ContainsFunc(in, func(o *domain.File) bool { return apart(f, o) })
	}
	named := func(a, b *domain.File) bool { return naming.Apart(Places(a), Places(b)) }
	disputed := slices.ContainsFunc(files, func(f *domain.File) bool { return some(f, files, named) })
	var sets [][]*domain.File
	for _, f := range files {
		if disputed && !some(f, files, named) {
			continue
		}
		at := slices.IndexFunc(sets, func(set []*domain.File) bool { return !some(f, set, Contradict) })
		if at < 0 {
			sets = append(sets, nil)
			at = len(sets) - 1
		}
		sets[at] = append(sets[at], f)
	}
	return slices.DeleteFunc(sets, func(set []*domain.File) bool { return len(set) < 2 })
}

// Contradict reports whether two files are no versions of each other, whatever they are
// assigned to: their names speak of different years, or only one of them speaks of another
// year than their title, or they are different cuts.
func Contradict(a, b *domain.File) bool {
	return naming.Apart(Places(a), Places(b)) || Foreign(a) != Foreign(b) || Cut(a) != Cut(b)
}

// Cut returns the cut of a file, also if only an earlier name speaks of it.
func Cut(f *domain.File) string { return cmp.Or(f.Name.Edition, naming.Cut(f.Origins...)) }

// Places returns where a file is and where it was before it was sorted. A download often has
// its year only in the name of its directory, which the library replaces by that of the title.
func Places(f *domain.File) []string { return append([]string{f.Folder + "/" + f.Path}, f.Origins...) }

// Foreign reports whether a file speaks of another year than its title, or did before.
func Foreign(f *domain.File) bool {
	return slices.ContainsFunc(append([]string{f.Path}, f.Origins...), func(at string) bool {
		return naming.Foreign(at, f.TitleYear, f.TitleName, f.TitleOriginal)
	})
}

// Misplaced reports whether nothing may be deleted because of a file: it is not certain which
// title it is.
func Misplaced(f *domain.File) bool { return naming.Misplaced(f) }

// BlockedTitle says that it is not certain whether one of the versions is this title at all.
const BlockedTitle = "otherTitle"

func grouped(list []*domain.File, profile quality.Profile) *Group {
	f := list[0]
	group := &Group{Kind: f.TitleKind, TMDBID: f.TMDBID, Name: f.TitleName, Year: f.TitleYear, Poster: f.Poster, Edition: f.Name.Edition, Suggestion: profile.Suggest(list)}
	if f.TitleKind == media.MediaSeries {
		group.Season, group.Episodes = f.Season, f.Episodes
	}
	if slices.ContainsFunc(list, naming.Misplaced) || naming.Differ(list) {
		group.Keep, group.Reason, group.Blocked, group.Saving = nil, "", BlockedTitle, 0
		for i := range group.Files {
			group.Files[i].Extra = nil
		}
	}
	group.AdminOnly = slices.ContainsFunc(list, func(f *domain.File) bool { return f.AdminOnly })
	return group
}

// HalvesOf returns files whose places only differ in the number of a part, such as
// "CD1/film.avi" and "CD2/film.avi", whatever else was made of their names.
func HalvesOf(files []*domain.File) map[*domain.File]bool {
	var paths []string
	for _, f := range files {
		paths = append(paths, f.Folder+"/"+f.Path)
	}
	halves, out := naming.Halves(paths), map[*domain.File]bool{}
	for _, f := range files {
		if halves[f.Folder+"/"+f.Path] {
			out[f] = true
		}
	}
	return out
}

// withoutHalves removes files that turn out to be parts of the same episode: their
// names differ in the number of a part.
func withoutHalves(files []*domain.File) []*domain.File {
	numbers := map[int]bool{}
	for _, f := range files {
		if f.Name.Kind == domain.FileEpisode && f.Name.MaybePart > 0 {
			numbers[f.Name.MaybePart] = true
		}
	}
	halves := HalvesOf(files)
	return slices.DeleteFunc(slices.Clone(files), func(f *domain.File) bool { return (len(numbers) > 1 && f.Name.MaybePart > 0) || halves[f] })
}

// Views of the list of files.
const (
	ShowAll      = ""
	ShowReview   = "review"   // a person has to look at them
	ShowVersions = "versions" // they exist more than once
	ShowProfile  = "profile"  // they do not fit the profile
	ShowPending  = "pending"  // not examined, or without success
	ShowExtras   = "extras"
	ShowMissing  = "missing" // nobody knows whether they are still there
)

// Orders of the list of files.
const (
	SortName  = "name"
	SortSize  = "size"
	SortRate  = "rate" // size per hour
	SortSaved = "saving"
	SortNew   = "new"
)

// FileQuery selects files.
type FileQuery struct {
	Query   string
	Folders []int64
	Library bool // no downloads and nothing else
	Show    string
	// One of several values is enough. None is what is not known.
	Lines     []string // classes of resolution
	Codecs    []string
	Ranges    []string
	Languages []string
	Formats   []string // ends of names
	Least     int64    // bytes
	Most      int64    // 0 for no limit
	Better    bool     // the indexers have something smaller or better
	Sort      string
	Reverse   bool
	Page      int
	Size      int // files per page, 0 for the usual number
}

const filesPerPage = 50

// Row is a file in a list.
type Row struct {
	*domain.File
	Notes    []quality.Note // what does not fit the profile
	Aside    string
	Versions int   // how many files have the same content
	Suggest  bool  // the suggested one of them
	Saving   int64 // by keeping the suggested one instead of this file
	// Misplaced is set if it is not certain that it is the title it is assigned to.
	Misplaced bool
}

// Rate is the size per hour, or 0.
func Rate(f *domain.File) int64 {
	if f.Tech.Duration < 60 {
		return 0
	}
	return int64(float64(f.Size) / f.Tech.Duration * 3600)
}

// FileList is one page of files.
type FileList struct {
	Query    FileQuery
	Rows     []Row
	Total    int
	Size     int64
	Pages    int
	Totals   Totals
	Folders  []FolderState
	Lines    []string
	Codecs   []string
	Ranges   []string
	Language []string
	Formats  []string
	Better   bool // somebody may ask for what the indexers have
	Progress *Progress
	Failed   int // files that could not be examined
}

func (v *view) row(f *domain.File) Row {
	r := Row{File: f, Aside: Aside(f), Misplaced: naming.Misplaced(f)}
	if f.Probe == domain.ProbeOK && r.Aside == "" && f.Name.Kind.Main() {
		r.Notes = v.profile.Check(f, nil)
	}
	if g := v.groupOf[f.ID]; g != nil {
		r.Versions = len(g.Files)
		r.Suggest = g.Keep == f
		if g.Keep != nil && g.Keep != f {
			r.Saving = f.Size
		}
	}
	return r
}

// Class reduces a height to the usual names of resolutions.
func Class(lines int) int {
	for _, h := range []int{2160, 1440, 1080, 720, 576} {
		if lines*100 >= h*95 {
			return h
		}
	}
	if lines > 0 {
		return 480
	}
	return 0
}

// Files lists files somebody may see.
func (s *Service) Files(ctx context.Context, actor domain.Actor, q FileQuery) (FileList, error) {
	if !actor.Can(domain.LibraryView) {
		return FileList{}, domain.ErrForbidden
	}
	v, err := s.view(ctx, actor)
	if err != nil {
		return FileList{}, err
	}
	folders, err := s.folderStates(ctx, actor)
	if err != nil {
		return FileList{}, err
	}
	q.Query = strings.TrimSpace(q.Query)
	out := FileList{Totals: v.totals, Folders: folders, Progress: s.Progress(actor)}
	needle := strings.ToLower(q.Query)
	lines, codecs, ranges, languages, formats := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	var better map[int64]bool
	out.Better = s.alternatives != nil && actor.Can(domain.Download)
	if q.Better = q.Better && out.Better; q.Better {
		if better, err = s.alternatives(ctx, actor); err != nil {
			return FileList{}, err
		}
	}
	var rows []Row
	for _, f := range v.files {
		lines[linesOf(f)], codecs[cmp.Or(f.Tech.Codec, None)], ranges[cmp.Or(f.Tech.Range, None)], formats[Format(f)] = true, true, true, true
		for _, l := range languagesOf(f) {
			languages[l] = true
		}
		if f.Probe == domain.ProbeFailed || f.Probe == domain.ProbeRetry {
			out.Failed++
		}
		if !q.matches(f) || (q.Better && !better[f.ID]) ||
			(needle != "" && !strings.Contains(strings.ToLower(f.Folder+"/"+f.Path), needle) && !strings.Contains(strings.ToLower(f.TitleName), needle)) {
			continue
		}
		r := v.row(f)
		if !shown(r, q.Show) {
			continue
		}
		rows = append(rows, r)
		out.Size += f.Size
	}
	by := func(a, b Row) int { return 0 }
	switch q.Sort {
	case SortSize:
		by = func(a, b Row) int { return cmp.Compare(b.Size, a.Size) }
	case SortRate:
		by = func(a, b Row) int { return cmp.Compare(Rate(b.File), Rate(a.File)) }
	case SortSaved:
		by = func(a, b Row) int { return cmp.Compare(b.Saving, a.Saving) }
	case SortNew:
		by = func(a, b Row) int { return b.FirstSeen.Compare(a.FirstSeen) }
	default:
		q.Sort = SortName
	}
	slices.SortStableFunc(rows, by)
	if q.Reverse {
		slices.Reverse(rows)
	}
	size := filesPerPage
	if q.Size > 0 {
		size = q.Size
	}
	out.Total, out.Pages = len(rows), max(1, (len(rows)+size-1)/size)
	q.Page = max(1, min(q.Page, out.Pages))
	out.Query = q
	from := (q.Page - 1) * size
	out.Rows = rows[from:min(len(rows), from+size)]
	out.Lines, out.Codecs, out.Ranges, out.Language, out.Formats = values(lines), values(codecs), values(ranges), values(languages), values(formats)
	slices.SortStableFunc(out.Lines, func(a, b string) int { return cmp.Compare(numeric(b), numeric(a)) })
	return out, nil
}

// values returns what there is, with what is not known at the end.
func values(set map[string]bool) []string {
	unknown := set[None]
	delete(set, None)
	out := slices.Sorted(maps.Keys(set))
	if unknown {
		out = append(out, None)
	}
	return out
}

func numeric(text string) int {
	n, err := strconv.Atoi(text)
	if err != nil {
		return 0
	}
	return n
}

// unclear reports whether a person has to say what a file is. Downloads are asked about
// when they are sorted, and not twice.
func unclear(f *domain.File) bool {
	return f.Match == domain.FileReview && f.Role != domain.RoleDownload
}

func shown(r Row, show string) bool {
	switch show {
	case ShowReview:
		return unclear(r.File)
	case ShowVersions:
		return r.Versions > 1
	case ShowProfile:
		return len(r.Notes) > 0
	case ShowPending:
		return r.Probe != domain.ProbeOK
	case ShowExtras:
		return r.Aside != "" && r.Aside != AsideDownload
	case ShowMissing:
		return !r.Confirmed
	default:
		return true
	}
}

// Totals returns the numbers of all files somebody may see.
func (s *Service) Totals(ctx context.Context, actor domain.Actor) (Totals, error) {
	if !actor.Can(domain.LibraryView) {
		return Totals{}, domain.ErrForbidden
	}
	v, err := s.view(ctx, actor)
	if err != nil {
		return Totals{}, err
	}
	return v.totals, nil
}

// FileDetail is one file with everything known about it.
type FileDetail struct {
	Row
	Group  *Group
	Others []Row // further files of the same title
}

// File returns one file. Hidden files do not exist for others.
func (s *Service) File(ctx context.Context, actor domain.Actor, id int64) (FileDetail, error) {
	if !actor.Can(domain.LibraryView) {
		return FileDetail{}, domain.ErrForbidden
	}
	v, err := s.view(ctx, actor)
	if err != nil {
		return FileDetail{}, err
	}
	f := v.byID[id]
	if f == nil {
		return FileDetail{}, domain.ErrNotFound
	}
	out := FileDetail{Row: v.row(f), Group: v.groupOf[id]}
	if f.Match.Assigned() {
		for _, o := range v.titles[media.Key(f.TitleKind, f.TMDBID)] {
			if o != f && len(out.Others) < 200 && (f.TitleKind == media.MediaMovie || (o.Season == f.Season && slices.ContainsFunc(o.Episodes, func(n int) bool { return slices.Contains(f.Episodes, n) }))) {
				out.Others = append(out.Others, v.row(o))
			}
		}
	}
	return out, nil
}

// TitleFiles is what the media folders have of one title.
type TitleFiles struct {
	Rows   []Row
	Groups []*Group
	Size   int64
	Saving int64
}

// OfTitle returns the files of a title somebody may see.
func (s *Service) OfTitle(ctx context.Context, actor domain.Actor, kind string, id int64) (TitleFiles, error) {
	var out TitleFiles
	if !actor.Can(domain.LibraryView) {
		return out, domain.ErrForbidden
	}
	v, err := s.view(ctx, actor)
	if err != nil {
		return out, err
	}
	for _, f := range v.titles[media.Key(kind, id)] {
		out.Rows = append(out.Rows, v.row(f))
		out.Size += f.Size
	}
	slices.SortStableFunc(out.Rows, func(a, b Row) int {
		return cmp.Or(cmp.Compare(a.Season, b.Season), slices.Compare(a.Episodes, b.Episodes), cmp.Compare(a.Name.Edition, b.Name.Edition), cmp.Compare(path.Dir(a.Path), path.Dir(b.Path)))
	})
	for _, g := range v.groups {
		if g.Kind == kind && g.TMDBID == id {
			out.Groups = append(out.Groups, g)
			out.Saving += g.Saving
		}
	}
	return out, nil
}

// Unit is a movie or a season everybody who views the library may see.
type Unit struct {
	Kind   string
	TMDBID int64
	Season int // 0 for movies
	Size   int64
	Files  int
	Ready  bool // all files are there for certain and were examined
}

// Units returns what releases can be compared with, movies and seasons. Hidden folders never
// take part, whoever asks.
func (s *Service) Units(ctx context.Context) ([]Unit, error) {
	v, err := s.view(ctx, domain.AnyoneActor())
	if err != nil {
		return nil, err
	}
	at := map[Unit]int{}
	var out []Unit
	for _, f := range v.files {
		if !f.Match.Assigned() || f.TMDBID <= 0 || !f.Role.Library() || Aside(f) != "" || (f.TitleKind == media.MediaSeries && f.Season <= 0) {
			continue
		}
		key := Unit{Kind: f.TitleKind, TMDBID: f.TMDBID}
		if f.TitleKind == media.MediaSeries {
			key.Season = f.Season
		}
		i, ok := at[key]
		if !ok {
			i = len(out)
			at[key], out = i, append(out, key)
			out[i].Ready = true
		}
		out[i].Size += f.Size
		out[i].Files++
		out[i].Ready = out[i].Ready && f.Probe == domain.ProbeOK && f.Confirmed
	}
	return out, nil
}

// Summaries tells the list of titles what the media folders have.
func (s *Service) Summaries(ctx context.Context, actor domain.Actor) (map[string]library.FileSummary, error) {
	if !actor.Can(domain.LibraryView) {
		return nil, domain.ErrForbidden
	}
	v, err := s.view(ctx, actor)
	if err != nil {
		return nil, err
	}
	secret := func(string, time.Time) bool { return false }
	if s.concealed != nil {
		if of, _, err := s.concealed(ctx); err != nil {
			return nil, err
		} else if of != nil {
			secret = of
		}
	}
	out := make(map[string]library.FileSummary, len(v.titles))
	for key, files := range v.titles {
		f := files[0]
		sum := library.FileSummary{Kind: f.TitleKind, TMDBID: f.TMDBID, Name: f.TitleName, Year: f.TitleYear, Poster: f.Poster, Files: len(files), Hidden: true}
		for _, f := range files {
			// What is not sorted yet is no secret, unless it was loaded for a hidden folder.
			sum.Hidden = sum.Hidden && (f.AdminOnly || loadedInSecret(f, secret))
			if lines := f.Tech.Lines(); lines > sum.Lines {
				sum.Lines, sum.Range = lines, f.Tech.Range
			}
		}
		out[key] = sum
	}
	for _, g := range v.groups {
		key := media.Key(g.Kind, g.TMDBID)
		sum := out[key]
		sum.Versions++
		out[key] = sum
	}
	return out, nil
}

// VersionList is one page of titles that exist more than once.
type VersionList struct {
	Groups  []*Group
	Advice  map[string]Advice // by signature of the group
	Number  int
	Pages   int
	Totals  Totals
	Profile quality.Profile
	AI      string // name of the service that can be asked, empty if none
}

const groupsPerPage = 20

// AllVersions returns every title and episode that exists more than once, those with
// the largest saving first.
func (s *Service) AllVersions(ctx context.Context, actor domain.Actor) ([]*Group, error) {
	if !actor.Can(domain.LibraryView) {
		return nil, domain.ErrForbidden
	}
	v, err := s.view(ctx, actor)
	if err != nil {
		return nil, err
	}
	return v.groups, nil
}

// Versions lists titles and episodes that exist more than once, those with the
// largest saving first.
func (s *Service) Versions(ctx context.Context, actor domain.Actor, page int) (VersionList, error) {
	return s.VersionsOf(ctx, actor, "", 0, page)
}

// VersionsOf is the same for a single title, or for all of them without a number.
func (s *Service) VersionsOf(ctx context.Context, actor domain.Actor, kind string, id int64, page int) (VersionList, error) {
	if !actor.Can(domain.LibraryView) {
		return VersionList{}, domain.ErrForbidden
	}
	v, err := s.view(ctx, actor)
	if err != nil {
		return VersionList{}, err
	}
	groups := v.groups
	if id > 0 {
		groups = slices.DeleteFunc(slices.Clone(groups), func(g *Group) bool { return g.Kind != kind || g.TMDBID != id })
	}
	out := VersionList{Totals: v.totals, Profile: v.profile, Pages: max(1, (len(groups)+groupsPerPage-1)/groupsPerPage), AI: s.adviser(v.profile)}
	out.Number = max(1, min(page, out.Pages))
	from := (out.Number - 1) * groupsPerPage
	out.Groups = groups[from:min(len(groups), from+groupsPerPage)]
	out.Advice, err = s.adviceFor(ctx, out.Groups)
	return out, err
}

// Hidden says what must stay with administrators. Other services use it to leave out
// what would give it away; it is never shown.
type Hidden struct {
	Titles  map[string]bool // that only exist in hidden folders
	folders []string
}

// Inside reports whether a path below the root is in a hidden folder.
func (h Hidden) Inside(file string) bool {
	return slices.ContainsFunc(h.folders, func(folder string) bool { return strings.EqualFold(file, folder) || inside(file, folder) })
}

// Named reports whether a path that is not below the root contains the name of a hidden
// folder: another program may have the same folders, or a part of them, somewhere else.
func (h Hidden) Named(dir string) bool {
	in := "/" + strings.ToLower(strings.Trim(dir, "/")) + "/"
	return slices.ContainsFunc(h.folders, func(folder string) bool {
		return strings.Contains(in, "/"+strings.ToLower(path.Base(folder))+"/")
	})
}

// Hidden returns what is hidden from everybody who is not an administrator.
func (s *Service) Hidden(ctx context.Context) (Hidden, error) {
	out := Hidden{Titles: map[string]bool{}}
	folders, err := s.store.Folders(ctx)
	if err != nil {
		return out, err
	}
	for _, f := range folders {
		if f.AdminOnly {
			out.folders = append(out.folders, f.Path)
		}
	}
	if len(out.folders) == 0 {
		return out, nil
	}
	all, err := s.Summaries(ctx, domain.SystemActor())
	if err != nil {
		return out, err
	}
	owned, err := s.library.Owned(ctx)
	if err != nil {
		return out, err
	}
	for key, sum := range all {
		if sum.Hidden && !owned[key] {
			out.Titles[key] = true
		}
	}
	return out, nil
}

// Known returns every file somebody may know about, as the last scan has found them.
func (s *Service) Known(ctx context.Context, actor domain.Actor) ([]*domain.File, error) {
	if !actor.Can(domain.LibraryView) {
		return nil, domain.ErrForbidden
	}
	v, err := s.view(ctx, actor)
	if err != nil {
		return nil, err
	}
	return v.files, nil
}
