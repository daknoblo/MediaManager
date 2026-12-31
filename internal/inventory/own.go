package inventory

import (
	"context"
	"errors"
	"path"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/titles"
)

// ErrNumbers reports a title that cannot be connected: a series needs the numbers of all
// episodes, and a movie is a single file.
var ErrNumbers = errors.New("the files do not fit this kind of title")

// Named is what a person says about a title TMDB does not know.
type Named struct {
	Kind string // media.MediaMovie or media.MediaSeries
	Docs bool   // a documentary, whatever kind it is
	Name string
	Year int // 0 if nobody knows
}

const longestTitle = 200

// Clean checks a title somebody typed. What stands for nothing visible is left out.
func (n Named) Clean() (Named, error) {
	n.Name = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && !unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) || r == unicode.ReplacementChar {
			return -1
		}
		return r
	}, norm.NFC.String(n.Name))), " ")
	if (n.Kind != media.MediaMovie && n.Kind != media.MediaSeries) || naming.Key(n.Name) == "" || len([]rune(n.Name)) > longestTitle || (n.Year != 0 && (n.Year < 1870 || n.Year > 2200)) {
		return n, ErrInvalid
	}
	return n, nil
}

// Name returns the title a person means, a new one unless there is one of this name already.
// concealed is set if it is about something only administrators may know about.
func (s *Service) Name(ctx context.Context, actor domain.Actor, n Named, concealed bool) (*media.Title, error) {
	if !actor.Can(domain.Sort) {
		return nil, domain.ErrForbidden
	}
	n, err := n.Clean()
	if err != nil {
		return nil, err
	}
	s.naming.Lock()
	defer s.naming.Unlock()
	known, err := s.store.OwnTitles(ctx)
	if err != nil {
		return nil, err
	}
	hidden, err := s.Hidden(ctx)
	if err != nil {
		return nil, err
	}
	for _, t := range known {
		// One that was only named for something hidden stays apart from what everybody may see.
		if t.Kind == n.Kind && t.Year == n.Year && naming.Same(t.Name, n.Name) && (concealed || (!t.Concealed && !hidden.Titles[t.Key()])) {
			return &t.Title, nil
		}
	}
	t, err := s.store.AddOwnTitle(ctx, media.Title{Kind: n.Kind, Docs: n.Docs, Name: n.Name, Year: n.Year}, concealed)
	return &t, err
}

// Recall returns the title somebody has named before that a file is called like, or nil. What
// only lies in hidden folders is left out unless all is set.
func (s *Service) Recall(ctx context.Context, n domain.FileName, all bool) (*media.Title, error) {
	if n.TMDBID > 0 {
		return nil, nil
	}
	known, err := s.store.OwnTitles(ctx)
	if err != nil || len(known) == 0 {
		return nil, err
	}
	hidden, err := s.Hidden(ctx)
	if err != nil {
		return nil, err
	}
	var found *media.Title
	for _, t := range known {
		if ((t.Concealed || hidden.Titles[t.Key()]) && !all) || (t.Kind == media.MediaMovie && n.Kind == domain.FileEpisode) {
			continue
		}
		for _, v := range []struct {
			title string
			year  int
		}{{n.Title, n.Year}, {n.AltTitle, n.AltYear}} {
			if v.title == "" || !naming.Same(v.title, t.Name) || (v.year > 0 && t.Year > 0 && v.year != t.Year) {
				continue
			}
			if found != nil && found.TMDBID != t.TMDBID {
				return nil, nil // nobody knows which
			}
			found = &t.Title
		}
	}
	return found, nil
}

