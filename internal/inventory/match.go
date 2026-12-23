package inventory

import (
	"cmp"
	"context"
	"errors"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/connectors/tmdb"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/source"
	"github.com/daknoblo/MediaManager/internal/titles"
)

// searchLanguages asks TMDB in the configured language first. Files carry German
// and English titles alike.
func searchLanguages(settings config.Settings) []finder {
	languages := []string{settings.TMDB.Language, "de-DE", "en-US"}
	var out []finder
	for i, l := range languages {
		if l != "" && !slices.Contains(languages[:i], l) {
			out = append(out, titles.ClientFor(settings, l))
		}
	}
	return out
}

// fileGroup is a set of files whose names mean the same title.
type fileGroup struct {
	kind  string
	name  domain.FileName
	files []*domain.File
}

func kindOf(k domain.FileKind) string {
	if k == domain.FileEpisode {
		return media.MediaSeries
	}
	return media.MediaMovie
}

// groupByTitle collects files with the same title, so that each title is looked up
// once.
func groupByTitle(files []*domain.File) []*fileGroup {
	index := map[string]*fileGroup{}
	var out []*fileGroup
	for _, f := range files {
		n := f.Name
		key := strings.Join([]string{kindOf(n.Kind), naming.Key(n.Title), strconv.Itoa(n.Year), naming.Key(n.AltTitle), strconv.Itoa(n.AltYear), strconv.FormatInt(n.TMDBID, 10)}, "\x00")
		g := index[key]
		if g == nil {
			g = &fileGroup{kind: kindOf(n.Kind), name: n}
			index[key] = g
			out = append(out, g)
		}
		g.files = append(g.files, f)
	}
	return out
}

// match assigns the new files of a folder to titles: first by the tag in the name,
// then by what the media servers know about the same file, then by the exact title
// on TMDB. Everything else is left to a person.
func (s *Service) match(ctx context.Context, folder domain.Folder) error {
	if folder.Role == domain.RoleOther {
		return nil // nobody is asked about these
	}
	files, err := s.store.UnmatchedFiles(ctx, folder.ID)
	if err != nil || len(files) == 0 {
		return err
	}
	settings := s.cfg.Get()
	servers, err := s.serverIndex(ctx, settings)
	if err != nil {
		return err
	}
	var rest []*domain.File
	for _, f := range files {
		title := servers.byPath(folder.Path+"/"+f.Path, kindOf(f.Name.Kind))
		if title == nil {
			rest = append(rest, f)
			continue
		}
		if err := s.found(ctx, []*domain.File{f}, title); err != nil {
			return err
		}
	}
	groups := groupByTitle(rest)
	s.phase(PhaseMatch, len(groups))
	finders := s.finders(settings)
	for _, g := range groups {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		title, reason, err := s.identify(ctx, settings, finders, servers, g)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, titles.ErrNotConfigured):
			// Waits until there is a key.
		case err != nil:
			s.logFor(folder).Warn("titles of files could not be looked up", "err", err)
			return errors.New("TMDB is not available")
		case title != nil:
			err = s.found(ctx, g.files, title)
		default:
			err = s.store.AssignFound(ctx, fileIDs(g.files), nil, reason)
		}
		if err != nil && !errors.Is(err, titles.ErrNotConfigured) {
			return err
		}
		s.report(func(p *Progress) { p.Done++ })
	}
	return nil
}

func fileIDs(files []*domain.File) []int64 {
	out := make([]int64, 0, len(files))
	for _, f := range files {
		out = append(out, f.ID)
	}
	return out
}

// found assigns files to a title. Those that lack the number of their episode still
// go to a person, who then does not have to look for the title.
func (s *Service) found(ctx context.Context, files []*domain.File, title *media.Title) error {
	byReason := map[string][]*domain.File{}
	for _, f := range files {
		reason := f.Name.Doubt
		if reason == domain.DoubtTitle {
			reason = ""
		}
		byReason[reason] = append(byReason[reason], f)
	}
	for reason, list := range byReason {
		if err := s.store.AssignFound(ctx, fileIDs(list), title, reason); err != nil {
			return err
		}
	}
	// Poster and length; without them the regular refresh gets them later.
	if err := s.titles.Load(ctx, title.Kind, title.TMDBID); err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return nil
}

