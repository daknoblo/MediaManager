package acquisition

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/acquisition/fakes"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
)

func (f *fixture) gapsDaily(n int) {
	f.t.Helper()
	settings := f.cfg.Get()
	settings.Downloads.Gaps = config.GapSettings{Enabled: n > 0, PerDay: max(n, 1)}
	if err := f.cfg.Save(settings); err != nil {
		f.t.Fatal(err)
	}
}

// gap describes something missing for publish.
type gap struct {
	kind     string
	id       int64
	season   int
	episodes []int
	total    int
	date     string // of everything
	unsure   bool
}

// publish replaces the comparison with one that has found these gaps.
func (f *fixture) publish(list ...gap) {
	f.t.Helper()
	ctx := f.t.Context()
	var out []media.Finding
	var stats []media.MediaStat
	for _, g := range list {
		stats = append(stats, media.MediaStat{Type: g.kind, TMDBID: g.id, Title: "Title", Unconfirmed: g.unsure})
		if g.kind == media.MediaMovie {
			raw, _ := json.Marshal(map[string]any{"releaseDate": g.date})
			out = append(out, media.Finding{Kind: media.KindMissingMovie, MediaType: g.kind, TMDBID: g.id, Title: "Title", Details: string(raw)})
			continue
		}
		dates := map[string]string{}
		for _, n := range g.episodes {
			dates[strconv.Itoa(n)] = g.date
		}
		raw, _ := json.Marshal(map[string]any{"seasonNumber": g.season, "episodeCount": g.total, "missingEpisodes": g.episodes, "airDates": dates})
		out = append(out, media.Finding{Kind: media.KindMissingEpisodes, MediaType: g.kind, TMDBID: g.id, Title: "Title", SeasonNumber: &g.season, Details: string(raw)})
	}
	_, revision, err := f.st.VirtualEntries(ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	id, err := f.st.StartScanRun(ctx)
	if err == nil {
		err = f.st.PublishScan(ctx, id, out, nil, stats, nil, media.RunMetadata{Revision: revision})
	}
	if err != nil {
		f.t.Fatal(err)
	}
}

// pass lets time pass and looks for gaps as the timetable does.
func (f *fixture) pass(after time.Duration) {
	f.t.Helper()
	f.clock = f.clock.Add(after)
	if err := f.searchGaps(f.t.Context()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) results() []store.Search {
	f.t.Helper()
	list, err := f.st.FoundForGaps(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	return list
}

func (f *fixture) gapState(who domain.Actor) GapState {
	f.t.Helper()
	out, err := f.GapState(f.t.Context(), who)
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

var (
	oldMovie  = gap{kind: media.MediaMovie, id: 1, date: "2015-03-01"}
	wholeOne  = gap{kind: media.MediaSeries, id: 1, season: 1, episodes: []int{1, 2}, total: 2, date: "2015-04-01"}
	oneOfMany = gap{kind: media.MediaSeries, id: 1, season: 1, episodes: []int{2}, total: 10, date: "2015-04-01"}
)

func offers(q url.Values) []fakes.Offer {
	if q.Get("type") == "tvsearch" {
		return []fakes.Offer{{Name: "Neon.Harbour.S01.1080p.WEB.x265-GRP", Size: 3e9}, {Name: "Neon.Harbour.S01E02.1080p.WEB.x265-GRP", Size: 1e9}}
	}
	return []fakes.Offer{{Name: "Glasshouse.2015.German.1080p.WEB.x265-GRP", Size: 5e9}, {Name: "Other.Movie.1999.1080p.WEB.x265-GRP", Size: 5e9}}
}

func TestTheRegularSearchFindsGapsAndLoadsNothing(t *testing.T) {
	t.Parallel()
	f := newFixture(t, surveyIndexer())
	f.prow.Answer = offers
	f.publish(oldMovie, wholeOne)
	f.gapsDaily(0)
	f.pass(time.Hour)
	if len(f.prow.Asked()) != 0 {
		t.Fatal("it asks though it is switched off")
	}
	f.gapsDaily(10)
	for range 40 {
		f.pass(3 * time.Hour) // five days
	}
	if n := len(f.prow.Asked()); n != 2 {
		t.Fatalf("asked %d times for two gaps", n)
	}
	found := f.results()
	if len(found) != 2 || found[0].Found+found[1].Found != 2 {
		t.Fatalf("only what fits, and the season instead of its episodes: %+v", found)
	}
	for _, q := range found {
		r := f.result(f.loader, q.ID)
		if len(r.Offers) != 1 || !r.Offers[0].Fits || len(r.Offers[0].For) == 0 || q.Origin != domain.OriginGap || q.UserID != 0 {
			t.Fatalf("%+v", r)
		}
		if _, err := f.Confirm(t.Context(), domain.SystemActor(), r.Offers[0].ID, true, false); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("something loads by itself: %v", err)
		}
	}
	if err := f.searchWishes(t.Context()); err != nil {
		t.Fatal(err)
	}
	downloads, err := f.st.Downloads(t.Context(), 10)
	if err != nil || len(downloads) != 0 || f.sab.Adds != 0 || f.prow.Loads != 0 {
		t.Fatalf("%+v %v", downloads, err)
	}
	if s := f.gapState(f.viewer); s != (GapState{Enabled: true, Configured: true}) {
		t.Fatalf("a viewer could work out what was wished for: %+v", s)
	}
	if s := f.gapState(f.loader); s.Total != 2 || s.Asked != 2 || s.Found != 2 || s.Days != 0 || s.Next.Before(f.clock) {
		t.Fatalf("%+v", s)
	}
	// Somebody chooses, and only that is loaded.
	r := f.result(f.loader, found[0].ID)
	receipt, err := f.Confirm(t.Context(), f.loader, r.Offers[0].ID, false, false)
	if err != nil || !receipt.Fresh {
		t.Fatalf("%+v, %v", receipt, err)
	}
	if f.step(receipt.Download); f.sab.Adds != 1 {
		t.Fatal("not handed over")
	}
	// After a month it is looked whether the other one is still offered. The one that was
	// loaded three days ago and did not arrive gets its turn as well.
	f.pass(27 * surveyDay)
	f.pass(3 * time.Hour)
	if n := len(f.prow.Asked()); n < 3 || len(f.results()) != 2 {
		t.Fatalf("%d %+v", n, f.results())
	}
}

func TestDismissedReleasesAreNotShownAgain(t *testing.T) {
	t.Parallel()
	f := newFixture(t, surveyIndexer())
	second := false
	f.prow.Answer = func(q url.Values) []fakes.Offer {
		if second {
			return append(offers(q), fakes.Offer{Name: "Glasshouse.2015.German.1080p.WEB.x264-NEW", Size: 6e9})
		}
		return offers(q)
	}
	f.publish(oldMovie)
	f.gapsDaily(5)
	f.pass(time.Hour)
	id := f.results()[0].ID
	for name, who := range map[string]domain.Actor{"viewer": f.viewer, "wisher": f.wisher} {
		if err := f.DismissFound(t.Context(), who, id); err == nil {
			t.Errorf("%s may turn it down", name)
		}
	}
	other := f.search(f.loader, movie)
	if err := f.DismissFound(t.Context(), f.loader, other.ID); !errors.Is(err, ErrState) {
		t.Errorf("somebody's own search: %v", err)
	}
	if err := f.DismissFound(t.Context(), f.loader, id); err != nil {
		t.Fatal(err)
	}
	asked := len(f.prow.Asked())
	f.pass(6 * surveyDay)
	if len(f.prow.Asked()) != asked {
		t.Error("it asks again at once")
	}
	f.pass(2 * surveyDay)
	if len(f.prow.Asked()) != asked+1 || len(f.results()) != 0 {
		t.Fatalf("%d, %+v", len(f.prow.Asked()), f.results())
	}
	f.prow.Set(func() { second = true })
	f.pass(15 * surveyDay)
	if found := f.results(); len(found) != 1 || found[0].Found != 1 {
		t.Fatalf("something new is shown: %+v", found)
	}
}

func TestWhatIsNeverLookedFor(t *testing.T) {
	t.Parallel()
	hide := func(refs ...library.GapRef) func(*fixture) error {
		return func(f *fixture) error { return f.library.HideGaps(f.t.Context(), f.loader, refs, "") }
	}
	future := time.Now().AddDate(0, 0, 3).Format(time.DateOnly)
	for name, tc := range map[string]struct {
		gap     gap
		prepare func(*fixture) error
		asked   int
	}{
		"control":            {oldMovie, nil, 1},
		"not certain":        {gap{kind: media.MediaMovie, id: 1, date: "2015-03-01", unsure: true}, nil, 0},
		"not out yet":        {gap{kind: media.MediaMovie, id: 3, date: future}, nil, 0},
		"without TMDB":       {gap{kind: media.MediaMovie, id: 0, date: "2015-03-01"}, nil, 0},
		"hidden movie":       {oldMovie, hide(library.GapRef{Kind: media.MediaMovie, TMDBID: 1, Season: media.AllOf, Episode: media.AllOf}), 0},
		"hidden series":      {wholeOne, hide(library.GapRef{Kind: media.MediaSeries, TMDBID: 1, Season: media.AllOf, Episode: media.AllOf}), 0},
		"hidden season":      {wholeOne, hide(library.GapRef{Kind: media.MediaSeries, TMDBID: 1, Season: 1, Episode: media.AllOf}), 0},
		"hidden episodes":    {wholeOne, hide(library.GapRef{Kind: media.MediaSeries, TMDBID: 1, Season: 1, Episode: 1}, library.GapRef{Kind: media.MediaSeries, TMDBID: 1, Season: 1, Episode: 2}), 0},
		"one hidden episode": {wholeOne, hide(library.GapRef{Kind: media.MediaSeries, TMDBID: 1, Season: 1, Episode: 1}), 1},
		"approved wish": {oldMovie, func(f *fixture) error {
			if err := f.st.AddWish(f.t.Context(), f.wisher.UserID, media.Title{Kind: media.MediaMovie, TMDBID: 1, Name: "Glasshouse"}, 0, ""); err != nil {
				return err
			}
			own, err := f.st.WishesOf(f.t.Context(), f.wisher.UserID, 1)
			if err != nil {
				return err
			}
			if err := f.wish.Decide(f.t.Context(), f.loader, own[0].ID, true, "", false); err != nil {
				return err
			}
			q, err := f.st.Searches(f.t.Context(), 1)
			if err != nil {
				return err
			}
			f.runSearch(q[0].ID)
			f.prow.Set(func() { f.prow.Searches = nil })
			return nil
		}, 0},
		"on its way": {oldMovie, func(f *fixture) error {
			f.confirm()
			f.prow.Set(func() { f.prow.Searches = nil })
			return nil
		}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			ix := surveyIndexer()
			ix.Releases = []string{"Glasshouse.2015.1080p.WEB.x264-GRP"}
			f := newFixture(t, ix)
			f.publish(tc.gap)
			if tc.prepare != nil {
				if err := tc.prepare(f); err != nil {
					t.Fatal(err)
				}
			}
			f.gapsDaily(20)
			for range 4 {
				f.pass(5 * time.Hour)
			}
			if n := len(f.prow.Asked()); n != tc.asked {
				t.Errorf("asked %d times", n)
			}
		})
	}
}

// Whatever is hidden takes along what was found for it, also if that happens in the middle of
// a search.
func TestHidingDropsWhatWasFound(t *testing.T) {
	t.Parallel()
	episode := func(n int) library.GapRef {
		return library.GapRef{Kind: media.MediaSeries, TMDBID: 1, Season: 1, Episode: n}
	}
	f := newFixture(t, surveyIndexer())
	f.prow.Answer = offers
	f.publish(wholeOne)
	f.gapsDaily(5)
	f.pass(time.Hour)
	if err := f.library.HideGaps(t.Context(), f.loader, []library.GapRef{episode(1)}, ""); err != nil || len(f.results()) != 1 {
		t.Fatalf("the season is still wanted: %+v, %v", f.results(), err)
	}
	if err := f.library.HideGaps(t.Context(), f.loader, []library.GapRef{episode(2)}, ""); err != nil || len(f.results()) != 0 {
		t.Fatalf("%+v, %v", f.results(), err)
	}

	g := newFixture(t, surveyIndexer())
	g.publish(oldMovie)
	g.gapsDaily(5)
	g.prow.Answer = func(q url.Values) []fakes.Offer {
		if err := g.library.HideGaps(t.Context(), g.loader, []library.GapRef{{Kind: media.MediaMovie, TMDBID: 1, Season: media.AllOf, Episode: media.AllOf}}, ""); err != nil {
			t.Error(err)
		}
		return offers(q)
	}
	g.pass(time.Hour)
	if len(g.prow.Asked()) != 1 || len(g.results()) != 0 {
		t.Fatalf("%+v", g.results())
	}
}

func TestResultsDisappearOnceItIsThere(t *testing.T) {
	t.Parallel()
	f := newFixture(t, surveyIndexer())
	f.prow.Answer = offers
	f.publish(oldMovie, wholeOne)
	f.gapsDaily(20)
	f.pass(time.Hour)
	f.pass(3 * time.Hour)
	if len(f.results()) != 2 {
		t.Fatalf("%+v", f.results())
	}
	f.file("movies", domain.RoleMovies, false, "Glasshouse (2015).mkv", media.MediaMovie, 1, 12, 1080, "de")
	f.file("shows", domain.RoleSeries, false, "Neon Harbour/Season 1/Neon Harbour S01E01.mkv", media.MediaSeries, 1, 4, 1080, "en")
	f.pass(time.Hour)
	if left := f.results(); len(left) != 1 || left[0].Title.Kind != media.MediaSeries {
		t.Fatalf("%+v", left)
	}
}

func TestPeopleComeBeforeTheRegularSearch(t *testing.T) {
	t.Parallel()
	ix := surveyIndexer()
	f := newFixture(t, ix)
	f.publish(oldMovie, wholeOne)
	f.gapsDaily(10)
	id, err := f.StartSearch(t.Context(), f.loader, SearchRequest{Kind: media.MediaSeries, TMDBID: 1})
	if err != nil {
		t.Fatal(err)
	}
	f.pass(time.Hour)
	if len(f.prow.Asked()) != 0 || f.gapState(f.loader).Pause != PauseSearches {
		t.Fatalf("%v %+v", f.prow.Asked(), f.gapState(f.loader))
	}
	f.runSearch(id)
	// The last tenth is for people, whatever is set as reserve.
	settings := f.cfg.Get()
	settings.Downloads.ReservePercent = 0
	if err := f.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	f.prow.Set(func() { ix.Queries = 90 })
	f.pass(time.Hour)
	if f.queries(ix) != 90 || f.gapState(f.loader).Pause != domain.ProblemReserve {
		t.Fatalf("%d %+v", f.queries(ix), f.gapState(f.loader))
	}
	f.prow.Set(func() { ix.Queries = 89 })
	f.pass(time.Hour)
	if f.queries(ix) != 90 {
		t.Fatalf("%d", f.queries(ix))
	}
}

// Weeks in which the regular search and the survey share their indexers with people, another
// program, outages, lost answers and restarts. Neither touches the reserve nor asks for more
// than is set for a day, and nothing is ever loaded.
func TestTheRegularSearchNeverTouchesTheReserve(t *testing.T) {
	t.Parallel()
	for seed := range uint64(3) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			r := rand.New(rand.NewPCG(seed, 35))
			one, two := surveyIndexer(), &fakes.Indexer{ID: 2, Name: "Two", QueryLimit: 7}
			f := newFixture(t, one, two)
			f.prow.Answer = offers
			gaps := []gap{oldMovie, wholeOne, {kind: media.MediaSeries, id: 1, season: 2, episodes: []int{1, 2}, total: 2, date: time.Now().Format(time.DateOnly)}}
			for id := range int64(40) {
				gaps = append(gaps, gap{kind: media.MediaMovie, id: 100 + id, date: "2015-01-01"})
				f.file("movies", domain.RoleMovies, false, fmt.Sprintf("Reihe %d (2015).mkv", 150+id), media.MediaMovie, 150+id, 10, 1080, "de")
			}
			f.publish(gaps...)
			const perDay = 4
			f.gapsDaily(perDay)
			f.surveyDaily(3)
			alone, asked := false, 0
			f.prow.Before = func(ix *fakes.Indexer) {
				if !alone {
					return
				}
				if asked++; ix.Queries+1 > ix.QueryLimit*90/100 {
					t.Errorf("%s was asked after %d of %d", ix.Name, ix.Queries, ix.QueryLimit)
				}
			}
			var days []time.Time
			for range 300 {
				step := time.Duration(r.IntN(300)) * time.Minute
				f.prow.Set(func() {
					for _, ix := range f.prow.Indexers {
						ix.Queries = min(max(0, ix.Queries-r.IntN(ix.QueryLimit/4+1))+r.IntN(ix.QueryLimit/3+1), ix.QueryLimit)
					}
					f.prow.Down, f.prow.Lost = r.IntN(8) == 0, r.IntN(6) == 0
				})
				if r.IntN(10) == 0 {
					f.start()
				}
				if r.IntN(5) == 0 {
					if id, err := f.StartSearch(t.Context(), f.loader, SearchRequest{Kind: media.MediaMovie, TMDBID: 1, Again: true}); err == nil {
						_ = f.searchTask(t.Context(), domain.Task{Payload: []byte(`{"id":` + itoa(id) + `}`)})
						if err := f.st.SetSearch(t.Context(), id, domain.SearchCancelled, ""); err != nil {
							t.Fatal(err)
						}
					}
				}
				before := 0
				f.prow.Set(func() { before, alone = asked, true })
				f.pass(step)
				f.prow.Set(func() {
					if asked > before {
						days = append(days, f.clock)
					}
				})
				f.tick(0)
				f.prow.Set(func() { alone = false })
			}
			if len(days) < 10 {
				t.Fatalf("it hardly ever asks: %d", len(days))
			}
			for i, at := range days {
				if i >= perDay && at.Sub(days[i-perDay]) < surveyDay {
					t.Fatalf("more than %d within a day: %v", perDay, days[i-perDay:i+1])
				}
			}
			if list, err := f.st.Downloads(t.Context(), 10); err != nil || len(list) != 0 || f.sab.Adds != 0 {
				t.Fatalf("%+v, %v", list, err)
			}
		})
	}
}

