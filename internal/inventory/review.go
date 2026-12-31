package inventory

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/daknoblo/MediaManager/internal/connectors/tmdb"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/titles"
)

// ReviewGroup is a set of unclear files whose names mean the same title.
type ReviewGroup struct {
	Kind   string
	Title  string
	Year   int
	Reason string
	// The title if it is known and only the episode is missing.
	Known  string
	TMDBID int64
	Files  []*domain.File
	Size   int64
}

// First names the group in addresses.
func (g ReviewGroup) First() int64 { return g.Files[0].ID }

// ReviewList is one page of unclear files.
type ReviewList struct {
	Groups []*ReviewGroup
	Total  int // files
	Number int
	Pages  int
}

const reviewPerPage = 25

// spoken is the year to look for: that of the file itself, if it has one.
func spoken(f *domain.File) int { return cmp.Or(f.Name.OwnYear, f.Name.Year) }

func reviewGroups(files []*domain.File) []*ReviewGroup {
	index := map[string]*ReviewGroup{}
	var out []*ReviewGroup
	for _, f := range files {
		if !unclear(f) {
			continue
		}
		key := strings.Join([]string{string(f.Name.Kind), strings.ToLower(f.Name.Title), strconv.Itoa(f.Name.Year), strconv.Itoa(f.Name.OwnYear), f.Reason}, "\x00")
		if f.Name.Title == "" {
			key += "\x00" + strconv.FormatInt(f.ID, 10)
		}
		g := index[key]
		if g == nil {
			g = &ReviewGroup{Kind: kindOf(f.Name.Kind), Title: f.Name.Title, Year: spoken(f), Reason: f.Reason, Known: f.TitleName, TMDBID: f.TMDBID}
			index[key] = g
			out = append(out, g)
		}
		g.Files = append(g.Files, f)
		g.Size += f.Size
	}
	slices.SortStableFunc(out, func(a, b *ReviewGroup) int { return cmp.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)) })
	return out
}

// Review lists files nobody but a person can assign.
func (s *Service) Review(ctx context.Context, actor domain.Actor, page int) (ReviewList, error) {
	if !actor.Can(domain.LibraryView) {
		return ReviewList{}, domain.ErrForbidden
	}
	v, err := s.view(ctx, actor)
	if err != nil {
		return ReviewList{}, err
	}
	groups := reviewGroups(v.files)
	out := ReviewList{Total: v.totals.Review, Pages: max(1, (len(groups)+reviewPerPage-1)/reviewPerPage)}
	out.Number = max(1, min(page, out.Pages))
	from := (out.Number - 1) * reviewPerPage
	out.Groups = groups[from:min(len(groups), from+reviewPerPage)]
	return out, nil
}

// Unclear returns all groups of files nobody but a person can assign.
func (s *Service) Unclear(ctx context.Context, actor domain.Actor) ([]*ReviewGroup, error) {
	if !actor.Can(domain.LibraryView) {
		return nil, domain.ErrForbidden
	}
	v, err := s.view(ctx, actor)
	if err != nil {
		return nil, err
	}
	return reviewGroups(v.files), nil
}

// Candidate is a title a file can be assigned to.
type Candidate struct {
	Kind   string
	TMDBID int64
	Name   string
	Year   int
	Poster string
}

// Choice is what a person needs to assign files.
type Choice struct {
	File  *domain.File
	Same  int // files with the same title that are unclear as well
	Kind  string
	Query string
	// Beside is how many unclear files lie in the same directory, and Dir what it is called.
	Beside  int
	Dir     string
	Results []Candidate
	// Failed says that TMDB could not be asked.
	Failed string
}

// Choose looks up titles for a file. An empty query uses what its name says.
func (s *Service) Choose(ctx context.Context, actor domain.Actor, id int64, kind, query string) (Choice, error) {
	if !actor.Can(domain.Sort) {
		return Choice{}, domain.ErrForbidden
	}
	v, err := s.view(ctx, actor)
	if err != nil {
		return Choice{}, err
	}
	f := v.byID[id]
	if f == nil || f.Role == domain.RoleOther {
		return Choice{}, domain.ErrNotFound
	}
	out := Choice{File: f, Kind: kind, Query: strings.TrimSpace(query)}
	if out.Kind != media.MediaMovie && out.Kind != media.MediaSeries {
		out.Kind = kindOf(f.Name.Kind)
	}
	for _, g := range reviewGroups(v.files) {
		if slices.Contains(g.Files, f) {
			out.Same = len(g.Files)
		}
	}
	out.Beside, out.Dir = len(beside(v.files, f)), dirName(f)
	if out.Query == "" {
		out.Query = f.Name.Title
	}
	if out.Query == "" {
		return out, nil
	}
	settings := s.cfg.Get()
	if settings.TMDB.APIKey == "" {
		out.Failed = "notConfigured"
		return out, nil
	}
	if len(out.Query) > 200 {
		return out, ErrInvalid
	}
	asking, done, err := s.titles.Personal(ctx, actor.UserID, 2)
	if err != nil {
		out.Failed = "busy"
		return out, nil
	}
	defer done()
	typ := media.Movie
	if out.Kind == media.MediaSeries {
		typ = media.Series
	}
	for _, f := range s.finders(settings)[:1] {
		results, err := f.SearchTitles(asking, typ, out.Query)
		if err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			out.Failed = "busy"
			return out, nil
		}
		out.Results = candidates(out.Kind, results, spoken(out.File))
	}
	return out, nil
}

