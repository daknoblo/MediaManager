package planning

import (
	"cmp"
	"context"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/connectors/tmdb"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

// Orders of the discover list.
const (
	SortPopular = tmdb.SortPopular
	SortNewest  = tmdb.SortNewest
	SortRating  = tmdb.SortRating
)

// newWindow is how far back new releases reach. TMDB knows release dates only,
// not since when a provider has a title.
const newWindow = 120 * 24 * time.Hour

const maxQuery = 200

// Filter selects titles from the offer of the chosen providers.
type Filter struct {
	Query         string // search all of TMDB instead of the offer
	Kind          string // MediaMovie, MediaSeries or empty for both
	Genre         int
	YearFrom      int
	YearTo        int
	MinRating     float64
	Provider      string // one group, empty for all chosen ones
	Subscribed    bool   // only services the person pays for
	New           bool   // only recent releases
	Sort          string
	Page          int
	HideOwned     bool
	HideWatched   bool
	HideAbandoned bool
}

func (f *Filter) normalize() {
	if f.Kind != media.MediaMovie && f.Kind != media.MediaSeries {
		f.Kind = ""
	}
	switch f.Sort {
	case SortNewest, SortRating:
	default:
		f.Sort = SortPopular
	}
	f.Page = max(1, min(f.Page, tmdb.MaxPages))
	f.MinRating = math.Floor(max(0, min(f.MinRating, 10)))
	for _, year := range []*int{&f.YearFrom, &f.YearTo} {
		if *year < 1870 || *year > 2200 {
			*year = 0
		}
	}
	f.Query = strings.TrimSpace(f.Query)
}

// Found is one title of a discover list.
type Found struct {
	Kind     string
	TMDBID   int64
	Name     string
	Date     string
	Poster   string
	Overview string
	Rating   float64
	Status   domain.WatchStatus
	Owned    bool
	weight   float64
}

// Genre can be chosen as a filter. Movie genres stand for the matching series
// genre as well.
type Genre struct {
	ID   int
	Name string
}

// Result is one page of a discover list.
type Result struct {
	Filter    Filter // as applied
	Providers []ProviderGroup
	Loading   bool // the list of providers is still being loaded
	Genres    []Genre
	Titles    []Found
	Hidden    int // left out by the filters on the person's own data
	Pages     int
	Total     int
}

// TMDB splits genres differently for series. Series genres reached through a
// movie genre are left out of the combined list.
var seriesGenre = map[int]int{28: 10759, 12: 10759, 878: 10765, 14: 10765, 10752: 10768}

func genreFor(id int, series bool) int {
	if series {
		if other, ok := seriesGenre[id]; ok {
			return other
		}
	}
	return id
}

// Discover returns one page of the offer. Without chosen providers it returns
// no titles, only what is needed to choose some.
func (s *Service) Discover(ctx context.Context, actor domain.Actor, f Filter) (Result, error) {
	if !actor.Member() {
		return Result{}, domain.ErrForbidden
	}
	f.normalize()
	if len([]rune(f.Query)) > maxQuery {
		return Result{Filter: f}, ErrInvalid
	}
	r := Result{Filter: f}
	groups, loading, err := s.Providers(ctx, actor)
	if err != nil {
		return r, err
	}
	r.Loading = loading
	for _, g := range groups {
		if g.Active && (g.Wanted || g.Subscribed) {
			r.Providers = append(r.Providers, g)
		}
	}
	if !s.Configured() {
		return r, ErrNotConfigured
	}
	client := s.clientFor()
	if f.Query != "" {
		return s.search(ctx, actor, client, r)
	}
	ids := selectProviders(r.Providers, f)
	if len(ids) == 0 {
		return r, nil
	}
	ctx, done, err := s.titles.Personal(ctx, actor.UserID, 2)
	if err != nil {
		return r, err
	}
	defer done()
	movies, series, err := genres(ctx, client)
	if err != nil {
		return r, translate(err)
	}
	r.Genres = combineGenres(movies, series, f.Kind)

	query := tmdb.Discover{Region: s.Region(), Providers: ids, YearFrom: f.YearFrom, YearTo: f.YearTo, MinRating: f.MinRating,
		Sort: f.Sort, Page: f.Page, SubscriptionOffers: true}
	today := s.now() // where the people are, not in UTC
	if f.New || f.Sort == SortNewest {
		query.ReleasedUntil = today // announced titles are in the calendar
	}
	if f.New {
		query.ReleasedAfter, query.Sort = today.Add(-newWindow), SortNewest
	}
	for _, isSeries := range []bool{false, true} {
		kind, known := media.MediaMovie, movies
		if isSeries {
			kind, known = media.MediaSeries, series
		}
		if f.Kind != "" && f.Kind != kind {
			continue
		}
		q := query
		q.Series, q.Genre = isSeries, genreFor(f.Genre, isSeries)
		if q.Genre > 0 && !slices.ContainsFunc(known, func(g tmdb.Genre) bool { return g.ID == q.Genre }) {
			continue // no such titles of this kind
		}
		page, err := client.Discover(ctx, q)
		if err != nil {
			return r, translate(err)
		}
		r.Pages, r.Total = max(r.Pages, page.TotalPages), r.Total+page.TotalResults
		for _, m := range page.Results {
			r.Titles = append(r.Titles, found(m, kind, query.Sort))
		}
	}
	slices.SortStableFunc(r.Titles, func(a, b Found) int { return cmp.Compare(b.weight, a.weight) })
	return s.personalize(ctx, actor, r)
}

// selectProviders returns the providers to ask for. "Want to see" decides; as
// long as nothing is marked that way, subscriptions stand in for it.
func selectProviders(groups []ProviderGroup, f Filter) []int64 {
	anyWanted := slices.ContainsFunc(groups, func(g ProviderGroup) bool { return g.Wanted })
	var ids []int64
	for _, g := range groups {
		switch {
		case f.Provider != "":
			if g.Key != f.Provider {
				continue
			}
		case f.Subscribed:
			if !g.Subscribed {
				continue
			}
		case anyWanted && !g.Wanted:
			continue
		}
		for _, p := range g.Members {
			if p.Active {
				ids = append(ids, p.ID)
			}
		}
	}
	return ids
}

func (s *Service) search(ctx context.Context, actor domain.Actor, client *tmdb.Client, r Result) (Result, error) {
	ctx, done, err := s.titles.Personal(ctx, actor.UserID, 2)
	if err != nil {
		return r, err
	}
	defer done()
	r.Pages = 1
	for _, k := range []struct{ kind, search string }{{media.MediaMovie, media.Movie}, {media.MediaSeries, media.Series}} {
		if r.Filter.Kind != "" && r.Filter.Kind != k.kind {
			continue
		}
		results, err := client.SearchTitles(ctx, k.search, r.Filter.Query)
		if err != nil {
			return r, translate(err)
		}
		for i, m := range results {
			t := found(m, k.kind, SortPopular)
			t.weight = -float64(i) // keep TMDB's order of relevance, alternating kinds
			r.Titles = append(r.Titles, t)
		}
	}
	slices.SortStableFunc(r.Titles, func(a, b Found) int { return cmp.Compare(b.weight, a.weight) })
	// Someone looking for a title wants to find it, whatever its status.
	r.Filter.HideOwned, r.Filter.HideWatched, r.Filter.HideAbandoned = false, false, false
	r.Total = len(r.Titles)
	return s.personalize(ctx, actor, r)
}

func (s *Service) personalize(ctx context.Context, actor domain.Actor, r Result) (Result, error) {
	statuses, err := s.store.UserStatuses(ctx, actor.UserID)
	if err != nil {
		return r, err
	}
	owned, err := s.library.Owned(ctx)
	if err != nil {
		return r, err
	}
	seen, err := s.store.SeenKeys(ctx, actor.UserID)
	if err != nil {
		return r, err
	}
	kept := r.Titles[:0]
	for _, t := range r.Titles {
		key := media.Key(t.Kind, t.TMDBID)
		t.Status, t.Owned = statuses[key], owned[key]
		if (r.Filter.HideOwned && t.Owned) || (r.Filter.HideWatched && (t.Status == domain.StatusWatched || (t.Status == "" && seen[key]))) ||
			(r.Filter.HideAbandoned && t.Status == domain.StatusDropped) {
			r.Hidden++
			continue
		}
		kept = append(kept, t)
	}
	r.Titles = kept
	return r, nil
}

func found(m tmdb.MediaResult, kind, sort string) Found {
	t := Found{Kind: kind, TMDBID: m.ID, Name: m.DisplayTitle(), Date: m.ReleaseDate, Poster: m.PosterPath, Overview: m.Overview, Rating: m.VoteAverage}
	if t.Date == "" {
		t.Date = m.FirstAirDate
	}
	switch sort {
	case SortNewest:
		if at, err := time.Parse(time.DateOnly, t.Date); err == nil {
			t.weight = float64(at.Unix())
		}
	case SortRating:
		t.weight = m.VoteAverage
	default:
		t.weight = m.Popularity
	}
	return t
}

func genres(ctx context.Context, client *tmdb.Client) (movies, series []tmdb.Genre, err error) {
	movies, err = client.MovieGenres(ctx)
	if err == nil {
		series, err = client.TVGenres(ctx)
	}
	return movies, series, err
}

func combineGenres(movies, series []tmdb.Genre, kind string) []Genre {
	seen := map[int]bool{}
	var out []Genre
	add := func(g tmdb.Genre) {
		if !seen[g.ID] {
			seen[g.ID] = true
			out = append(out, Genre(g))
		}
	}
	reached := map[int]bool{}
	if kind != media.MediaSeries {
		for _, g := range movies {
			add(g)
			if other, ok := seriesGenre[g.ID]; ok {
				reached[other] = true
			}
		}
	}
	if kind != media.MediaMovie {
		for _, g := range series {
			if !reached[g.ID] {
				add(g)
			}
		}
	}
	slices.SortFunc(out, func(a, b Genre) int { return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return out
}
