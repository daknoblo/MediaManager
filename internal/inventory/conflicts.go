package inventory

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

// Conflict is a file a media server takes for a title of another year than its name says.
type Conflict struct {
	File   *domain.File
	Said   int // the year in the name
	Server media.Title
}

// conflictCount is a counted result with what it was derived from.
type conflictCount struct {
	view    *view
	version uint64
	token   string
	at      time.Time
	n       int
}

// countAfter is how long a counted result is kept at most: TMDB corrects years, too.
const countAfter = 5 * time.Minute

// ConflictCount returns how many files Conflicts would list. The start page asks for it all
// the time, so the number is kept until files or media servers change.
func (s *Service) ConflictCount(ctx context.Context, actor domain.Actor) (int, error) {
	if !actor.Can(domain.LibraryView) {
		return 0, domain.ErrForbidden
	}
	v, err := s.view(ctx, actor)
	if err != nil {
		return 0, err
	}
	now := conflictCount{view: v, version: s.store.InventoryVersion(), token: s.cfg.Get().SourcesToken(), at: time.Now()}
	s.mu.Lock()
	known, ok := s.conflicts[actor.Administrator()]
	s.mu.Unlock()
	if ok && known.view == now.view && known.version == now.version && known.token == now.token && now.at.Sub(known.at) < countAfter {
		return known.n, nil
	}
	list, err := s.Conflicts(ctx, actor)
	if err != nil {
		return 0, err
	}
	now.n = len(list)
	s.mu.Lock()
	if s.conflicts == nil {
		s.conflicts = map[bool]conflictCount{}
	}
	s.conflicts[actor.Administrator()] = now
	s.mu.Unlock()
	return now.n, nil
}

// Conflicts lists the files media servers have most likely assigned to the wrong title. If
// a file is assigned to the same title here, a person meant it or it is the year of a season.
func (s *Service) Conflicts(ctx context.Context, actor domain.Actor) ([]Conflict, error) {
	if !actor.Can(domain.LibraryView) {
		return nil, domain.ErrForbidden
	}
	v, err := s.view(ctx, actor)
	if err != nil {
		return nil, err
	}
	servers, err := s.serverIndex(ctx, s.cfg.Get())
	if err != nil {
		return nil, err
	}
	var out []Conflict
	for _, f := range v.files {
		if !f.Role.Library() || f.Match == domain.FileIgnored || !f.Name.Kind.Main() || (f.Name.OwnYear == 0 && f.Name.AboveYear == 0) {
			continue
		}
		t, _ := servers.byPath(f.Folder, f.Path, kindOf(f.Name.Kind))
		if t == nil || (f.TitleKind == t.Kind && f.TMDBID == t.TMDBID) {
			continue
		}
		other, err := s.differs(ctx, f.Name, t)
		if err != nil {
			return nil, err
		}
		if !other {
			continue
		}
		c := Conflict{File: f, Said: cmp.Or(f.Name.OwnYear, f.Name.AboveYear), Server: *t}
		if known, err := s.titles.Lookup(ctx, t.Kind, t.TMDBID); err == nil && known != nil && known.Year > 0 {
			c.Server.Year = known.Year
		}
		out = append(out, c)
	}
	slices.SortStableFunc(out, func(a, b Conflict) int {
		return cmp.Compare(strings.ToLower(a.File.Path), strings.ToLower(b.File.Path))
	})
	return out, nil
}