func TestTurnsOfAGap(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 20, 12, 0, 0, 0, time.UTC)
	day := func(n int) string { return now.AddDate(0, 0, -n).Format(time.DateOnly) }
	film := func(date string) library.OpenGap {
		return library.OpenGap{Kind: media.MediaMovie, TMDBID: 1, Dates: map[int]string{0: date}}
	}
	season := func(total int, dates map[int]string) library.OpenGap {
		g := library.OpenGap{Kind: media.MediaSeries, TMDBID: 1, Season: 1, Total: total, Dates: dates}
		for n := range dates {
			g.Episodes = append(g.Episodes, n)
		}
		slices.Sort(g.Episodes)
		return g
	}
	specials := func(dates map[int]string) library.OpenGap {
		g := season(30, dates)
		g.Season = 0
		return g
	}
	asked := func(days, tries int) store.GapSearch {
		at := now.AddDate(0, 0, -days)
		return store.GapSearch{Kind: media.MediaMovie, TMDBID: 1, AskedAt: at, DoneAt: at, Tries: tries, Asks: tries}
	}
	for name, tc := range map[string]struct {
		gap     library.OpenGap
		known   store.GapSearch
		done    decided
		in      time.Duration // until it is its turn
		episode int
		fresh   bool
	}{
		"old, first time":            {film("2015-01-01"), store.GapSearch{}, nil, 0, 0, false},
		"no date":                    {film(""), store.GapSearch{}, nil, 0, 0, false},
		"next week":                  {film(day(-7)), store.GapSearch{}, nil, 7 * surveyDay, 0, false},
		"yesterday":                  {film(day(2)), store.GapSearch{}, nil, 0, 0, true},
		"new, every day":             {film(day(5)), asked(0, 0), nil, surveyDay, 0, true},
		"new, next day":              {film(day(5)), asked(1, 0), nil, 0, 0, true},
		"old, after one try":         {film("2015-01-01"), asked(6, 1), nil, surveyDay, 0, false},
		"old, after two tries":       {film("2015-01-01"), asked(13, 2), nil, surveyDay, 0, false},
		"old, after many tries":      {film("2015-01-01"), asked(59, 9), nil, surveyDay, 0, false},
		"somebody has to choose":     {film("2015-01-01"), asked(10, 0), decided{0: now.Add(-10 * surveyDay)}, 20 * surveyDay, 0, false},
		"one episode":                {season(10, map[int]string{4: "2015-01-01"}), store.GapSearch{}, nil, 0, 4, false},
		"most of a season":           {season(4, map[int]string{2: "2015-01-01", 3: "2015-01-08"}), store.GapSearch{}, nil, 0, 0, false},
		"few, the season first":      {season(10, map[int]string{2: "2015-01-01", 3: "2015-01-08"}), store.GapSearch{}, nil, 0, 0, false},
		"few, then an episode":       {season(10, map[int]string{2: "2015-01-01", 3: "2015-01-08"}), asked(7, 1), nil, 0, 2, false},
		"few, then the next":         {season(10, map[int]string{2: "2015-01-01", 3: "2015-01-08"}), asked(7, 2), nil, 0, 3, false},
		"few, all had their turn":    {season(10, map[int]string{2: "2015-01-01", 3: "2015-01-08"}), asked(7, 4), nil, 7 * surveyDay, 2, false},
		"a new one of a few":         {season(10, map[int]string{2: "2015-01-01", 9: day(2)}), asked(1, 2), nil, 0, 9, true},
		"and then the season":        {season(10, map[int]string{2: "2015-01-01", 9: day(2)}), asked(1, 1), nil, 0, 0, true},
		"every other day the season": {season(4, map[int]string{1: day(3), 2: day(3), 3: day(3), 4: day(3)}), asked(1, 2), nil, 0, 0, true},
		"and an episode between":     {season(4, map[int]string{1: day(3), 2: day(3), 3: day(3), 4: day(3)}), asked(1, 3), nil, 0, 2, true},
		"a whole new season":         {season(3, map[int]string{1: day(2), 2: day(2), 3: day(2)}), store.GapSearch{}, nil, 0, 0, true},
		"specials, a new one":        {specials(map[int]string{1: "2015-01-01", 5: day(2)}), asked(1, 1), nil, 0, 5, true},
		"specials, day by day":       {specials(map[int]string{1: "2015-01-01", 5: "2015-01-01", 7: "2015-01-01"}), asked(1, 2), nil, 0, 7, false},
		"specials, had a turn":       {specials(map[int]string{1: "2015-01-01", 5: "2015-01-01"}), asked(1, 2), nil, 6 * surveyDay, 1, false},
		"one is chosen for":          {season(10, map[int]string{2: "2015-01-01", 3: "2015-01-08"}), asked(7, 1), decided{2: now}, 0, 3, false},
		"new after a pack":           {season(10, map[int]string{2: "2015-01-01", 9: day(2)}), asked(5, 0), decided{0: now.AddDate(0, 0, -5)}, 0, 9, true},
		"next one tomorrow":          {season(10, map[int]string{2: "2015-01-01", 9: day(-1)}), asked(0, 0), decided{2: now}, surveyDay, 9, false},
	} {
		got := turnOf(tc.gap, tc.known, tc.done, now)
		if in := max(0, got.due.Sub(now)); in < tc.in-13*time.Hour || in > tc.in+37*time.Hour || (tc.in == 0) != (in == 0) || got.scope.Episode != tc.episode || got.fresh != tc.fresh {
			t.Errorf("%s: in %v, episode %d, fresh %v", name, in, got.scope.Episode, got.fresh)
		}
	}
}