// identify returns the title a group of files belongs to, or why it is unclear.
func (s *Service) identify(ctx context.Context, settings config.Settings, finders []finder, servers *serverIndex, g *fileGroup) (*media.Title, string, error) {
	n := g.name
	if n.TMDBID > 0 {
		if settings.TMDB.APIKey == "" {
			return nil, "", titles.ErrNotConfigured
		}
		err := s.titles.Load(ctx, g.kind, n.TMDBID)
		if err == nil {
			return &media.Title{Kind: g.kind, TMDBID: n.TMDBID}, "", nil
		}
		if !errors.Is(err, titles.ErrNotFound) {
			return nil, "", err
		}
	}
	if n.Title == "" && n.AltTitle == "" {
		return nil, domain.DoubtTitle, nil
	}
	type guess struct {
		title string
		year  int
	}
	var guesses []guess
	for _, v := range []guess{{n.Title, n.Year}, {n.AltTitle, n.AltYear}} {
		if v.title != "" {
			guesses = append(guesses, v)
		}
	}
	for _, v := range guesses {
		if t := servers.byName(g.kind, v.title, v.year); t != nil {
			return t, "", nil
		}
	}
	if settings.TMDB.APIKey == "" {
		return nil, "", titles.ErrNotConfigured
	}
	reason := domain.DoubtUnknown
	for _, v := range guesses {
		t, several, err := search(ctx, finders, g.kind, v.title, v.year)
		if err != nil {
			return nil, "", err
		}
		if t != nil {
			return t, "", nil
		}
		if several {
			reason = domain.DoubtAmbiguous
		}
	}
	return nil, reason, nil
}

// search looks for the one title with exactly this name. Years may differ by one:
// festivals and cinemas are not always counted the same.
func search(ctx context.Context, finders []finder, kind, name string, year int) (*media.Title, bool, error) {
	if len(name) > 200 {
		return nil, false, nil
	}
	typ := media.Movie
	if kind == media.MediaSeries {
		typ = media.Series
	}
	several := false
	for _, f := range finders {
		results, err := f.SearchTitles(ctx, typ, name)
		if err != nil {
			return nil, false, err
		}
		var exact []tmdb.MediaResult
		for _, r := range results {
			if r.ID <= 0 || (!naming.Same(name, r.DisplayTitle()) && !naming.Same(name, r.Original())) {
				continue
			}
			if at, _ := strconv.Atoi(r.Year()); year > 0 && (at < year-1 || at > year+1) {
				continue
			}
			exact = append(exact, r)
		}
		distance := func(r tmdb.MediaResult) int {
			at, _ := strconv.Atoi(r.Year())
			if year == 0 || at == year {
				return 0
			}
			return 1
		}
		slices.SortStableFunc(exact, func(a, b tmdb.MediaResult) int {
			return cmp.Or(cmp.Compare(distance(a), distance(b)), cmp.Compare(b.VoteCount, a.VoteCount))
		})
		if len(exact) == 0 {
			continue
		}
		if len(exact) == 1 || distance(exact[0]) < distance(exact[1]) || (exact[0].VoteCount >= 50 && exact[0].VoteCount >= 20*exact[1].VoteCount) {
			return found(kind, exact[0]), false, nil
		}
		several = true
	}
	return nil, several, nil
}

func found(kind string, r tmdb.MediaResult) *media.Title {
	year, _ := strconv.Atoi(r.Year())
	return &media.Title{Kind: kind, TMDBID: r.ID, Name: r.DisplayTitle(), Year: year, ReleaseDate: r.Date(), Poster: r.PosterPath, Overview: r.Overview, Rating: r.VoteAverage}
}

