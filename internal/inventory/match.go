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
	// refused is what a media server says it is, if that is a title of another year.
	refused *media.Title
	// unsure is set if the best known one of several titles was taken.
	unsure bool
}

func kindOf(k domain.FileKind) string {
	if k == domain.FileEpisode {
		return media.MediaSeries
	}
	return media.MediaMovie
}

// groupByTitle collects files with the same title, so that each title is looked up
// once.
func serverID(t *media.Title, n domain.FileName) string {
	if t == nil {
		return ""
	}
	return t.Key() + " " + strconv.Itoa(n.Season)
}

func groupByTitle(files []*domain.File, refused map[*domain.File]*media.Title) []*fileGroup {
	index := map[string]*fileGroup{}
	var out []*fileGroup
	for _, f := range files {
		n := f.Name
		key := strings.Join([]string{kindOf(n.Kind), naming.Key(n.Title), strconv.Itoa(n.Year), naming.Key(n.AltTitle), strconv.Itoa(n.AltYear), strconv.FormatInt(n.TMDBID, 10),
			strconv.Itoa(n.OwnYear), strconv.Itoa(n.AboveYear), serverID(refused[f], n)}, "\x00")
		g := index[key]
		if g == nil {
			g = &fileGroup{kind: kindOf(n.Kind), name: n, refused: refused[f]}
			index[key] = g
			out = append(out, g)
		}
		g.files = append(g.files, f)
	}
	return out
}

// match assigns the new files of a folder to titles: first by the tag in the name,
// then by what the media servers know about the same file, then by the exact title
// on TMDB. Everything else is left to a person. Whoever names a title, it only counts if
// the name of the file does not speak of another year.
func (s *Service) match(ctx context.Context, folder domain.Folder) error {
	if folder.Role == domain.RoleOther {
		return nil // nobody is asked about these
	}
	if err := s.reconsider(ctx, folder.ID); err != nil {
		return err
	}
	if err := s.recall(ctx, folder); err != nil {
		return err
	}
	settings := s.cfg.Get()
	servers, err := s.serverIndex(ctx, settings)
	if err != nil {
		return err
	}
	if err := s.assign(ctx, folder, settings, servers); err != nil {
		return err
	}
	return s.reassure(ctx, folder, settings, servers)
}