func TestPlanGaps(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 20, 12, 0, 0, 0, time.UTC)
	film := func(id int64, date string, tracked bool) library.OpenGap {
		return library.OpenGap{Kind: media.MediaMovie, TMDBID: id, Dates: map[int]string{0: date}, Tracked: tracked}
	}
	var gaps []library.OpenGap
	for id := range int64(100) {
		gaps = append(gaps, film(id+1, "2015-01-01", false))
	}
	for id := range int64(6) {
		gaps = append(gaps, film(id+201, "2026-05-15", false), film(id+301, "2012-01-01", true))
	}
	// A whole round, a question at a time.
	known := map[int64]store.GapSearch{}
	var order []int64
	list := func() (out []store.GapSearch) {
		for _, v := range known {
			out = append(out, v)
		}
		return out
	}
	for at := now; len(order) < 40; at = at.Add(15 * time.Minute) {
		p := planGaps(gaps, list(), nil, 20, at)
		if p.today > 20 || len(p.next) > 1 {
			t.Fatalf("%d a day, %d at once", p.today, len(p.next))
		}
		for _, turn := range p.next {
			order = append(order, turn.gap.TMDBID)
			known[turn.gap.TMDBID] = store.GapSearch{Kind: media.MediaMovie, TMDBID: turn.gap.TMDBID, AskedAt: at, DoneAt: at, Tries: 1, Ahead: turn.ahead}
		}
	}
	first, older := order[:16], 0
	for _, id := range first {
		if id <= 100 {
			older++
		}
	}
	if older != 4 || order[0] < 200 {
		t.Errorf("new and followed ones first, a quarter older ones: %v", first)
	}
	again := map[int64]int{}
	for _, id := range order {
		if again[id]++; again[id] > 1 && (id < 200 || id > 300) {
			t.Errorf("%d again before others had their turn: %v", id, order)
		}
	}
	p := planGaps(gaps, []store.GapSearch{{Kind: media.MediaMovie, TMDBID: 1, AskedAt: now.Add(-time.Minute)}}, nil, 20, now)
	if p.pause != PauseLost || len(p.next) != 0 || !p.at.After(now) {
		t.Errorf("a question without an answer: %+v", p)
	}
	if p := planGaps(nil, nil, nil, 20, now); len(p.next) != 0 || !p.at.IsZero() || p.pause != "" {
		t.Errorf("nothing missing: %+v", p)
	}
}

