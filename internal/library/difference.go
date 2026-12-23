package library

import (
	"cmp"
	"context"
	"slices"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

// Difference is what media servers and media folders disagree about.
type Difference struct {
	Kind   string
	TMDBID int64
	Name   string
	Year   int
	// A whole title that only one side has.
	NotOnServer bool
	NotOnDisk   bool
	// Episodes only one side has, as season and number.
	OnlyDisk   [][2]int
	OnlyServer [][2]int
	// Stale is set if one side could not be read completely the last time, which
	// explains most differences.
	Stale bool
}

// Any reports whether there is a difference.
func (d Difference) Any() bool {
	return d.NotOnServer || d.NotOnDisk || len(d.OnlyDisk) > 0 || len(d.OnlyServer) > 0
}

func (inv *inventory) difference(kind, key string) Difference {
	server, files := inv.servers[key], inv.disk[key]
	out := Difference{Kind: kind}
	switch {
	case server == nil && files == nil:
		return out
	case server == nil:
		// Without any server, nothing is missing there.
		out.Name, out.Year, out.Stale, out.NotOnServer = files.name, files.year, files.stale, len(inv.servers) > 0
		return out
	case files == nil:
		out.Name, out.Year, out.Stale, out.NotOnDisk = server.name, server.year, server.stale, inv.folders[kind]
		return out
	}
	out.Name, out.Year, out.Stale = server.name, server.year, server.stale || files.stale
	out.OnlyDisk, out.OnlyServer = missing(files.episodes, server.episodes), missing(server.episodes, files.episodes)
	return out
}

func missing(from, in map[[2]int]bool) [][2]int {
	var out [][2]int
	for ep := range from {
		if !in[ep] {
			out = append(out, ep)
		}
	}
	slices.SortFunc(out, func(a, b [2]int) int { return cmp.Or(cmp.Compare(a[0], b[0]), cmp.Compare(a[1], b[1])) })
	return out
}

// Differences lists the titles media servers and media folders disagree about. The
// library counts what either of them has; this list explains the rest.
func (s *Service) Differences(ctx context.Context, actor domain.Actor) ([]Difference, error) {
	if !actor.Can(domain.LibraryView) {
		return nil, domain.ErrForbidden
	}
	inv, err := s.inventory(ctx)
	if err != nil || len(inv.servers) == 0 || len(inv.folders) == 0 {
		return nil, err
	}
	var out []Difference
	for _, item := range inv.catalog.Items {
		id := item.TMDBID()
		if id <= 0 || item.WatchOnly {
			continue
		}
		kind := media.MediaMovie
		if item.Type == media.Series {
			kind = media.MediaSeries
		}
		if d := inv.difference(kind, item.Key()); d.Any() {
			d.TMDBID = id
			out = append(out, d)
		}
	}
	slices.SortStableFunc(out, func(a, b Difference) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Year, b.Year)) })
	return out, nil
}
