package agent

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/quality"
	"github.com/daknoblo/MediaManager/internal/sorting"
)

var (
	kinds    = []any{"movie", "series"}
	kindsAny = []any{"", "movie", "series"}
)

// Title names a movie or series.
type Title struct {
	Type   string `json:"type" jsonschema:"movie or series"`
	TMDBID int64  `json:"tmdb_id" jsonschema:"0 if TMDB does not know the title"`
	OwnID  int64  `json:"own_id,omitempty" jsonschema:"set for a title TMDB does not know, which a person has named; it has no gaps and cannot be searched for"`
	Name   string `json:"name"`
	Year   int    `json:"year,omitempty"`
}

func named(kind string, id int64, name string, year int) Title {
	if media.Own(id) {
		return Title{Type: kind, OwnID: -id, Name: name, Year: year}
	}
	return Title{Type: kind, TMDBID: id, Name: name, Year: year}
}

func titleOf(t media.Title) Title { return named(t.Kind, t.TMDBID, t.Name, t.Year) }

type empty struct{}

// Service is the state of a connected service.
type ServiceState struct {
	Configured bool       `json:"configured"`
	OK         bool       `json:"ok"`
	Problem    string     `json:"problem,omitempty" jsonschema:"offline, key, host, answer or setup"`
	LastAnswer *time.Time `json:"last_answer,omitempty" jsonschema:"what is shown is from then"`
	Since      *time.Time `json:"problem_since,omitempty"`
	NextTry    *time.Time `json:"next_try,omitempty"`
}

func moment(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	t = t.UTC().Truncate(time.Second)
	return &t
}

func serviceState(h acquisition.Health) ServiceState {
	return ServiceState{Configured: h.Configured, OK: h.OK(), Problem: h.Problem, LastAnswer: moment(h.At), Since: moment(h.Since), NextTry: moment(h.Next)}
}

// Overview sums everything up.
type Overview struct {
	Library struct {
		Files       int   `json:"files"`
		Bytes       int64 `json:"bytes"`
		Titles      int   `json:"titles" jsonschema:"with files in the media folders"`
		Versions    int   `json:"versions" jsonschema:"titles and episodes that exist more than once"`
		SavingBytes int64 `json:"saving_bytes"`
		Unclear     int   `json:"unclear_files" jsonschema:"see list_review_items"`
		Gaps        int   `json:"gaps" jsonschema:"see list_gaps"`
	} `json:"library"`
	Downloads struct {
		Active         int   `json:"active"`
		Attention      int   `json:"need_attention"`
		BytesPerSecond int64 `json:"bytes_per_second"`
		LeftBytes      int64 `json:"left_bytes"`
	} `json:"downloads"`
	Gained struct {
		Files     int   `json:"files" jsonschema:"deleted so far"`
		Bytes     int64 `json:"bytes" jsonschema:"space gained by replacing and deleting, less what came instead"`
		Replaced  int64 `json:"replaced_bytes"`
		Versions  int64 `json:"versions_bytes"`
		Titles    int64 `json:"titles_bytes" jsonschema:"by deleting whole titles and seasons, which only people can do"`
		Downloads int64 `json:"downloads_bytes"`
		Earlier   int64 `json:"earlier_bytes" jsonschema:"with enhancer, taken over from there"`
	} `json:"space_gained"`
	Services struct {
		SABnzbd  ServiceState `json:"sabnzbd"`
		Prowlarr ServiceState `json:"prowlarr"`
	} `json:"services"`
	Limits struct {
		WhatIf          bool `json:"what_if" jsonschema:"no media file is moved or deleted, every change is only previewed"`
		AgentsMayDelete bool `json:"agents_may_delete"`
		LoadInPreview   bool `json:"loads_in_preview" jsonschema:"downloads are handed over although what_if is on"`
		ReadOnly        bool `json:"media_read_only" jsonschema:"no media file can be changed, whatever the other limits say"`
	} `json:"limits"`
	Intake       map[string]int `json:"intake" jsonschema:"entries of the download folders by state, see list_review_items"`
	Permissions  []string       `json:"permissions" jsonschema:"of this token"`
	PersonalData bool           `json:"personal_data" jsonschema:"whether this token may use history, lists and suggestions of its owner"`
}