// serverIndex finds titles by what the media servers know. They have identified
// most files already, and asking them costs nothing.
type serverIndex struct {
	files map[string][]serverFile // by file name
	dirs  map[string]*media.Title // directory of a movie, nil if it holds several
	names map[string]*media.Title // by kind and title, nil if ambiguous
}

type serverFile struct {
	parts []string
	title *media.Title
}

func (s *Service) serverIndex(ctx context.Context, settings config.Settings) (*serverIndex, error) {
	items, err := source.Saved(ctx, s.store, settings)
	if err != nil {
		return nil, err
	}
	x := &serverIndex{files: map[string][]serverFile{}, dirs: map[string]*media.Title{}, names: map[string]*media.Title{}}
	add := func(file string, t *media.Title) {
		if parts := split(file); len(parts) > 0 {
			base := parts[len(parts)-1]
			x.files[base] = append(x.files[base], serverFile{parts, t})
		}
	}
	for _, item := range items {
		id := item.TMDBID()
		if id <= 0 {
			continue
		}
		t := &media.Title{Kind: strings.ToLower(item.Type), TMDBID: id, Name: item.Name, Year: item.ProductionYear}
		for _, key := range nameKeys(t.Kind, t.Name, t.Year) {
			if known, ok := x.names[key]; ok && (known == nil || known.TMDBID != id) {
				x.names[key] = nil
			} else {
				x.names[key] = t
			}
		}
		if item.Type == media.Series {
			for _, ep := range item.Episodes {
				if ep.Path != "" {
					add(ep.Path, t)
				}
			}
			continue
		}
		if item.Path == "" {
			continue
		}
		add(item.Path, t)
		if parts := split(item.Path); len(parts) > 1 {
			dir := parts[len(parts)-2]
			if known, ok := x.dirs[dir]; ok && (known == nil || known.TMDBID != id) {
				x.dirs[dir] = nil
			} else {
				x.dirs[dir] = t
			}
		}
	}
	return x, nil
}

func nameKeys(kind, name string, year int) []string {
	key := kind + "\x00" + naming.Key(name)
	if year > 0 {
		return []string{key + "\x00" + strconv.Itoa(year), key}
	}
	return []string{key}
}

func split(file string) []string {
	return strings.FieldsFunc(strings.ToLower(file), func(r rune) bool { return r == '/' || r == '\\' })
}

// byPath compares the end of the paths, because servers see the files in another
// place.
func (x *serverIndex) byPath(file, kind string) *media.Title {
	parts := split(file)
	base := parts[len(parts)-1]
	best, shared := (*media.Title)(nil), 0
	for _, f := range x.files[base] {
		n := 0
		for n < len(parts) && n < len(f.parts) && parts[len(parts)-1-n] == f.parts[len(f.parts)-1-n] {
			n++
		}
		switch {
		case n > shared:
			best, shared = f.title, n
		case n == shared && best != nil && best.TMDBID != f.title.TMDBID:
			best = nil
		}
	}
	// The name alone is enough if it says something.
	if best != nil && best.Kind == kind && (shared > 1 || len(naming.Key(strings.TrimSuffix(base, path.Ext(base)))) >= 12) {
		return best
	}
	if kind == media.MediaMovie && len(parts) > 1 {
		// Servers name only one of several versions in a directory.
		if t := x.dirs[parts[len(parts)-2]]; t != nil && len(parts) > 2 {
			if name, year := naming.Title(parts[len(parts)-2]); year > 0 && naming.Same(name, t.Name) {
				return t
			}
		}
	}
	return nil
}

func (x *serverIndex) byName(kind, name string, year int) *media.Title {
	t := x.names[nameKeys(kind, name, year)[0]]
	if t == nil || naming.Key(name) == "" {
		return nil
	}
	if year == 0 && kind == media.MediaMovie {
		return nil // a remake would look the same
	}
	return t
}