func (s *Service) assign(ctx context.Context, folder domain.Folder, settings config.Settings, servers *serverIndex) error {
	files, err := s.store.UnmatchedFiles(ctx, folder.ID)
	if err != nil || len(files) == 0 {
		return err
	}
	var rest []*domain.File
	refused := map[*domain.File]*media.Title{}
	for _, f := range files {
		title, same := servers.byPath(folder.Path, f.Path, kindOf(f.Name.Kind))
		if title != nil {
			other, err := s.otherYear(ctx, f.Name, title)
			if err != nil {
				return err
			}
			if other {
				refused[f] = title
			}
		}
		if title == nil || refused[f] != nil {
			rest = append(rest, f)
			continue
		}
		if err := s.found(ctx, []*domain.File{f}, title, !same && yearless(f.Name)); err != nil {
			return err
		}
	}
	groups := groupByTitle(rest, refused)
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
		case errors.Is(err, titles.ErrNotConfigured) && g.refused != nil:
			err = s.store.AssignFound(ctx, fileIDs(g.files), nil, domain.DoubtYear)
		case errors.Is(err, titles.ErrNotConfigured):
			// Waits until there is a key.
		case err != nil:
			s.logFor(folder).Warn("titles of files could not be looked up", "err", err)
			return errors.New("TMDB is not available")
		case title != nil:
			err = s.found(ctx, g.files, title, g.unsure)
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

// yearless reports whether nothing in a name tells a title from another one that is called
// the same. Such a file is uncertain until something proves which one it is.
func yearless(n domain.FileName) bool {
	return n.Year == 0 && n.OwnYear == 0 && n.AboveYear == 0 && n.TMDBID == 0
}

// guessedDir reports whether only the directory of a file names a year, and the file had none
// where it came from: then the year is that of the title somebody took it for.
func guessedDir(f *domain.File) bool {
	return f.Name.TMDBID == 0 && f.Name.OwnYear == 0 && len(f.Origins) > 0 &&
		!slices.ContainsFunc(f.Origins, func(at string) bool { return !yearless(naming.Parse(domain.RoleDownload, at)) })
}

// reassure looks for a proof of what is uncertain: TMDB has only one title of this name, or a
// media server has found the same file under the same path. What lies beside a file proves
// nothing. Neither does the server if the file was put there by its guessed title.
func (s *Service) reassure(ctx context.Context, folder domain.Folder, settings config.Settings, servers *serverIndex) error {
	files, err := s.store.UnsureFiles(ctx, folder.ID)
	if err != nil || len(files) == 0 {
		return err
	}
	finders, down := s.finders(settings), false
	type answer struct {
		id    int64
		clear bool
	}
	answers := map[string]answer{}
	var sure []int64
	for _, f := range files {
		if t, same := servers.byPath(folder.Path, f.Path, f.TitleKind); same && t.TMDBID == f.TMDBID && len(f.Origins) == 0 {
			sure = append(sure, f.ID)
			continue
		}
		for _, name := range []string{f.Name.Title, f.Name.AltTitle} {
			if name == "" || settings.TMDB.APIKey == "" || down {
				continue
			}
			key := f.TitleKind + " " + naming.Key(name)
			a, known := answers[key]
			if !known {
				// Without a year: the one of the directory can come from the guess itself.
				t, several, err := search(ctx, finders, f.TitleKind, name, 0)
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if err != nil {
					down = true // it stays uncertain, and so does everything after it
					continue
				}
				if a.clear = t != nil && !several; a.clear {
					a.id = t.TMDBID
				}
				answers[key] = a
			}
			if a.clear && a.id == f.TMDBID {
				sure = append(sure, f.ID)
				break
			}
		}
	}
	return s.store.Reassure(ctx, sure)
}

// found assigns files to a title. Those that lack the number of their episode still
// go to a person, who then does not have to look for the title.
func (s *Service) found(ctx context.Context, files []*domain.File, title *media.Title, unsure bool) error {
	byReason := map[string][]*domain.File{}
	for _, f := range files {
		reason := f.Name.Doubt
		if reason == domain.DoubtTitle {
			reason = ""
		}
		if reason == "" && (unsure || guessedDir(f)) {
			reason = domain.DoubtPopular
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

// otherYear reports whether a name speaks of another year than a title somebody else has
// found for it. The year TMDB knows counts more than the one that came with the title.
func (s *Service) otherYear(ctx context.Context, n domain.FileName, t *media.Title) (bool, error) {
	if n.OwnYear == 0 && n.AboveYear == 0 {
		return false, nil
	}
	// Without an answer the year that came with the title has to do.
	if err := s.titles.Load(ctx, t.Kind, t.TMDBID); err != nil && ctx.Err() != nil {
		return false, ctx.Err()
	}
	return s.differs(ctx, n, t)
}

// yearOf is the year TMDB knows, or the one that came with a title.
func (s *Service) yearOf(ctx context.Context, t *media.Title) (int, error) {
	known, err := s.titles.Lookup(ctx, t.Kind, t.TMDBID)
	if err != nil || known == nil || known.Year <= 0 {
		return t.Year, err
	}
	return known.Year, nil
}

// differs is like otherYear, but asks nobody.
func (s *Service) differs(ctx context.Context, n domain.FileName, t *media.Title) (bool, error) {
	known, err := s.titles.Lookup(ctx, t.Kind, t.TMDBID)
	if err != nil {
		return false, err
	}
	if known != nil && known.Year > 0 {
		return naming.OtherYear(n, t.Kind, known.Year, known.Name, known.OriginalName), nil
	}
	return naming.OtherYear(n, t.Kind, t.Year, t.Name), nil
}

// reconsider takes back what was assigned automatically although the name speaks of
// another year. That happened before names were compared, and still does if TMDB corrects
// a year. What a person has decided stays.
func (s *Service) reconsider(ctx context.Context, folder int64) error {
	files, err := s.store.Files(ctx)
	if err != nil {
		return err
	}
	var ids []int64
	for _, f := range files {
		if f.FolderID == folder && misplaced(f) {
			ids = append(ids, f.ID)
		}
	}
	return s.store.ForgetFound(ctx, ids)
}

// misplaced reports whether a file was assigned without a person to a title of another
// year. The year of a season is no contradiction: it was looked for first.
func misplaced(f *domain.File) bool {
	return !media.Own(f.TMDBID) && (f.Match == domain.FileFound || f.Match == domain.FileReview) && naming.OtherYear(f.Name, f.TitleKind, f.TitleYear, f.TitleName, f.TitleOriginal) &&
		!naming.SeasonYear(f.Name, f.TitleKind, f.TitleYear)
}

// current returns all files with what holds of them now, even if no scan has looked at
// them since an update. An automatic assignment to a title of another year does not.
func (s *Service) current(ctx context.Context) ([]*domain.File, error) {
	files, err := s.store.Files(ctx)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if f.Parser != naming.Version && f.Role != domain.RoleOther {
			f.Name = naming.Parse(f.Role, f.Path) // until the next scan stores it
		}
		if misplaced(f) {
			f.Match, f.Reason = domain.FileReview, domain.DoubtYear
			f.TitleKind, f.TMDBID, f.TitleName, f.TitleOriginal, f.TitleYear, f.Poster, f.Runtime = "", 0, "", "", 0, "", 0
		}
	}
	return files, nil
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
			t := &media.Title{Kind: g.kind, TMDBID: n.TMDBID}
			if other, err := s.differs(ctx, n, t); err != nil {
				return nil, "", err
			} else if other {
				return nil, domain.DoubtYear, nil // one of the two is wrong
			}
			return t, "", nil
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
	list := []guess{{n.Title, n.Year}, {n.AltTitle, n.AltYear}}
	if g.kind == media.MediaMovie && n.OwnYear > 0 && n.AltTitle == "" && n.OwnYear != n.Year {
		list = append(list, guess{n.Title, n.OwnYear}) // the directory speaks of another year
	}
	for _, v := range list {
		if v.title != "" {
			guesses = append(guesses, v)
		}
	}
	refused := g.refused != nil
	if refused {
		// "Example 2000" can be a movie of 1975 and "Example" one of 2000. If only the
		// server knows a title with this number, a person has to say which it is.
		year, err := s.yearOf(ctx, g.refused)
		if err != nil {
			return nil, "", err
		}
		if !naming.OtherYear(n, g.kind, year, g.refused.Name) {
			return nil, domain.DoubtYear, nil
		}
	}
	fits := func(t *media.Title) (bool, error) {
		other, err := s.otherYear(ctx, n, t)
		if err == nil && !other && g.refused != nil && g.kind == media.MediaSeries {
			// Another series of the same name has to have this season.
			known, err := s.titles.Lookup(ctx, t.Kind, t.TMDBID)
			if err != nil {
				return false, err
			}
			if known != nil && len(known.Seasons) > 0 && !slices.ContainsFunc(known.Seasons, func(v media.Season) bool { return v.Number == n.Season }) {
				return false, nil
			}
		}
		refused = refused || other
		return !other, err
	}
	for _, v := range guesses {
		if t := servers.byName(g.kind, v.title, v.year); t != nil {
			if ok, err := fits(t); ok || err != nil {
				if err == nil && v.year == 0 {
					// The server has one of this name, but there can be others.
					only, several, err := search(ctx, finders, g.kind, v.title, 0)
					if ctx.Err() != nil {
						return nil, "", ctx.Err()
					}
					g.unsure = err != nil || several || only == nil || only.TMDBID != t.TMDBID
				}
				return t, "", err
			}
		}
	}
	if settings.TMDB.APIKey == "" {
		return nil, "", titles.ErrNotConfigured
	}
	reason, unsure := domain.DoubtUnknown, false
	for _, v := range guesses {
		t, several, err := search(ctx, finders, g.kind, v.title, v.year)
		if err != nil {
			return nil, "", err
		}
		if t != nil {
			if ok, err := fits(t); ok || err != nil {
				g.unsure = several
				return t, "", err
			}
		}
		if several {
			reason, unsure = domain.DoubtAmbiguous, unsure || v.year > 0
		}
	}
	if g.refused != nil && !unsure {
		// There is no series from that year, so it can be the year of the season.
		year, err := s.yearOf(ctx, g.refused)
		if err != nil {
			return nil, "", err
		}
		if naming.SeasonYear(n, g.kind, year) {
			return g.refused, "", nil
		}
	}
	if refused {
		reason = domain.DoubtYear
	}
	return nil, reason, nil
}

// search looks for the one title with exactly this name. Years may differ by one:
// festivals and cinemas are not always counted the same. It also reports whether there are
// several; one that is known far better than all others is returned nevertheless.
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
		if len(exact) == 1 || distance(exact[0]) < distance(exact[1]) {
			return found(kind, exact[0]), false, nil
		}
		if exact[0].VoteCount >= 50 && exact[0].VoteCount >= 20*exact[1].VoteCount {
			return found(kind, exact[0]), true, nil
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
// place. It also reports whether everything from the media folder on is the same, so that it
// is certain that both are the same file.
func (x *serverIndex) byPath(folder, file, kind string) (*media.Title, bool) {
	parts := split(folder + "/" + file)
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
	same := shared > len(split(file))
	if best != nil && shared < naming.Below(kind, file) && naming.Elsewhere(file, "", kind, best.TMDBID, best.Year, best.Name) {
		best = nil // only its name and season are the same, or it was moved since the server has looked
	}
	// The name alone is enough if it says something.
	if best != nil && best.Kind == kind && (shared > 1 || len(naming.Key(strings.TrimSuffix(base, path.Ext(base)))) >= 12) {
		return best, same
	}
	if kind == media.MediaMovie && len(parts) > 1 {
		// Servers name only one of several versions in a directory.
		if t := x.dirs[parts[len(parts)-2]]; t != nil && len(parts) > 2 {
			if name, year := naming.Title(parts[len(parts)-2]); year > 0 && naming.Same(name, t.Name) {
				return t, true
			}
		}
	}
	return nil, false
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
