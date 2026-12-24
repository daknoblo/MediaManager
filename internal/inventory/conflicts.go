package inventory

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

// Conflict is a file a media server takes for a title of another year than its name says.
type Conflict struct {
	File   *domain.File
	Said   int // the year in the name
	Server media.Title
}

// Conflicts lists the files media servers have most likely assigned to the wrong title. If
// a person has assigned a file to the same title, that was meant.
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
		t := servers.byPath(f.Folder+"/"+f.Path, kindOf(f.Name.Kind))
		if t == nil || (f.Match == domain.FileManual && f.TitleKind == t.Kind && f.TMDBID == t.TMDBID) {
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