func TestTheRegularSearchDoesNotTellAboutConcealedDownloads(t *testing.T) {
	t.Parallel()
	ix := surveyIndexer()
	ix.Releases = []string{"Glasshouse.2015.1080p.WEB.x264-GRP"}
	f := newFixture(t, ix)
	f.publish(oldMovie)
	f.gapsDaily(5)
	f.file("private", domain.RoleMovies, true, "Glasshouse (2015).mkv", media.MediaMovie, 1, 30, 720, "de")
	r := f.search(f.admin, SearchRequest{Kind: media.MediaMovie, TMDBID: 1, Purpose: domain.PurposeBetter})
	if len(r.Offers) == 0 {
		t.Skip("nothing better is offered")
	}
	if _, err := f.Confirm(t.Context(), f.admin, r.Offers[0].ID, false, false); err != nil {
		t.Fatal(err)
	}
	if s := f.gapState(f.loader); s.Found != 0 || s.Total != 1 {
		t.Errorf("%+v", s)
	}
	n := len(f.prow.Asked())
	if f.pass(time.Hour); len(f.prow.Asked()) != n+1 {
		t.Error("that it is not looked for tells about it")
	}
}

func TestFewEpisodesAreFoundOneByOne(t *testing.T) {
	t.Parallel()
	f := newFixture(t, surveyIndexer())
	f.prow.Answer = offers
	f.publish(oneOfMany)
	f.gapsDaily(5)
	f.pass(time.Hour)
	if found := f.results(); len(found) != 1 || found[0].Scope != (domain.Scope{Season: 1, Episode: 2}) {
		t.Fatalf("a whole season for one episode: %+v", found)
	}
}