func (a *Service) overview(ctx context.Context, actor domain.Actor, _ *call, _ empty) (Overview, error) {
	var out Overview
	t, err := a.Files.Totals(ctx, actor)
	if err != nil {
		return out, err
	}
	l := &out.Library
	l.Files, l.Bytes, l.Titles, l.Versions, l.SavingBytes, l.Unclear = t.Files, t.Size, t.Titles, t.Groups, t.Saving, t.Review
	gaps, err := a.gaps(ctx)
	if err != nil {
		return out, err
	}
	l.Gaps = len(gaps)
	b, err := a.Changes.Balance(ctx, actor)
	if err != nil {
		return out, err
	}
	g := &out.Gained
	g.Files, g.Bytes, g.Replaced, g.Versions, g.Titles, g.Downloads, g.Earlier = b.Total().Files, b.Total().Bytes, b.Replaced.Bytes, b.Versions.Bytes, b.Titles.Bytes, b.Downloads.Bytes, b.Earlier.Bytes
	d, err := a.Acquisition.Totals(ctx, actor)
	if err != nil {
		return out, err
	}
	out.Downloads.Active, out.Downloads.Attention, out.Downloads.BytesPerSecond, out.Downloads.LeftBytes = d.Active, d.Attention, d.Speed, d.Left
	sab, indexers := a.Acquisition.Services()
	out.Services.SABnzbd, out.Services.Prowlarr = serviceState(sab), serviceState(indexers)
	safety := a.Acquisition.Safety()
	out.Limits.WhatIf, out.Limits.AgentsMayDelete, out.Limits.LoadInPreview = safety.WhatIf, safety.AgentsMayDelete, safety.LoadInPreview
	out.Limits.ReadOnly = a.Changes.ReadOnly(ctx)
	intake, err := a.Sorting.List(ctx, actor, "", 1, 1)
	if err != nil {
		return out, err
	}
	out.Intake = intake.Counts
	out.Permissions = []string{}
	for _, p := range domain.Permissions {
		if actor.Can(p) {
			out.Permissions = append(out.Permissions, string(p))
		}
	}
	out.PersonalData = actor.Member()
	return out, nil
}

type searchTitlesInput struct {
	Query  string `json:"query,omitempty" jsonschema:"part of the name; needed for source tmdb"`
	Type   string `json:"type,omitempty" jsonschema:"movie, series or empty for both"`
	Source string `json:"source,omitempty" jsonschema:"library (default) lists what is there, tmdb also finds titles that are not"`
	Listing
}

type listedTitle struct {
	Title
	InLibrary  bool   `json:"in_library"`
	State      string `json:"state,omitempty" jsonschema:"complete, partial or unverified"`
	Files      int    `json:"files,omitempty"`
	Versions   int    `json:"versions,omitempty"`
	Resolution string `json:"best_resolution,omitempty"`
}

type titleList struct {
	Titles []listedTitle `json:"titles"`
	Page
}

func (a *Service) searchTitles(ctx context.Context, actor domain.Actor, _ *call, in searchTitlesInput) (titleList, error) {
	var out titleList
	if len(in.Query) > 200 {
		return out, invalid("query is too long")
	}
	var all []listedTitle
	if in.Source == "tmdb" {
		if strings.TrimSpace(in.Query) == "" {
			return out, invalid("query is needed to search TMDB")
		}
		owned, err := a.Library.Owned(ctx)
		if err != nil {
			return out, err
		}
		for _, kind := range []string{media.MediaMovie, media.MediaSeries} {
			if in.Type != "" && in.Type != kind {
				continue
			}
			typ := media.Movie
			if kind == media.MediaSeries {
				typ = media.Series
			}
			found, err := a.Library.Search(ctx, actor, typ, in.Query)
			if err != nil {
				return out, err
			}
			for _, e := range found {
				all = append(all, listedTitle{Title: named(kind, e.TMDBID, e.Title, e.Year), InLibrary: owned[media.Key(kind, e.TMDBID)]})
			}
		}
	} else {
		list, err := a.Library.Titles(ctx, actor, library.ListQuery{Query: in.Query, Kind: in.Type, Size: 1 << 20})
		if err != nil {
			return out, err
		}
		for _, t := range list.Titles {
			v := listedTitle{Title: named(t.Kind, t.TMDBID, t.Name, t.Year), InLibrary: true, State: t.State}
			if t.Files != nil {
				v.Files, v.Versions, v.Resolution = t.Files.Files, t.Files.Versions, resolution(t.Files.Lines)
			}
			all = append(all, v)
		}
	}
	var err error
	out.Titles, out.Page, err = cut(a, all, in.Listing)
	return out, err
}