// recall assigns new files that lie with files of a title somebody has named, before anybody
// is asked about them. A directory other titles lie in as well says nothing.
func (s *Service) recall(ctx context.Context, folder domain.Folder) error {
	places, err := s.store.OwnPlaces(ctx)
	if err != nil || len(places) == 0 || !folder.Role.Library() {
		return err
	}
	all, err := s.store.Files(ctx)
	if err != nil {
		return err
	}
	if err := s.narrow(ctx, places, all); err != nil {
		return err
	}
	files, err := s.store.UnmatchedFiles(ctx, folder.ID)
	if err != nil || len(files) == 0 {
		return err
	}
	if places, err = s.store.OwnPlaces(ctx); err != nil {
		return err
	}
	shared := func(dir string, t media.Title) bool {
		return slices.ContainsFunc(all, func(f *domain.File) bool {
			return f.FolderID == folder.ID && f.Match.Assigned() && (f.TMDBID != t.TMDBID || f.TitleKind != t.Kind) && strings.HasPrefix(f.Path, dir+"/")
		})
	}
	// The own name of a file can be that of another title. If none of the others is called like
	// it, it is looked for like any other file.
	other := func(f *domain.File, t media.Title) bool {
		return naming.SaysOther(f.Path, f.Name, nil, t.Name, t.OriginalName) && !slices.ContainsFunc(all, func(o *domain.File) bool {
			return o.TMDBID == t.TMDBID && o.TitleKind == t.Kind && o.Match.Assigned() && naming.Same(o.Name.AltTitle, f.Name.AltTitle)
		})
	}
	for _, f := range files {
		t, dir, ok := places.Of(folder.Path, f.Path)
		if !ok || (dir != "" && other(f, t)) || f.Name.TMDBID > 0 || !f.Name.Kind.Main() || (dir != "" && shared(dir, t)) {
			continue
		}
		if !media.Own(t.TMDBID) {
			if other, err := s.otherYear(ctx, f.Name, &t); err != nil {
				return err
			} else if other {
				continue // perhaps a remake, which is looked for like any other file
			}
		}
		reason := f.Name.Doubt
		if reason == domain.DoubtTitle {
			reason = ""
		}
		if t.Kind == media.MediaSeries && reason == "" && (f.Name.Season < 0 || len(f.Name.Episodes) == 0) {
			reason = domain.DoubtEpisode
		}
		if t.Kind == media.MediaMovie && (f.Name.Kind == domain.FileEpisode || dir == "" && reason != "") {
			continue
		}
		if !media.Own(t.TMDBID) && reason == "" {
			reason = domain.DoubtConnected // what lies beside it proves nothing about a title of TMDB
		}
		if err := s.store.AssignFound(ctx, []int64{f.ID}, &t, reason); err != nil {
			return err
		}
	}
	return nil
}

// narrow keeps single files instead of directories that hold other titles by now.
func (s *Service) narrow(ctx context.Context, places store.OwnPlaces, all []*domain.File) error {
	shared, ours := map[string]bool{}, map[string][]string{}
	for _, f := range all {
		if !f.Match.Assigned() || !f.Role.Library() {
			continue
		}
		t, dir, ok := places.In(f.Folder, f.Path)
		if !ok {
			continue
		}
		at := f.Folder + "/" + dir
		if f.TMDBID != t.TMDBID || f.TitleKind != t.Kind {
			shared[at] = true
		} else {
			ours[at] = append(ours[at], f.Folder+"/"+f.Path)
		}
	}
	for at := range shared {
		if err := s.store.NarrowOwnPlace(ctx, at, ours[at]); err != nil {
			return err
		}
	}
	return nil
}

// Own lists the titles somebody has named that have files an account may know about. Where
// they are stays with people who may see the library.
func (s *Service) Own(ctx context.Context, actor domain.Actor) ([]library.FileSummary, error) {
	if !actor.Approved() {
		return nil, domain.ErrForbidden
	}
	view := actor
	if !actor.Can(domain.LibraryView) {
		view = domain.AnyoneActor()
	}
	all, err := s.Summaries(ctx, view)
	if err != nil {
		return nil, err
	}
	v, err := s.view(ctx, view)
	if err != nil {
		return nil, err
	}
	var out []library.FileSummary
	for key, sum := range all {
		if media.Own(sum.TMDBID) && slices.ContainsFunc(v.titles[key], func(f *domain.File) bool { return f.Role.Library() }) {
			out = append(out, sum)
		}
	}
	return out, nil
}

// OwnTitle returns a title somebody has named, or the one of TMDB it turned out to be. Without
// a file somebody may know about, it does not exist for them.
func (s *Service) OwnTitle(ctx context.Context, actor domain.Actor, id int64) (*media.Title, error) {
	if !media.Own(id) {
		return nil, domain.ErrNotFound
	}
	t, err := s.store.OwnTitle(ctx, id)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, domain.ErrNotFound
	}
	if !media.Own(t.TMDBID) {
		view := actor
		if !actor.Can(domain.LibraryView) {
			view = domain.AnyoneActor()
		}
		v, err := s.view(ctx, view)
		if err != nil {
			return nil, err
		}
		owned, err := s.library.Owned(ctx)
		if err != nil {
			return nil, err
		}
		if len(v.titles[t.Key()]) == 0 && !owned[t.Key()] {
			return nil, domain.ErrNotFound // it only exists in a hidden folder
		}
		return t, nil
	}
	list, err := s.Own(ctx, actor)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(list, func(v library.FileSummary) bool { return v.TMDBID == id }) {
		return nil, domain.ErrNotFound
	}
	return t, nil
}