// However many older gaps there are, new ones have their turn every day, and the other way round.
func TestNeitherNewNorOlderGapsStarve(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 20, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct{ perDay, fresh int }{{1, 1}, {2, 5}, {10, 12}, {20, 5}, {20, 40}, {200, 100}} {
		t.Run(fmt.Sprint(c), func(t *testing.T) {
			t.Parallel()
			var gaps []library.OpenGap
			for id := range int64(2000) {
				gaps = append(gaps, library.OpenGap{Kind: media.MediaMovie, TMDBID: id + 1, Dates: map[int]string{0: "2015-01-01"}})
			}
			for id := range c.fresh {
				gaps = append(gaps, library.OpenGap{Kind: media.MediaMovie, TMDBID: int64(id) + 5001, Dates: map[int]string{0: "2026-05-18"}})
			}
			known, fresh, older := map[int64]store.GapSearch{}, 0, 0
			for at := now; at.Before(now.Add(8 * surveyDay)); at = at.Add(15 * time.Minute) {
				var list []store.GapSearch
				for _, v := range known {
					list = append(list, v)
				}
				for _, turn := range planGaps(gaps, list, nil, c.perDay, at).next {
					id := turn.gap.TMDBID
					known[id] = store.GapSearch{Kind: media.MediaMovie, TMDBID: id, AskedAt: at, DoneAt: at, Tries: 1, Ahead: turn.ahead}
					if id > 5000 {
						fresh++
					} else {
						older++
					}
				}
			}
			all := fresh + older
			if all < 7*c.perDay || older < all/gapOlder-1 || fresh < min(6*c.fresh, all*3/4-8) {
				t.Errorf("%+v: %d new, %d older", c, fresh, older)
			}
		})
	}
}