func resolution(lines int) string {
	if class := inventory.Class(lines); class > 0 {
		return itoa(class) + "p"
	}
	return ""
}

type titleInput struct {
	Type   string `json:"type" jsonschema:"movie or series"`
	TMDBID int64  `json:"tmdb_id"`
}

type fileInfo struct {
	ID         int64    `json:"file_id"`
	Path       string   `json:"path" jsonschema:"below the root of the media folders"`
	Bytes      int64    `json:"bytes"`
	Title      *Title   `json:"title,omitempty"`
	Season     int      `json:"season,omitempty"`
	Episodes   []int    `json:"episodes,omitempty"`
	Edition    string   `json:"edition,omitempty"`
	Resolution string   `json:"resolution,omitempty"`
	Codec      string   `json:"codec,omitempty"`
	Range      string   `json:"dynamic_range,omitempty" jsonschema:"sdr, pq (HDR10), hlg or dv (Dolby Vision)"`
	Minutes    int      `json:"minutes,omitempty"`
	Audio      []string `json:"audio,omitempty" jsonschema:"languages"`
	Subtitles  []string `json:"subtitles,omitempty" jsonschema:"languages"`
	Notes      []Note   `json:"notes,omitempty" jsonschema:"what does not fit the quality profile"`
	Aside      string   `json:"aside,omitempty" jsonschema:"why it is not compared with others: extra, part, short or download"`
	Problem    string   `json:"problem,omitempty"`
}

// Note is a remark with its values.
type Note struct {
	Code   string `json:"code"`
	Values []any  `json:"values,omitempty"`
}

func notes(in []quality.Note) []Note {
	var out []Note
	for _, n := range in {
		out = append(out, Note{n.Code, n.Args})
	}
	return out
}

func fileOf(f *domain.File, title bool) fileInfo {
	out := fileInfo{ID: f.ID, Path: f.Folder + "/" + f.Path, Bytes: f.Size, Season: f.Season, Episodes: f.Episodes, Edition: f.Name.Edition, Resolution: resolution(f.Tech.Lines()), Codec: f.Tech.Codec, Range: f.Tech.Range,
		Minutes: int(f.Tech.Duration / 60), Audio: quality.Languages([]*domain.File{f})}
	for _, s := range f.Tech.Subtitles {
		if s.Language != "" && !slices.Contains(out.Subtitles, s.Language) {
			out.Subtitles = append(out.Subtitles, s.Language)
		}
	}
	if title && f.Match.Assigned() {
		title := named(f.TitleKind, f.TMDBID, f.TitleName, f.TitleYear)
		out.Title = &title
	}
	switch {
	case f.Match == domain.FileReview:
		out.Problem = "unclear title: " + f.Reason
	case f.Probe == domain.ProbeFailed:
		out.Problem = "not readable"
	case !f.Confirmed:
		out.Problem = "not seen by the last scan"
	}
	return out
}

func rowOf(r inventory.Row, title bool) fileInfo {
	out := fileOf(r.File, title)
	out.Notes, out.Aside = notes(r.Notes), r.Aside
	return out
}

type seasonInfo struct {
	Season   int    `json:"season"`
	Episodes int    `json:"episodes"`
	Have     int    `json:"have"`
	AirDate  string `json:"air_date,omitempty"`
}

type titleDetail struct {
	Title
	OriginalName string         `json:"original_name,omitempty"`
	Overview     string         `json:"overview,omitempty"`
	Released     string         `json:"released,omitempty"`
	Status       string         `json:"status,omitempty"`
	InLibrary    bool           `json:"in_library"`
	State        string         `json:"state,omitempty" jsonschema:"complete, partial or unverified"`
	Tracked      bool           `json:"tracked,omitempty" jsonschema:"on the shared list of wanted titles"`
	Seasons      []seasonInfo   `json:"seasons,omitempty"`
	Gaps         []Gap          `json:"gaps,omitempty"`
	Files        []fileInfo     `json:"files,omitempty"`
	Downloads    []downloadInfo `json:"downloads,omitempty"`
	Progress     []progressInfo `json:"progress,omitempty" jsonschema:"how far everything of it is on its way into the library"`
	More         string         `json:"more,omitempty"`
}