func candidates(kind string, results []tmdb.MediaResult, year int) []Candidate {
	var out []Candidate
	for _, r := range results[:min(len(results), 12)] {
		at, _ := strconv.Atoi(r.Year())
		out = append(out, Candidate{Kind: kind, TMDBID: r.ID, Name: r.DisplayTitle(), Year: at, Poster: r.PosterPath})
	}
	slices.SortStableFunc(out, func(a, b Candidate) int {
		switch {
		case year > 0 && a.Year == year && b.Year != year:
			return -1
		case year > 0 && b.Year == year && a.Year != year:
			return 1
		}
		return 0
	})
	return out
}

// Decision says what files are.
type Decision struct {
	File int64
	// Same applies it to all unclear files with the same title.
	Same bool
	// Beside applies it to all unclear files in the same directory.
	Beside bool
	// Named is a title TMDB does not know, instead of a number.
	Named  *Named
	Ignore bool // it is no title
	Reset  bool // decide automatically again
	Kind   string
	TMDBID int64
	// Season and Episodes replace what the name says, if Number is set.
	Number   bool
	Season   int
	Episodes []int
}

const maxEpisode = 5000

// Assign records what a person says about files and returns how many it were.
func (s *Service) Assign(ctx context.Context, actor domain.Actor, d Decision) (int, error) {
	if !actor.Can(domain.Sort) {
		return 0, domain.ErrForbidden
	}
	v, err := s.view(ctx, actor)
	if err != nil {
		return 0, err
	}
	f := v.byID[d.File]
	if f == nil || f.Role == domain.RoleOther {
		return 0, domain.ErrNotFound
	}
	files := []*domain.File{f}
	if d.Same {
		for _, g := range reviewGroups(v.files) {
			if slices.Contains(g.Files, f) {
				files = g.Files
			}
		}
	}
	if d.Beside {
		files = beside(v.files, f)
	}
	var before []*domain.File
	for _, f := range files {
		if media.Own(f.TMDBID) {
			before = append(before, f)
		}
	}
	if d.Reset {
		if err := s.store.ForgetAssignment(ctx, fileIDs(files)); err != nil {
			return 0, err
		}
		return len(files), errors.Join(s.left(ctx, before), s.after(ctx, f, true))
	}
	if d.Named != nil {
		n, err := s.assignNamed(ctx, actor, files, d)
		if err != nil {
			return 0, err
		}
		return n, errors.Join(s.left(ctx, before), s.after(ctx, f, false))
	}
	var title *media.Title
	if !d.Ignore {
		if (d.Kind != media.MediaMovie && d.Kind != media.MediaSeries) || d.TMDBID <= 0 {
			return 0, ErrInvalid
		}
		if title, err = s.library.Confirm(ctx, d.Kind, d.TMDBID); err != nil {
			if errors.Is(err, titles.ErrNotFound) {
				return 0, domain.ErrNotFound
			}
			return 0, err
		}
	}
	list := make([]store.Assignment, 0, len(files))
	for _, f := range files {
		a := store.Assignment{FileID: f.ID, Season: max(0, f.Name.Season), Episodes: f.Name.Episodes}
		switch {
		case d.Ignore || d.Kind == media.MediaMovie:
			a.Season, a.Episodes = 0, nil
		case d.Number && len(files) == 1:
			if !validNumbers(d) {
				return 0, ErrInvalid
			}
			a.Season, a.Episodes = d.Season, d.Episodes
		case f.Name.Season < 0 || len(f.Name.Episodes) == 0:
			if len(files) == 1 {
				return 0, ErrInvalid // a file of a series without a number helps nobody
			}
			continue
		}
		list = append(list, a)
	}
	if len(list) == 0 {
		return 0, ErrInvalid
	}
	if err := s.store.AssignFiles(ctx, title, list); err != nil {
		return 0, err
	}
	return len(list), errors.Join(s.left(ctx, before), s.after(ctx, f, false))
}

// assignNamed gives files a title TMDB does not know. Those of a series without a number get
// the next ones in the order of their names.
func (s *Service) assignNamed(ctx context.Context, actor domain.Actor, files []*domain.File, d Decision) (int, error) {
	if d.Named.Kind == media.MediaMovie && len(files) > 1 {
		return 0, ErrNumbers
	}
	if d.Number && !validNumbers(d) {
		return 0, ErrInvalid
	}
	t, err := s.Name(ctx, actor, *d.Named, slices.ContainsFunc(files, func(f *domain.File) bool { return f.AdminOnly }))
	if err != nil {
		return 0, err
	}
	var list []store.Assignment
	switch {
	case t.Kind == media.MediaMovie:
		list = []store.Assignment{{FileID: files[0].ID}}
	case d.Number && len(files) == 1:
		list = []store.Assignment{{FileID: files[0].ID, Season: d.Season, Episodes: d.Episodes}}
	default:
		taken, err := s.Numbers(ctx, actor, *t)
		if err != nil {
			return 0, err
		}
		list = numbered(files, taken)
	}
	return len(list), s.store.AssignFiles(ctx, t, list)
}

func validNumbers(d Decision) bool {
	return d.Season >= 0 && d.Season <= maxEpisode && len(d.Episodes) > 0 && !slices.ContainsFunc(d.Episodes, func(n int) bool { return n < 1 || n > maxEpisode })
}

// left notes that files do not belong any more to the titles TMDB does not know they had.
func (s *Service) left(ctx context.Context, before []*domain.File) error {
	var err error
	for _, f := range before {
		err = errors.Join(err, s.store.LeaveOwn(ctx, f.TMDBID, []int64{f.ID}))
	}
	return err
}

// after passes a decision on to the rest of the application.
func (s *Service) after(ctx context.Context, f *domain.File, again bool) error {
	s.forget()
	if err := s.publish(ctx); err != nil {
		return err
	}
	if !again {
		return nil
	}
	return s.enqueue(ctx, domain.Folder{ID: f.FolderID, AdminOnly: f.AdminOnly}, false)
}