// The search for a wish ends once something of it was loaded. What comes later is looked for
// here then.
func TestGapsOfAWishAreNotForgotten(t *testing.T) {
	t.Parallel()
	f := newFixture(t, surveyIndexer())
	f.prow.Answer = offers
	ctx := t.Context()
	f.publish(wholeOne, gap{kind: media.MediaSeries, id: 1, season: 2, episodes: []int{1, 2}, total: 2, date: "2016-04-01"})
	if err := f.st.AddWish(ctx, f.wisher.UserID, media.Title{Kind: media.MediaSeries, TMDBID: 1, Name: "Neonhafen"}, 0, ""); err != nil {
		t.Fatal(err)
	}
	own, err := f.st.WishesOf(ctx, f.wisher.UserID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.DecideWish(ctx, own[0].ID, f.loader.UserID, domain.WishApproved, ""); err != nil {
		t.Fatal(err)
	}
	if f.gapState(f.loader).Total != 2 {
		t.Fatal("no search for the wish has begun, so somebody has to")
	}
	r := f.search(f.loader, SearchRequest{Kind: media.MediaSeries, TMDBID: 1, Scope: domain.Scope{Season: 1}})
	n := len(f.prow.Asked())
	f.gapsDaily(20)
	f.pass(time.Hour)
	if q := f.prow.Asked(); len(q) != n+1 || f.gapState(f.loader).Total != 1 {
		t.Fatalf("nobody looks for the second season: %v", q[n:])
	}
	receipt, err := f.Confirm(ctx, f.loader, r.Offers[0].ID, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if f.pass(3 * surveyDay); f.gapState(f.loader).Total != 1 {
		t.Fatalf("it is on its way: %+v", f.gapState(f.loader))
	}
	if _, err := f.st.MoveDownload(ctx, receipt.Download, []domain.DownloadState{f.download(receipt.Download).State}, store.DownloadChange{State: domain.DownloadFailed}); err != nil {
		t.Fatal(err)
	}
	if f.gapState(f.loader).Total != 2 {
		t.Fatalf("nobody looks for what failed: %+v", f.gapState(f.loader))
	}
}

// A question from before a restart may not show in the numbers yet, whoever has asked it.
func TestARestartWaitsForQuestionsOfBothSearches(t *testing.T) {
	t.Parallel()
	ix := surveyIndexer()
	f := newFixture(t, ix)
	f.file("movies", domain.RoleMovies, false, "Glasshouse (2015).mkv", media.MediaMovie, 1, 12, 1080, "de")
	f.publish(wholeOne)
	f.surveyDaily(5)
	f.prow.Set(func() { ix.Queries, f.prow.Lost = 88, true })
	f.tick(time.Hour)
	f.prow.Set(func() { ix.Late, f.prow.Lost = 1, false })
	f.start()
	f.gapsDaily(5)
	f.pass(time.Minute)
	if f.queries(ix) != 89 {
		t.Fatalf("%d", f.queries(ix))
	}
	f.prow.Set(func() { ix.Late = 0 })
	f.pass(10 * time.Minute)
	if f.queries(ix) != 90 {
		t.Fatalf("%d", f.queries(ix))
	}
}

func TestResultsSurviveAMissingComparison(t *testing.T) {
	t.Parallel()
	f := newFixture(t, surveyIndexer())
	f.prow.Answer = offers
	f.publish(gap{kind: media.MediaMovie, id: 1, date: "2015-03-01"})
	f.gapsDaily(5)
	f.pass(time.Hour)
	db, err := sql.Open("sqlite", "file:"+filepath.Join(f.dir, "mediamanager.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM scan_runs`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if f.pass(time.Hour); len(f.results()) != 1 {
		t.Fatal("results are gone")
	}
}

func TestARestartWaitsForInterruptedSearchesOfPeople(t *testing.T) {
	t.Parallel()
	ix := surveyIndexer()
	f := newFixture(t, ix)
	f.publish(oldMovie)
	f.gapsDaily(5)
	id, err := f.StartSearch(t.Context(), f.loader, SearchRequest{Kind: media.MediaSeries, TMDBID: 1})
	if err != nil {
		t.Fatal(err)
	}
	f.start() // the search had asked, and does it again
	f.clock = time.Now().Add(time.Second)
	f.runSearch(id)
	n := f.queries(ix)
	if f.pass(2 * time.Minute); f.queries(ix) != n {
		t.Fatal("the first question may not be counted yet")
	}
	if f.pass(10 * time.Minute); f.queries(ix) != n+1 {
		t.Fatalf("it does not go on: %d", f.queries(ix)-n)
	}
}