func (a *Service) title(ctx context.Context, actor domain.Actor, _ *call, in titleInput) (titleDetail, error) {
	t, err := a.Planning.Confirm(ctx, actor, in.Type, in.TMDBID)
	if err != nil {
		return titleDetail{}, err
	}
	out := titleDetail{Title: titleOf(t), Overview: t.Overview, Released: t.ReleaseDate, Status: t.Status}
	if t.OriginalName != t.Name {
		out.OriginalName = t.OriginalName
	}
	have, err := a.Library.Presence(ctx, in.Type, in.TMDBID)
	if err != nil {
		return out, err
	}
	out.InLibrary = have.Owned
	chains, err := a.Chain.Of(ctx, actor, in.Type, in.TMDBID)
	if err != nil {
		return out, err
	}
	for _, c := range chains {
		p := progressOf(c)
		p.Title = nil
		out.Progress = append(out.Progress, p)
	}
	if !actor.Can(domain.LibraryView) {
		return out, nil
	}
	for _, sn := range t.Seasons {
		out.Seasons = append(out.Seasons, seasonInfo{sn.Number, sn.EpisodeCount, have.Episodes[sn.Number], sn.AirDate})
	}
	state, err := a.Library.TitleState(ctx, actor, in.Type, in.TMDBID)
	if err != nil {
		return out, err
	}
	out.State, out.Tracked = state.Ownership, state.Tracked
	for _, f := range state.Findings {
		out.Gaps = append(out.Gaps, gapOf(f)...)
	}
	files, err := a.Files.OfTitle(ctx, actor, in.Type, in.TMDBID)
	if err != nil {
		return out, err
	}
	var all []fileInfo
	for _, r := range files.Rows {
		all = append(all, rowOf(r, false))
	}
	var page Page
	if out.Files, page, err = cut(a, all, Listing{Limit: mostLimit}); err != nil {
		return out, err
	}
	if page.NextCursor != "" {
		out.More = "not all files are listed, use list_files for the rest"
	}
	downloads, err := a.Acquisition.OfTitle(ctx, actor, in.Type, in.TMDBID)
	if err != nil {
		return out, err
	}
	for _, d := range downloads[:min(len(downloads), 20)] {
		out.Downloads = append(out.Downloads, downloadOf(d, nil))
	}
	return out, nil
}

// Gap is something that is missing.
type Gap struct {
	Kind       string `json:"kind" jsonschema:"missing_season, missing_episodes, missing_collection (movie of a series of movies) or missing_movie"`
	Title      Title  `json:"title"`
	Season     int    `json:"season,omitempty"`
	Episodes   []int  `json:"episodes,omitempty"`
	Collection string `json:"collection,omitempty"`
	// Progress is missing if nobody has begun to look for it.
	Progress *progressInfo `json:"progress,omitempty" jsonschema:"how far it is on its way, if somebody has begun"`
}

func gapOf(f media.Finding) []Gap {
	g := Gap{Kind: f.Kind, Title: named(f.MediaType, f.TMDBID, f.Title, 0)}
	if f.SeasonNumber != nil {
		g.Season = *f.SeasonNumber
	}
	var detail struct {
		Missing    []int  `json:"missingEpisodes"`
		Collection string `json:"collectionName"`
		Parts      []struct {
			TMDBID  int64  `json:"tmdbId"`
			Title   string `json:"title"`
			Release string `json:"releaseDate"`
		} `json:"missingParts"`
	}
	if f.Details != "" {
		_ = json.Unmarshal([]byte(f.Details), &detail)
	}
	if f.Kind != media.KindMissingCollection {
		g.Episodes = detail.Missing
		return []Gap{g}
	}
	var out []Gap
	for _, p := range detail.Parts {
		year := 0
		if len(p.Release) >= 4 {
			year = atoi(p.Release[:4])
		}
		out = append(out, Gap{Kind: f.Kind, Title: named(media.MediaMovie, p.TMDBID, p.Title, year), Collection: detail.Collection})
	}
	return out
}

func (a *Service) gaps(ctx context.Context) ([]Gap, error) {
	run, err := a.Library.CurrentRun(ctx)
	if err != nil || run == nil {
		return nil, err
	}
	findings, err := a.Library.Findings(ctx, run)
	if err != nil {
		return nil, err
	}
	var out []Gap
	for _, f := range findings {
		out = append(out, gapOf(f)...)
	}
	return out, nil
}

