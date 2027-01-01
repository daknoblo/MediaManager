package acquisition

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/acquisition/fakes"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/quality"
	"github.com/daknoblo/MediaManager/internal/store"
)

func (f *fixture) surveyDaily(n int) {
	f.t.Helper()
	settings := f.cfg.Get()
	settings.Downloads.Survey = config.SurveySettings{Enabled: true, PerDay: n}
	if err := f.cfg.Save(settings); err != nil {
		f.t.Fatal(err)
	}
}

// tick lets some time pass and runs the survey as its timetable does.
func (f *fixture) tick(after time.Duration) {
	f.t.Helper()
	f.clock = f.clock.Add(after)
	if err := f.survey(f.t.Context()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) found() Improvements {
	f.t.Helper()
	out, err := f.Improvements(f.t.Context(), f.loader)
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

// queries is how often an indexer was asked, whoever still waits for an answer.
func (f *fixture) queries(ix *fakes.Indexer) (n int) {
	f.prow.Set(func() { n = ix.Queries })
	return n
}

func surveyIndexer() *fakes.Indexer {
	return &fakes.Indexer{ID: 1, Name: "One", Movie: []string{"imdbId", "tmdbId"}, TV: []string{"tvdbId", "season"}, QueryLimit: 100}
}

func TestTheSurveyFindsSmallerAndBetterAndLoadsNothing(t *testing.T) {
	t.Parallel()
	ix := surveyIndexer()
	f := newFixture(t, ix)
	f.prow.Answer = func(q url.Values) []fakes.Offer {
		if strings.Contains(q["query"][0], "tvdbid") {
			return []fakes.Offer{{Name: "Neon.Harbour.S01.1080p.WEB.x265-GRP", Size: 3e9}}
		}
		return []fakes.Offer{{Name: "Glasshouse.2015.German.DL.1080p.WEB.x265-GRP", Size: 5e9}, {Name: "Glasshouse.2015.German.DL.2160p.WEB.x265-GRP", Size: 20e9}, {Name: "Glasshouse.2015.German.DL.720p.WEB.x265-GRP", Size: 2e9}}
	}
	id := f.file("movies", domain.RoleMovies, false, "Glasshouse (2015).mkv", media.MediaMovie, 1, 12, 1080, "de", "en")
	f.file("shows", domain.RoleSeries, false, "Neon Harbour/Season 1/Neon Harbour S01E01.mkv", media.MediaSeries, 1, 4, 1080, "en")
	f.file("shows", domain.RoleSeries, false, "Neon Harbour/Season 1/Neon Harbour S01E02.mkv", media.MediaSeries, 1, 4, 1080, "en")
	f.file("private", domain.RoleMovies, true, "Concealed (2015).mkv", media.MediaMovie, 2, 30, 1080, "de")

	f.tick(0)
	if len(f.prow.Asked()) != 0 || f.cfg.Get().Downloads.Survey.Enabled {
		t.Fatal("it asks without being switched on")
	}
	f.surveyDaily(10)
	for range 12 {
		f.tick(3 * time.Hour)
	}
	if n := len(f.prow.Asked()); n != 2 {
		t.Fatalf("asked %d times for two titles everybody may see: %v", n, f.prow.Asked())
	}
	got := f.found()
	if got.Units != 2 || got.Asked != 2 || got.Smaller != 2 || got.Better != 1 || got.Saving != 7e9+5e9 {
		t.Fatalf("%+v", got)
	}
	for _, v := range got.List {
		switch {
		case v.Purpose == domain.PurposeSmaller && v.Title.Kind == media.MediaMovie:
			if v.Saved != 7e9 || !strings.Contains(v.Release, "1080p") || v.Indexer != "One" || len(v.Reasons) == 0 {
				t.Errorf("%+v", v)
			}
		case v.Purpose == domain.PurposeBetter:
			if !strings.Contains(v.Release, "2160p") || !slices.ContainsFunc(v.Reasons, func(n quality.Note) bool { return n.Code == quality.MoreHeight }) {
				t.Errorf("%+v", v)
			}
		}
	}
	downloads, err := f.st.Downloads(t.Context(), 10)
	searches, searchErr := f.st.Searches(t.Context(), 10)
	if err != nil || searchErr != nil || len(downloads)+len(searches) != 0 || f.sab.Adds != 0 || f.prow.Loads != 0 {
		t.Fatalf("something else happened: %v %v", downloads, searches)
	}
	known, err := f.st.Surveys(t.Context())
	if err != nil || strings.Contains(fmt.Sprint(known), "protected-") || strings.Contains(f.logs.String(), "Glass") {
		t.Fatalf("links or titles are kept: %v %v", known, err)
	}
	// Whoever wants one of them searches as always.
	if r := f.search(f.loader, SearchRequest{Kind: media.MediaMovie, TMDBID: 1, Purpose: domain.PurposeSmaller}); r.Fitting != 1 {
		t.Fatalf("%+v", r)
	}

	// What does not hold any more disappears without asking again.
	if err := f.Dismiss(t.Context(), f.loader, media.MediaSeries, 1, 1); err != nil {
		t.Fatal(err)
	}
	profile := quality.Defaults()
	profile.Height = 1080
	if err := f.files.SetProfile(t.Context(), f.admin, profile); err != nil {
		t.Fatal(err)
	}
	if got := f.found(); got.Smaller != 1 || got.Better != 0 {
		t.Fatalf("%+v", got)
	}
	file, err := f.files.File(t.Context(), f.admin, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.FileGone(t.Context(), file.FolderID, file.Path); err != nil {
		t.Fatal(err)
	}
	if got := f.found(); len(got.List) != 0 {
		t.Fatalf("%+v", got.List)
	}

	for name, who := range map[string]domain.Actor{"viewer": f.viewer, "wisher": f.wisher} {
		if _, err := f.Improvements(t.Context(), who); !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("%s: %v", name, err)
		}
		if err := f.Dismiss(t.Context(), who, media.MediaMovie, 1, 0); !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := f.SetSurvey(t.Context(), f.loader, config.SurveySettings{Enabled: true, PerDay: 5}); !errors.Is(err, domain.ErrForbidden) {
		t.Error(err)
	}
}

// What is found for a title disappears for everybody once its folder is hidden.
func TestTheSurveyForgetsWhatGetsHidden(t *testing.T) {
	t.Parallel()
	f := newFixture(t, surveyIndexer())
	f.prow.Answer = func(url.Values) []fakes.Offer {
		return []fakes.Offer{{Name: "Glasshouse.2015.German.1080p.WEB.x265-GRP", Size: 5e9}}
	}
	f.file("movies", domain.RoleMovies, false, "Glasshouse (2015).mkv", media.MediaMovie, 1, 12, 1080, "de")
	f.surveyDaily(10)
	f.tick(time.Hour)
	if f.found().Smaller != 1 {
		t.Fatalf("%+v", f.found())
	}
	folders, err := f.st.Folders(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.files.UpdateFolder(t.Context(), f.admin, folders[0].ID, folders[0].Role, true); err != nil {
		t.Fatal(err)
	}
	for _, who := range []domain.Actor{f.loader, f.admin} {
		if got, err := f.Improvements(t.Context(), who); err != nil || len(got.List) != 0 || got.Units != 0 {
			t.Errorf("%s: %+v %v", who.Label, got, err)
		}
	}
	if err := f.Dismiss(t.Context(), f.loader, media.MediaMovie, 1, 0); !errors.Is(err, domain.ErrNotFound) {
		t.Error(err)
	}
}

func TestSearchesOfPeopleComeFirst(t *testing.T) {
	t.Parallel()
	ix := surveyIndexer()
	f := newFixture(t, ix)
	f.file("movies", domain.RoleMovies, false, "Glasshouse (2015).mkv", media.MediaMovie, 1, 12, 1080, "de")
	f.surveyDaily(10)
	id, err := f.StartSearch(t.Context(), f.loader, SearchRequest{Kind: media.MediaSeries, TMDBID: 1})
	if err != nil {
		t.Fatal(err)
	}
	f.tick(time.Hour)
	if len(f.prow.Asked()) != 0 || f.found().Pause != PauseSearches {
		t.Fatalf("%v %+v", f.prow.Asked(), f.found())
	}
	f.runSearch(id)
	n := len(f.prow.Asked())
	f.tick(time.Hour)
	if len(f.prow.Asked()) != n+1 {
		t.Fatal("it does not go on")
	}
	// The last tenth is for people, whatever is set as reserve.
	settings := f.cfg.Get()
	settings.Downloads.ReservePercent = 0
	if err := f.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	f.file("movies", domain.RoleMovies, false, "Future (2999).mkv", media.MediaMovie, 3, 12, 1080, "de")
	f.prow.Set(func() { ix.Queries = 90 })
	f.tick(3 * time.Hour)
	if f.queries(ix) != 90 || f.found().Pause != domain.ProblemReserve {
		t.Fatalf("%d %+v", f.queries(ix), f.found())
	}
	f.prow.Set(func() { ix.Queries = 89 })
	f.tick(3 * time.Hour)
	if f.queries(ix) != 90 {
		t.Fatalf("%d", f.queries(ix))
	}
}

// Neither a restart nor a lost answer nor numbers that come late lead to more than allowed.
func TestTheSurveyCountsWhatNobodyToldIt(t *testing.T) {
	t.Parallel()
	ix := surveyIndexer()
	f := newFixture(t, ix)
	f.file("movies", domain.RoleMovies, false, "Glasshouse (2015).mkv", media.MediaMovie, 1, 12, 1080, "de")
	f.file("movies", domain.RoleMovies, false, "Future (2999).mkv", media.MediaMovie, 3, 10, 1080, "de")
	f.surveyDaily(1)
	f.prow.Set(func() { ix.Queries, f.prow.Lost = 88, true })
	f.tick(time.Hour)
	if f.queries(ix) != 89 || f.found().Pause != domain.ProblemOffline {
		t.Fatalf("%d %+v", f.queries(ix), f.found())
	}
	// The question was sent. A new process knows that, though Prowlarr does not show it yet.
	f.prow.Set(func() { ix.Late, f.prow.Lost = 1, false })
	f.start()
	f.tick(time.Minute)
	if f.queries(ix) != 89 || f.found().Pause != PauseLost {
		t.Fatalf("%d %+v", f.queries(ix), f.found())
	}
	f.tick(10 * time.Minute)
	if f.queries(ix) != 89 || f.found().Pause != PauseDone || f.found().Today != 1 {
		t.Fatalf("a restart gives a new day: %d %+v", f.queries(ix), f.found())
	}
	// An outage is waited for, and does not count as asked.
	f.prow.Set(func() { ix.Late, f.prow.Down = 0, true })
	f.tick(24 * time.Hour)
	if f.found().Pause != domain.ProblemOffline || f.found().Today != 0 {
		t.Fatalf("%+v", f.found())
	}
	f.prow.Set(func() { f.prow.Down = false })
	f.tick(time.Hour)
	if f.queries(ix) != 90 || f.found().Today != 1 {
		t.Fatalf("%d %+v", f.queries(ix), f.found())
	}
}

// Two searches at the same moment cannot both take the last one.
func TestTheLastSearchIsTakenOnce(t *testing.T) {
	t.Parallel()
	ix := surveyIndexer()
	ix.QueryLimit, ix.Queries = 10, 9
	f := newFixture(t, ix)
	list, err := f.budgets(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	n := 0
	for range 20 {
		wg.Go(func() {
			mine := slices.Clone(list)
			allowed, settle := f.budget.claim([]*IndexerState{&mine[0]}, false, 10, f.now)
			settle(true)
			mu.Lock()
			n += len(allowed)
			mu.Unlock()
		})
	}
	wg.Wait()
	if n != 1 {
		t.Fatalf("%d", n)
	}
}

// Weeks with another program at the same indexers, people who search, outages, lost answers,
// numbers that come late and restarts. Whenever the survey asks, the reserve is untouched.
func TestTheSurveyNeverTouchesTheReserve(t *testing.T) {
	t.Parallel()
	for seed := range uint64(3) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			r := rand.New(rand.NewPCG(seed, 8))
			one, two := surveyIndexer(), &fakes.Indexer{ID: 2, Name: "Two", QueryLimit: 7}
			f := newFixture(t, one, two)
			f.file("movies", domain.RoleMovies, false, "Glasshouse (2015).mkv", media.MediaMovie, 1, 12, 1080, "de")
			f.file("shows", domain.RoleSeries, false, "Neon Harbour/Season 1/Neon Harbour S01E01.mkv", media.MediaSeries, 1, 4, 1080, "en")
			for id := range int64(60) {
				f.file("movies", domain.RoleMovies, false, fmt.Sprintf("Reihe %d (2015).mkv", 100+id), media.MediaMovie, 100+id, 10, 1080, "de")
			}
			const perDay = 3
			f.surveyDaily(perDay)
			surveying, asked := false, 0
			var days []time.Time
			f.prow.Before = func(ix *fakes.Indexer) {
				if !surveying {
					return // Prowlarr stops people itself
				}
				if asked++; ix.Queries+1 > ix.QueryLimit*90/100 {
					t.Errorf("%s was asked after %d of %d", ix.Name, ix.Queries, ix.QueryLimit)
				}
			}
			var late time.Time
			for range 300 {
				step := time.Duration(r.IntN(300)) * time.Minute
				f.prow.Set(func() {
					for _, ix := range f.prow.Indexers {
						// Old searches leave the window, another program adds some.
						ix.Queries = min(max(0, ix.Queries-r.IntN(ix.QueryLimit/4+1))+r.IntN(ix.QueryLimit/3+1), ix.QueryLimit)
						if ix.Late = 0; f.clock.Sub(late) < countedLate && ix.Queries > 0 {
							ix.Late = 1
						}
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
						late = f.clock
					}
				}
				before := 0
				f.prow.Set(func() { before, surveying = asked, true })
				f.tick(step)
				f.prow.Set(func() {
					if surveying = false; asked > before {
						days = append(days, f.clock)
					}
				})
			}
			known, err := f.st.Surveys(t.Context())
			if err != nil || len(known) == 0 || asked < 10 {
				t.Fatalf("it hardly ever asks: %d, %v", asked, err)
			}
			for i, at := range days {
				if i >= perDay && at.Sub(days[i-perDay]) < surveyDay {
					t.Fatalf("more than %d within a day: %v", perDay, days[i-perDay:i+1])
				}
			}
		})
	}
}

func TestPlanSurvey(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	var units []inventory.Unit
	for i := range int64(300) {
		units = append(units, inventory.Unit{Kind: media.MediaMovie, TMDBID: i + 1, Size: i, Files: 1, Ready: true})
	}
	ago := func(id int64, asked, done time.Duration) store.Surveyed {
		return store.Surveyed{Kind: media.MediaMovie, TMDBID: id, AskedAt: now.Add(-asked), DoneAt: now.Add(-done)}
	}
	if p := planSurvey(units, nil, 20, now); len(p.next) != 1 || p.next[0].TMDBID != 300 {
		t.Errorf("the largest one comes first: %+v", p.next)
	}
	if p := planSurvey(units, nil, 480, now); len(p.next) != 6 {
		t.Errorf("many a day come in small groups: %d", len(p.next))
	}
	if p := planSurvey(units, []store.Surveyed{ago(300, time.Hour, time.Hour)}, 20, now); len(p.next) != 0 || p.today != 1 {
		t.Errorf("they are spread over the day: %+v", p)
	}
	if p := planSurvey(units[:2], []store.Surveyed{ago(1, 40*surveyDay, 40*surveyDay), ago(2, 50*surveyDay, 50*surveyDay)}, 20, now); len(p.next) != 1 || p.next[0].TMDBID != 2 {
		t.Errorf("the oldest answer comes first: %+v", p.next)
	}
	if p := planSurvey(units[:2], []store.Surveyed{ago(1, 20*surveyDay, 20*surveyDay), ago(2, 2*surveyDay, 50*surveyDay)}, 20, now); len(p.next) != 1 || p.next[0].TMDBID != 2 {
		t.Errorf("only what had no answer lately is repeated: %+v", p.next)
	}
	away := []inventory.Unit{{Kind: media.MediaMovie, TMDBID: 1, Files: 1}}
	if p := planSurvey(away, []store.Surveyed{ago(1, 40*surveyDay, 40*surveyDay)}, 20, now); len(p.next)+len(p.gone) != 0 {
		t.Errorf("a drive that is away is neither asked about nor forgotten: %+v", p)
	}
	if p := planSurvey(nil, []store.Surveyed{ago(1, time.Hour, time.Hour), ago(2, 3*surveyDay, 3*surveyDay)}, 1, now); len(p.gone) != 1 || p.pause != PauseDone {
		t.Errorf("what is gone still counts for its day: %+v", p)
	}
}

func TestThePauseDoesNotTellAboutConcealedSearches(t *testing.T) {
	t.Parallel()
	f := newFixture(t, surveyIndexer())
	f.file("movies", domain.RoleMovies, false, "Glasshouse (2015).mkv", media.MediaMovie, 1, 12, 1080, "de")
	f.file("private", domain.RoleMovies, true, "Concealed (2015).mkv", media.MediaMovie, 2, 30, 1080, "de")
	f.surveyDaily(10)
	id, err := f.StartSearch(t.Context(), f.admin, SearchRequest{Kind: media.MediaMovie, TMDBID: 2, Purpose: domain.PurposeSmaller})
	if err != nil {
		t.Fatal(err)
	}
	q, _ := f.st.Search(t.Context(), id)
	f.tick(time.Hour)
	mine, err := f.Improvements(t.Context(), f.loader)
	if err != nil || !q.Concealed || mine.Pause != "" {
		t.Errorf("somebody else reads %q, %v", mine.Pause, err)
	}
	if all, err := f.Improvements(t.Context(), f.admin); err != nil || all.Pause != PauseSearches {
		t.Errorf("administrators read %q, %v", all.Pause, err)
	}
}