// Link connects a title somebody has named with one of TMDB. Files stay where they are.
func (s *Service) Link(ctx context.Context, actor domain.Actor, id int64, kind string, tmdbID int64) (*media.Title, error) {
	if !actor.Can(domain.Sort) {
		return nil, domain.ErrForbidden
	}
	if (kind != media.MediaMovie && kind != media.MediaSeries) || tmdbID <= 0 {
		return nil, ErrInvalid
	}
	own, err := s.OwnTitle(ctx, actor, id)
	if err != nil {
		return nil, err
	}
	if !media.Own(own.TMDBID) {
		return nil, domain.ErrNotFound // somebody was faster
	}
	v, err := s.view(ctx, actor)
	if err != nil {
		return nil, err
	}
	// Unclear ones count as well, but whatever is in hidden folders must not show in the answer.
	var files []*domain.File
	for _, f := range v.files {
		if f.TMDBID == own.TMDBID && f.Role.Library() && f.Name.Kind.Main() {
			files = append(files, f)
		}
	}
	if (kind == media.MediaMovie && len(files) > 1) || (kind == media.MediaSeries && slices.ContainsFunc(files, func(f *domain.File) bool { return len(f.Episodes) == 0 })) {
		return nil, ErrNumbers
	}
	t, err := s.library.Confirm(ctx, kind, tmdbID)
	if err != nil {
		if errors.Is(err, titles.ErrNotFound) {
			return nil, domain.ErrNotFound
		}
		return nil, err
	}
	if err := s.store.LinkOwnTitle(ctx, id, *t); err != nil {
		return nil, err
	}
	s.forget()
	return t, s.publish(ctx)
}

// numbered gives files of a series without a number the next free ones, in the order of their
// names. taken has those that are used already.
func numbered(files []*domain.File, taken map[[2]int]bool) []store.Assignment {
	files = slices.Clone(files)
	slices.SortStableFunc(files, func(a, b *domain.File) int { return naming.Compare(a.Path, b.Path) })
	var out []store.Assignment
	for _, f := range files {
		if season, episodes, ok := Spoken(f.Name); ok {
			out = append(out, store.Assignment{FileID: f.ID, Season: season, Episodes: episodes})
			for _, n := range episodes {
				taken[[2]int{season, n}] = true
			}
		}
	}
	for _, f := range files {
		if _, _, ok := Spoken(f.Name); !ok {
			at := Next(taken)
			out = append(out, store.Assignment{FileID: f.ID, Season: at[0], Episodes: []int{at[1]}})
		}
	}
	return out
}

// Spoken returns the number a name has. Without a season it is the first one.
func Spoken(n domain.FileName) (season int, episodes []int, ok bool) {
	if season = n.Season; season < 0 {
		season = 1
	}
	return season, n.Episodes, len(n.Episodes) > 0
}

// Next takes the first free episode after the last one of the first season.
func Next(taken map[[2]int]bool) [2]int {
	n := 1
	for at := range taken {
		if at[0] == 1 {
			n = max(n, at[1]+1)
		}
	}
	taken[[2]int{1, n}] = true
	return [2]int{1, n}
}

// Numbers returns the episodes somebody may know about of a title.
func (s *Service) Numbers(ctx context.Context, actor domain.Actor, t media.Title) (map[[2]int]bool, error) {
	out := map[[2]int]bool{}
	files, err := s.OfTitle(ctx, actor, t.Kind, t.TMDBID)
	if err != nil {
		return nil, err
	}
	for _, r := range files.Rows {
		for _, n := range r.Episodes {
			out[[2]int{r.Season, n}] = true
		}
	}
	return out, nil
}

// beside returns the unclear files that lie in the same directory as one, itself included.
func beside(files []*domain.File, f *domain.File) []*domain.File {
	dir := naming.Place(media.MediaSeries, f.Path)
	if dir == "" {
		return []*domain.File{f}
	}
	var out []*domain.File
	for _, o := range files {
		if o.FolderID == f.FolderID && (unclear(o) || o == f) && o.Name.Kind.Main() && strings.EqualFold(naming.Place(media.MediaSeries, o.Path), dir) {
			out = append(out, o)
		}
	}
	return out
}

// dirName is the last part of the directory of a title, for suggestions.
func dirName(f *domain.File) string {
	if dir := naming.Place(media.MediaSeries, f.Path); dir != "" {
		return path.Base(dir)
	}
	return ""
}