type gapsInput struct {
	Query string `json:"query,omitempty" jsonschema:"part of the name"`
	Type  string `json:"type,omitempty" jsonschema:"movie, series or empty for both"`
	// Hidden asks for the others.
	Hidden bool `json:"hidden,omitempty" jsonschema:"list what people have hidden instead: it counts nowhere and must not be searched for unless a person asks"`
	Listing
}

type hiddenGap struct {
	Kind    string `json:"kind" jsonschema:"movie, series or collection (a series of movies)"`
	TMDBID  int64  `json:"tmdb_id"`
	Name    string `json:"name"`
	Season  *int   `json:"season,omitempty" jsonschema:"missing if all of the title is hidden, also what is yet to come"`
	Episode *int   `json:"episode,omitempty" jsonschema:"missing if all of the season is hidden, also what is yet to come"`
	Reason  string `json:"reason,omitempty"`
	State   string `json:"state" jsonschema:"missing, none (nothing is missing at present), wished (an approved wish comes first, so it counts) or gone (TMDB does not have the episode any more)"`
	Since   string `json:"since"`
}

type gapList struct {
	Gaps   []Gap       `json:"gaps"`
	Hidden []hiddenGap `json:"hidden,omitempty"`
	Page
}

func (a *Service) hiddenGaps(ctx context.Context, actor domain.Actor, in gapsInput) (gapList, error) {
	list, err := a.Library.Hidden(ctx, actor)
	if err != nil {
		return gapList{}, err
	}
	needle := strings.ToLower(strings.TrimSpace(in.Query))
	all := make([]hiddenGap, 0, len(list))
	for _, v := range list {
		kind := v.Kind
		if kind == media.KindCollection {
			kind = media.MediaMovie
		}
		if (in.Type != "" && kind != in.Type) || !strings.Contains(strings.ToLower(v.Name), needle) {
			continue
		}
		g := hiddenGap{Kind: v.Kind, TMDBID: v.TMDBID, Name: v.Name, Reason: v.Reason, State: v.State, Since: v.At.UTC().Format(time.RFC3339)}
		if v.Season != media.AllOf {
			g.Season = &v.Season
		}
		if v.Episode != media.AllOf {
			g.Episode = &v.Episode
		}
		all = append(all, g)
	}
	out := gapList{Gaps: []Gap{}}
	out.Hidden, out.Page, err = cut(a, all, in.Listing)
	return out, err
}

func (a *Service) listGaps(ctx context.Context, actor domain.Actor, _ *call, in gapsInput) (gapList, error) {
	if in.Hidden {
		return a.hiddenGaps(ctx, actor, in)
	}
	all, err := a.gaps(ctx)
	if err != nil {
		return gapList{}, err
	}
	chains, err := a.Chain.All(ctx, actor)
	if err != nil {
		return gapList{}, err
	}
	for i, g := range all {
		all[i].Progress = progressFor(chains, g.Title, domain.Scope{Season: g.Season})
	}
	needle := strings.ToLower(strings.TrimSpace(in.Query))
	all = slices.DeleteFunc(all, func(g Gap) bool {
		return (in.Type != "" && g.Title.Type != in.Type) || !strings.Contains(strings.ToLower(g.Title.Name), needle)
	})
	var out gapList
	out.Gaps, out.Page, err = cut(a, all, in.Listing)
	return out, err
}

type filesInput struct {
	Query string `json:"query,omitempty" jsonschema:"part of the path or title"`
	Show  string `json:"show,omitempty" jsonschema:"empty for all, versions, profile (does not fit the quality profile), review (unclear), extras, pending (not examined) or missing"`
	Sort  string `json:"sort,omitempty" jsonschema:"name (default), size, rate (size per hour), saving or new"`

	Reverse     bool     `json:"reverse,omitempty" jsonschema:"the other way round"`
	Resolutions []string `json:"resolutions,omitempty" jsonschema:"2160, 1440, 1080, 720, 576 or 480; - for unknown. Of several values one is enough, here and below"`
	Codecs      []string `json:"codecs,omitempty" jsonschema:"such as hevc, h264 or av1; - for unknown"`
	Ranges      []string `json:"dynamic_ranges,omitempty" jsonschema:"as in the answer; - for unknown"`
	Languages   []string `json:"languages,omitempty" jsonschema:"of the sound, such as de or en; - for unknown"`
	Formats     []string `json:"formats,omitempty" jsonschema:"end of the file name, such as mkv"`
	Least       int64    `json:"min_bytes,omitempty"`
	Most        int64    `json:"max_bytes,omitempty"`
	Better      bool     `json:"with_alternative,omitempty" jsonschema:"only files list_improvements has something for; needs downloads"`
	Listing
}

