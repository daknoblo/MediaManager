package library

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

// Owned titles per page of the list.
const (
	pageSize = 60
	maxPage  = 10_000
)

// ListQuery selects titles of the inventory.
type ListQuery struct {
	Query string
	Kind  string // media.MediaMovie, media.MediaSeries or empty for both
	Page  int
	Size  int // titles per page, 0 for the usual number
}

// Listed is one owned title. State is only set for accounts that may see the
// library.
type Listed struct {
	Kind   string
	TMDBID int64 // zero if the title is not resolved, negative if TMDB does not know it
	Name   string
	Year   int
	Poster string
	State  string // media.Ownership...
	Files  *FileSummary
}

// List is one page of owned titles. How many there are is only set for accounts
// that may see the library.
type List struct {
	Query  ListQuery
	Titles []Listed
	More   bool // another page follows
	Total  int
	Pages  int
}

// Titles lists what is owned. Where a title is and what is missing stays with
// accounts that may see the library.
func (s *Service) Titles(ctx context.Context, actor domain.Actor, q ListQuery) (List, error) {
	if !actor.Approved() {
		return List{}, domain.ErrForbidden
	}
	q.Query = strings.TrimSpace(q.Query)
	if q.Kind != media.MediaMovie && q.Kind != media.MediaSeries {
		q.Kind = ""
	}
	out := List{Query: q}
	catalog, err := s.Catalog(ctx)
	if err != nil {
		return out, err
	}
	needle := strings.ToLower(q.Query)
	var all []Listed
	for _, item := range catalog.Items {
		kind := strings.ToLower(item.Type)
		if item.WatchOnly || (q.Kind != "" && kind != q.Kind) || !strings.Contains(strings.ToLower(item.Name), needle) {
			continue
		}
		all = append(all, Listed{Kind: kind, TMDBID: item.TMDBID(), Name: item.Name, Year: item.ProductionYear})
	}
	if s.files != nil {
		own, err := s.files.Own(ctx, actor)
		if err != nil {
			return out, err
		}
		for _, f := range own {
			if (q.Kind != "" && f.Kind != q.Kind) || !strings.Contains(strings.ToLower(f.Name), needle) {
				continue
			}
			l := Listed{Kind: f.Kind, TMDBID: f.TMDBID, Name: f.Name, Year: f.Year}
			if actor.Can(domain.LibraryView) {
				l.Files = &f
			}
			all = append(all, l)
		}
	}
	if s.files != nil && actor.Can(domain.LibraryView) {
		files, err := s.files.Summaries(ctx, actor)
		if err != nil {
			return out, err
		}
		for i := range all {
			if f, ok := files[media.Key(all[i].Kind, all[i].TMDBID)]; ok {
				f.Hidden = false // a media server has the title, so everybody may know it
				all[i].Files = &f
				delete(files, media.Key(all[i].Kind, all[i].TMDBID))
			}
		}
		// Administrators also see what is only in hidden folders.
		for _, f := range files {
			if f.Hidden && !media.Own(f.TMDBID) && (q.Kind == "" || f.Kind == q.Kind) && strings.Contains(strings.ToLower(f.Name), needle) {
				all = append(all, Listed{Kind: f.Kind, TMDBID: f.TMDBID, Name: f.Name, Year: f.Year, Files: &f})
			}
		}
	}
	slices.SortStableFunc(all, func(a, b Listed) int {
		return cmp.Or(cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(a.Year, b.Year), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.TMDBID, b.TMDBID))
	})
	size := pageSize
	if q.Size > 0 {
		size = q.Size
	}
	pages := max(1, (len(all)+size-1)/size)
	if actor.Can(domain.LibraryView) {
		out.Total, out.Pages = len(all), pages
		q.Page = min(q.Page, pages)
	}
	// For others, the last page does not reveal itself: beyond it, all are empty.
	out.Query.Page = max(1, min(q.Page, maxPage))
	out.More = out.Query.Page < pages
	from := min((out.Query.Page-1)*size, len(all))
	out.Titles = all[from:min(len(all), from+size)]

	keys := make([]string, 0, len(out.Titles))
	entries := make([]media.VirtualEntry, 0, len(out.Titles))
	for _, t := range out.Titles {
		keys = append(keys, media.Key(t.Kind, t.TMDBID))
		entries = append(entries, media.VirtualEntry{Type: t.Kind, TMDBID: t.TMDBID})
	}
	posters, err := s.store.Posters(ctx, keys)
	if err != nil {
		return out, err
	}
	var states map[string]string
	if actor.Can(domain.LibraryView) {
		if states, err = s.states(ctx, entries); err != nil {
			return out, err
		}
	}
	for i := range out.Titles {
		out.Titles[i].Poster, out.Titles[i].State = posters[keys[i]], states[keys[i]]
	}
	return out, nil
}

func (s *Service) states(ctx context.Context, entries []media.VirtualEntry) (map[string]string, error) {
	run, err := s.CurrentRun(ctx)
	if err != nil {
		return nil, err
	}
	latest, err := s.store.LatestRun(ctx)
	if err != nil {
		return nil, err
	}
	return s.Ownership(entries, run, latest, false), nil
}

// State is what the inventory knows about one title.
type State struct {
	References []media.Reference // servers and libraries, without the virtual collection
	Ownership  string            // media.Ownership..., empty if not owned
	Tracked    bool              // on the shared virtual collection
	Stat       *media.MediaStat
	Findings   []media.Finding
	Difference Difference // between media servers and media folders
	// Series is the series of movies it is missing in, for a movie that is a gap in it.
	Series string
	Hidden []HiddenGap // what does not count of it
}

// TitleState returns where a title is and what is missing.
func (s *Service) TitleState(ctx context.Context, actor domain.Actor, kind string, id int64) (State, error) {
	var out State
	if !actor.Can(domain.LibraryView) {
		return out, domain.ErrForbidden
	}
	inv, err := s.inventory(ctx)
	if err != nil {
		return out, err
	}
	catalog, key := inv.catalog, media.Key(kind, id)
	out.Difference = inv.difference(kind, key)
	for _, item := range catalog.Items {
		if item.Key() != key {
			continue
		}
		for _, ref := range item.References {
			if ref.Type == media.Virtual {
				out.Tracked = true
			} else {
				out.References = append(out.References, ref)
			}
		}
	}
	run, err := s.CurrentRun(ctx)
	if err != nil || run == nil {
		return out, err
	}
	for i := range run.Media {
		if m := &run.Media[i]; media.Key(m.Type, m.TMDBID) == key {
			out.Stat = m
		}
	}
	states, err := s.states(ctx, []media.VirtualEntry{{Type: kind, TMDBID: id}})
	if err != nil {
		return out, err
	}
	out.Ownership = states[key]
	findings, err := s.Findings(ctx, run)
	if err != nil {
		return out, err
	}
	for _, f := range findings {
		if f.Kind != media.KindMissingCollection && media.Key(f.MediaType, f.TMDBID) == key {
			out.Findings = append(out.Findings, f)
		}
		if f.Kind == media.KindMissingCollection && kind == media.MediaMovie && slices.ContainsFunc(partsOf(f), func(p part) bool { return p.TMDBID == id }) {
			out.Series = f.Title
		}
	}
	hidden, err := s.Hidden(ctx, actor)
	for _, v := range hidden {
		if v.Kind == kind && v.TMDBID == id {
			out.Hidden = append(out.Hidden, v)
		}
	}
	return out, err
}