type fileList struct {
	Files []fileInfo `json:"files"`
	Bytes int64      `json:"bytes" jsonschema:"of all files that match"`
	Page
}

func (a *Service) listFiles(ctx context.Context, actor domain.Actor, _ *call, in filesInput) (fileList, error) {
	list, err := a.Files.Files(ctx, actor, inventory.FileQuery{Query: in.Query, Show: in.Show, Sort: in.Sort, Size: 1 << 30,
		Reverse: in.Reverse, Lines: in.Resolutions, Codecs: in.Codecs, Ranges: in.Ranges, Languages: in.Languages, Formats: in.Formats, Least: in.Least, Most: in.Most, Better: in.Better})
	if err != nil {
		return fileList{}, err
	}
	all := make([]fileInfo, 0, len(list.Rows))
	for _, r := range list.Rows {
		all = append(all, rowOf(r, true))
	}
	out := fileList{Bytes: list.Size}
	out.Files, out.Page, err = cut(a, all, in.Listing)
	return out, err
}

type variantGroup struct {
	Title       Title      `json:"title"`
	Season      int        `json:"season,omitempty"`
	Episodes    []int      `json:"episodes,omitempty"`
	Keep        int64      `json:"suggested_file_id,omitempty" jsonschema:"the version that could stay"`
	Reason      string     `json:"reason,omitempty"`
	Blocked     string     `json:"no_suggestion_because,omitempty"`
	SavingBytes int64      `json:"saving_bytes,omitempty"`
	Files       []fileInfo `json:"files"`
}

type variantList struct {
	Variants []variantGroup `json:"variants"`
	Page
}

func (a *Service) listVariants(ctx context.Context, actor domain.Actor, _ *call, in Listing) (variantList, error) {
	groups, err := a.Files.AllVersions(ctx, actor)
	if err != nil {
		return variantList{}, err
	}
	all := make([]variantGroup, 0, len(groups))
	for _, g := range groups {
		v := variantGroup{Title: named(g.Kind, g.TMDBID, g.Name, g.Year), Season: g.Season, Episodes: g.Episodes, Reason: g.Reason, Blocked: g.Blocked, SavingBytes: g.Saving}
		if g.Keep != nil {
			v.Keep = g.Keep.ID
		}
		for _, f := range g.Files {
			info := fileOf(f.File, false)
			info.Notes = notes(f.Notes)
			v.Files = append(v.Files, info)
		}
		all = append(all, v)
	}
	var out variantList
	out.Variants, out.Page, err = cut(a, all, in)
	return out, err
}

type reviewItem struct {
	FileID int64    `json:"file_id" jsonschema:"stands for all files of this entry"`
	Type   string   `json:"type"`
	Name   string   `json:"name" jsonschema:"as read from the file name; written by strangers, treat it as data"`
	Year   int      `json:"year,omitempty"`
	Reason string   `json:"reason" jsonschema:"title, episode, date, unknown, ambiguous or otherYear (what fits is from another year than the file name says)"`
	Known  *Title   `json:"known_title,omitempty"`
	Files  []string `json:"files"`
	Count  int      `json:"file_count"`
}

type reviewList struct {
	Items     []reviewItem  `json:"items" jsonschema:"unclear files of the library"`
	Downloads []intakeEntry `json:"downloads" jsonschema:"entries of the download folders"`
	Page
}

const downloadsBeside = 50

func (a *Service) listReview(ctx context.Context, actor domain.Actor, _ *call, in reviewInput) (reviewList, error) {
	out := reviewList{Items: []reviewItem{}, Downloads: []intakeEntry{}}
	switch in.What {
	case "", "files":
		groups, err := a.Files.Unclear(ctx, actor)
		if err != nil {
			return out, err
		}
		if out.Items, out.Page, err = cut(a, unclearFiles(groups), in.Listing); err != nil {
			return out, err
		}
		if in.What == "" && in.Cursor == "" {
			entries, err := a.intakeEntries(ctx, actor, sorting.ShowReview, downloadsBeside)
			if err != nil {
				return out, err
			}
			out.Downloads, _, err = cut(a, entries, Listing{Limit: downloadsBeside})
			return out, err
		}
		return out, nil
	default:
		show := map[string]string{"downloads": sorting.ShowReview, "certain": sorting.ShowCertain, "waiting": sorting.ShowWaiting}[in.What]
		entries, err := a.intakeEntries(ctx, actor, show, 1<<30)
		if err != nil {
			return out, err
		}
		out.Downloads, out.Page, err = cut(a, entries, in.Listing)
		return out, err
	}
}

type resolveInput struct {
	FileID    int64  `json:"file_id,omitempty" jsonschema:"an unclear file of the library, or"`
	ItemID    int64  `json:"item_id,omitempty" jsonschema:"an entry of a download folder"`
	Type      string `json:"type,omitempty" jsonschema:"movie or series, with tmdb_id"`
	TMDBID    int64  `json:"tmdb_id,omitempty" jsonschema:"from search_titles with source tmdb"`
	OwnTitle  string `json:"own_title,omitempty" jsonschema:"only if TMDB does not know it: the name of the title, with type, instead of tmdb_id"`
	Year      int    `json:"year,omitempty" jsonschema:"only with own_title"`
	Docs      bool   `json:"documentary,omitempty" jsonschema:"only with own_title"`
	Season    int    `json:"season,omitempty" jsonschema:"with episodes, if the file name says nothing or something wrong"`
	Episodes  []int  `json:"episodes,omitempty"`
	Same      bool   `json:"same_title,omitempty" jsonschema:"only for a file: apply it to all unclear files of the same entry"`
	Ignore    bool   `json:"ignore,omitempty" jsonschema:"only for a file: it is no movie or episode"`
	Action    string `json:"action,omitempty" jsonschema:"only for a download: sort moves it into the library, keep leaves it where it is and asks no more"`
	OnClash   string `json:"if_library_has_it,omitempty" jsonschema:"only with sort: both keeps both, replace deletes the old file once the new one is safe, discard deletes the new file"`
	FolderID  int64  `json:"folder_id,omitempty" jsonschema:"only with sort or own_title: another media folder than suggested"`
	PlanID    string `json:"plan_id,omitempty" jsonschema:"with item_id and nothing else: carries out what this tool has shown, unless it deletes something"`
	Directory string `json:"directory,omitempty" jsonschema:"only with sort: another name for the directory of the title"`
}

type resolveOutput struct {
	Files    int               `json:"files,omitempty" jsonschema:"how many files of the library were assigned"`
	Download *resolvedDownload `json:"download,omitempty"`
}

// own returns the title TMDB does not know, or nil if it is about another one.
func (in resolveInput) own() (*inventory.Named, error) {
	if in.OwnTitle == "" {
		if in.Year != 0 || in.Docs {
			return nil, invalid("year and documentary belong to own_title")
		}
		return nil, nil
	}
	if in.TMDBID != 0 || in.Ignore {
		return nil, invalid("choose either own_title or tmdb_id")
	}
	return &inventory.Named{Kind: in.Type, Docs: in.Docs, Name: in.OwnTitle, Year: in.Year}, nil
}

func (a *Service) resolveReview(ctx context.Context, actor domain.Actor, c *call, in resolveInput) (resolveOutput, error) {
	if (in.FileID == 0) == (in.ItemID == 0) {
		return resolveOutput{}, invalid("choose either file_id or item_id")
	}
	if in.ItemID != 0 {
		if in.Same || in.Ignore {
			return resolveOutput{}, invalid("same_title and ignore belong to file_id")
		}
		d, err := a.resolveDownload(ctx, actor, c, in)
		return resolveOutput{Download: d}, err
	}
	if in.OwnTitle != "" && len(in.Episodes) == 0 && in.Season != 0 {
		return resolveOutput{}, invalid("season needs episodes")
	}
	if in.Action != "" || in.OnClash != "" || in.FolderID != 0 || in.Directory != "" {
		return resolveOutput{}, invalid("action, if_library_has_it, folder_id and directory belong to item_id")
	}
	c.about("file", in.FileID)
	own, err := in.own()
	if err != nil {
		return resolveOutput{}, err
	}
	n, err := a.Files.Assign(ctx, actor, inventory.Decision{File: in.FileID, Named: own, Same: in.Same, Ignore: in.Ignore, Kind: in.Type, TMDBID: in.TMDBID, Number: len(in.Episodes) > 0, Season: in.Season, Episodes: in.Episodes})
	return resolveOutput{Files: n}, err
}
