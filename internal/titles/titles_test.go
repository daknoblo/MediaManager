package titles

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/connectors/tmdb"
	"github.com/daknoblo/MediaManager/internal/gaps"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/store/storetest"
)

// fakeAPI answers like TMDB and counts requests.
type fakeAPI struct {
	movies      map[int64]tmdb.Movie
	series      map[int64]tmdb.TVShow
	seasons     map[[2]int64]tmdb.Season
	collections map[int64]tmdb.Collection
	calls       map[string]int
	fail        error
}

func (f *fakeAPI) count(what string) error {
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[what]++
	return f.fail
}

func find[K comparable, V any](m map[K]V, key K, err error) (V, error) {
	v, ok := m[key]
	if err == nil && !ok {
		err = tmdb.ErrNotFound
	}
	if err != nil {
		var zero V
		return zero, err
	}
	return v, nil
}

func (f *fakeAPI) Movie(_ context.Context, id int64) (tmdb.Movie, error) {
	return find(f.movies, id, f.count("movie"))
}
func (f *fakeAPI) TV(_ context.Context, id int64) (tmdb.TVShow, error) {
	return find(f.series, id, f.count("tv"))
}
func (f *fakeAPI) Season(_ context.Context, id int64, number int) (tmdb.Season, error) {
	return find(f.seasons, [2]int64{id, int64(number)}, f.count("season"))
}
func (f *fakeAPI) Collection(_ context.Context, id int64) (tmdb.Collection, error) {
	return find(f.collections, id, f.count("collection"))
}
func (f *fakeAPI) SearchMovie(context.Context, string, int) ([]tmdb.MovieSearchResult, error) {
	return nil, f.count("search")
}
func (f *fakeAPI) SearchTV(context.Context, string, int) ([]tmdb.TVSearchResult, error) {
	return nil, f.count("search")
}

func day(offset int) string { return time.Now().AddDate(0, 0, offset).Format(time.DateOnly) }

// library is a small world with every case the gap search distinguishes.
func library() *fakeAPI {
	eps := func(season, n int, first, step int) tmdb.Season {
		s := tmdb.Season{SeasonNumber: season}
		for i := 1; i <= n; i++ {
			s.Episodes = append(s.Episodes, tmdb.Episode{ID: int64(season*100 + i), SeasonNumber: season, EpisodeNumber: i,
				Name: "Episode " + strconv.Itoa(i), AirDate: day(first + i*step), Runtime: 40 + i, VoteAverage: 7.1 + float64(i)/10})
		}
		return s
	}
	unordered := eps(3, 3, -30, 1)
	slices.Reverse(unordered.Episodes)
	unordered.Episodes = append(unordered.Episodes, tmdb.Episode{SeasonNumber: 3, EpisodeNumber: 9, Name: "Undated"})
	return &fakeAPI{
		movies: map[int64]tmdb.Movie{
			1: {ID: 1, Title: "First", IMDbID: "tt1", ReleaseDate: "2001-02-03", VoteAverage: 7.25, Runtime: 101, PosterPath: "/1.jpg", OriginalLanguage: "en",
				ProductionCountries: []tmdb.Country{{Code: "US"}, {Code: "DE"}}, Genres: []tmdb.Genre{{ID: 18, Name: "Drama"}, {ID: 35, Name: "Comedy"}},
				BelongsToCollection: &tmdb.CollectionRef{ID: 90, Name: "First Collection"}},
			2: {ID: 2, Title: "Second", IMDbID: "tt2", ReleaseDate: "2004-01-01", VoteAverage: 6.5, BelongsToCollection: &tmdb.CollectionRef{ID: 90, Name: "First Collection"}},
			4: {ID: 4, Title: "Alone", ReleaseDate: ""},
			5: {ID: 5, Title: "Tracked", ReleaseDate: "2010-05-05", VoteAverage: 8},
			6: {ID: 6, Title: "Tracked later", ReleaseDate: day(40)},
		},
		collections: map[int64]tmdb.Collection{90: {ID: 90, Name: "First Collection", PosterPath: "/c.jpg", Parts: []tmdb.CollectionPart{
			{ID: 3, Title: "Third", ReleaseDate: day(200), VoteAverage: 0, Overview: "Soon", PosterPath: "/3.jpg"},
			{ID: 2, Title: "Second", ReleaseDate: "2004-01-01", VoteAverage: 6.5, PosterPath: "/2.jpg"},
			{ID: 1, Title: "First", ReleaseDate: "2001-02-03", VoteAverage: 7.25, PosterPath: "/1.jpg"},
		}}},
		series: map[int64]tmdb.TVShow{
			10: {ID: 10, Name: "Running", PosterPath: "/10.jpg", FirstAirDate: "2020-03-04", LastAirDate: day(-3), Status: "Returning Series", VoteAverage: 8.125,
				EpisodeRunTime: []int{50, 40}, OriginalLanguage: "de", OriginCountry: []string{"DE", "AT"}, Genres: []tmdb.Genre{{ID: 80, Name: "Crime"}},
				NextEpisodeToAir: &tmdb.Episode{SeasonNumber: 5, EpisodeNumber: 1, Name: "Announced", AirDate: day(90)},
				Seasons: []tmdb.SeasonSummary{{SeasonNumber: 0, EpisodeCount: 2, Name: "Specials"}, {SeasonNumber: 1, EpisodeCount: 4}, {SeasonNumber: 2, EpisodeCount: 6},
					{SeasonNumber: 3, EpisodeCount: 4}, {SeasonNumber: 4, EpisodeCount: 0}}},
			11: {ID: 11, Name: "No runtime", FirstAirDate: "1999-01-01", Status: "Ended", Seasons: []tmdb.SeasonSummary{{SeasonNumber: 1, EpisodeCount: 2}, {SeasonNumber: 2, EpisodeCount: 3}}},
		},
		seasons: map[[2]int64]tmdb.Season{
			{10, 0}: eps(0, 2, -500, 1), {10, 1}: eps(1, 4, -900, 7), {10, 2}: eps(2, 6, -21, 7), {10, 3}: unordered,
			{11, 1}: eps(1, 2, -8000, 7), // season 2 cannot be loaded
		},
	}
}

func owned() media.Catalog {
	n := func(i int) *int { return &i }
	ref := func(id, lib string) []media.Reference {
		return []media.Reference{{ID: "home", Type: media.Jellyfin, Name: "Home", LibraryID: lib, LibraryName: lib, ItemID: id}}
	}
	item := func(id, kind, name, tmdbID, lib string) media.Item {
		return media.Item{ID: "home/" + id, Type: kind, Name: name, ProviderIDs: map[string]string{"Tmdb": tmdbID}, References: ref(id, lib)}
	}
	running := item("s10", media.Series, "Running", "10", "tv")
	for _, ep := range [][2]int{{0, 1}, {1, 1}, {1, 2}, {1, 4}, {2, 1}, {7, 1}} {
		running.Episodes = append(running.Episodes, media.Item{ParentIndexNumber: n(ep[0]), IndexNumber: n(ep[1])})
	}
	ended := item("s11", media.Series, "No runtime", "11", "tv")
	ended.Episodes = []media.Item{{ParentIndexNumber: n(1), IndexNumber: n(1)}, {ParentIndexNumber: n(1), IndexNumber: n(2)}}
	tracked := media.VirtualEntry{Type: media.Movie, TMDBID: 5, Title: "Tracked"}.Item()
	later := media.VirtualEntry{Type: media.Movie, TMDBID: 6, Title: "Tracked later"}.Item()
	trackedSeries := media.VirtualEntry{Type: media.Series, TMDBID: 11, Title: "No runtime"}.Item()
	return media.Catalog{
		Libraries: []media.Library{{ID: "movies", Name: "Movies"}, {ID: "tv", Name: "Series"}, {ID: media.VirtualID, Name: media.VirtualName}},
		Items: []media.Item{item("m1", media.Movie, "First", "1", "movies"), item("m4", media.Movie, "Alone", "4", "movies"),
			item("m9", media.Movie, "Unknown to TMDB", "999", "movies"), {ID: "home/x", Type: media.Movie, Name: "Unresolved", References: ref("x", "movies")},
			running, ended, tracked, later, trackedSeries},
	}
}

func service(t *testing.T, api *fakeAPI) (*Service, *config.Manager, *store.Store) {
	t.Helper()
	cfg, err := config.Load(storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	settings := cfg.Get()
	settings.TMDB = config.TMDBSettings{APIKey: "fixture", Language: "de-DE", Region: "DE"}
	if err := cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storetest.At(t, t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return New(cfg, st, nil).WithAPI(func(config.Settings) API { return api }), cfg, st
}

// The gap search must not notice whether metadata comes straight from TMDB or
// from the title model.
func TestGapSearchFindsTheSameOnTheTitleModel(t *testing.T) {
	for _, tc := range []struct{ specials, ratings bool }{{}, {specials: true}, {ratings: true}, {true, true}} {
		api := library()
		s, cfg, _ := service(t, api)
		settings := cfg.Get()
		settings.Scan.IncludeSpecials, settings.Scan.EpisodeRatings = tc.specials, tc.ratings
		direct, err := gaps.New(owned(), library(), settings, nil).Run(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if len(direct.Findings) < 4 || len(direct.Upcoming) < 5 || len(direct.Warnings) < 2 {
			t.Fatalf("the fixture covers too little: %d findings, %d upcoming, %v", len(direct.Findings), len(direct.Upcoming), direct.Warnings)
		}
		var requests int
		for pass := range 3 {
			got, err := gaps.New(owned(), s.Inventory(settings), settings, nil).Run(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, direct) {
				t.Fatalf("%+v pass %d differs\n got %+v\nwant %+v", tc, pass, got, direct)
			}
			total := 0
			for _, n := range maps.All(api.calls) {
				total += n
			}
			if pass == 1 {
				requests = total
			}
			// Only what TMDB does not have is asked for again.
			if pass == 2 && total-requests != 2 {
				t.Fatalf("a repeated search caused %d requests", total-requests)
			}
		}
	}
}

func TestUpdateReusesResponsesCachedByTheLastVersion(t *testing.T) {
	api := library()
	s, cfg, st := service(t, api)
	for path, body := range map[string]string{
		"/movie/1":        `{"id":1,"title":"First","release_date":"2001-02-03","belongs_to_collection":{"id":90,"name":"First Collection"}}`,
		"/collection/90":  `{"id":90,"name":"First Collection","parts":[{"id":1,"title":"First","release_date":"2001-02-03"}]}`,
		"/tv/11":          `{"id":11,"name":"No runtime","first_air_date":"1999-01-01","status":"Ended","seasons":[{"season_number":1,"episode_count":1}]}`,
		"/tv/11/season/1": `{"season_number":1,"episodes":[{"season_number":1,"episode_number":1,"air_date":"1999-01-01"}]}`,
	} {
		if err := st.TMDBCachePut(t.Context(), path+"?language=de-DE", []byte(body), 0); err != nil {
			t.Fatal(err)
		}
	}
	v := s.Inventory(cfg.Get())
	if m, err := v.Movie(t.Context(), 1); err != nil || m.BelongsToCollection == nil {
		t.Fatalf("%+v, %v", m, err)
	}
	if c, err := v.Collection(t.Context(), 90); err != nil || len(c.Parts) != 1 {
		t.Fatalf("%+v, %v", c, err)
	}
	if tv, err := v.TV(t.Context(), 11); err != nil || len(tv.Seasons) != 1 {
		t.Fatalf("%+v, %v", tv, err)
	}
	if sn, err := v.Season(t.Context(), 11, 1); err != nil || len(sn.Episodes) != 1 {
		t.Fatalf("%+v, %v", sn, err)
	}
	if len(api.calls) != 0 {
		t.Fatalf("the update asked TMDB again: %v", api.calls)
	}
	// Offers were unknown then, so a person opening the title gets current data.
	api.movies[1] = tmdb.Movie{ID: 1, Title: "First", ReleaseDate: "2001-02-03", Providers: tmdb.Offers{Results: map[string]tmdb.RegionOffers{
		"DE": {Flatrate: []tmdb.Provider{{ID: 8}}, Rent: []tmdb.Provider{{ID: 2}}}, "US": {Flatrate: []tmdb.Provider{{ID: 15}}}}}}
	got, err := s.Details(t.Context(), media.MediaMovie, 1)
	want := []media.Offer{{ProviderID: 2, Kind: media.OfferRent}, {ProviderID: 8, Kind: media.OfferFlatrate}}
	if err != nil || !reflect.DeepEqual(got.Offers, want) {
		t.Fatalf("offers %+v, %v", got, err)
	}
}

func TestDetailsAreRenewedWhenOutdatedAndSurviveOutages(t *testing.T) {
	api := library()
	s, cfg, _ := service(t, api)
	now := time.Now()
	s.now = func() time.Time { return now }
	read := func(kind string, id int64) *media.Title {
		t.Helper()
		got, err := s.Details(t.Context(), kind, id)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	read(media.MediaSeries, 10)
	read(media.MediaSeries, 11)
	for _, step := range []struct {
		after time.Duration
		calls int
	}{{23 * time.Hour, 2}, {25 * time.Hour, 3}, {8 * 24 * time.Hour, 5}} { // running daily, ended weekly
		now = time.Now().Add(step.after)
		read(media.MediaSeries, 10)
		read(media.MediaSeries, 11)
		if api.calls["tv"] != step.calls {
			t.Fatalf("after %v: %d requests, want %d", step.after, api.calls["tv"], step.calls)
		}
	}
	now = now.Add(30 * 24 * time.Hour)
	api.fail = errors.New("outage")
	if got := read(media.MediaSeries, 10); got.Name != "Running" {
		t.Fatalf("outage replaced stored details: %+v", got)
	}
	if _, err := s.Details(t.Context(), media.MediaMovie, 1); err == nil {
		t.Fatal("an unknown title appeared out of nowhere")
	}
	api.fail = nil
	if _, err := s.Details(t.Context(), media.MediaMovie, 12345); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing title: %v", err)
	}

	// Another language makes stored texts unusable.
	settings := cfg.Get()
	settings.TMDB.Language = "en-US"
	if err := cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	before := api.calls["tv"]
	read(media.MediaSeries, 11)
	if api.calls["tv"] != before+1 {
		t.Fatal("details kept the old language")
	}
}

func TestMoreEpisodesMakeASeasonOutdated(t *testing.T) {
	api := library()
	s, _, _ := service(t, api)
	if _, err := s.Details(t.Context(), media.MediaSeries, 11); err != nil {
		t.Fatal(err)
	}
	if sn, err := s.Season(t.Context(), 11, 1); err != nil || len(sn.Episodes) != 2 {
		t.Fatalf("%+v, %v", sn, err)
	}
	tv := api.series[11]
	tv.Seasons = []tmdb.SeasonSummary{{SeasonNumber: 1, EpisodeCount: 3}}
	api.series[11] = tv
	season := api.seasons[[2]int64{11, 1}]
	season.Episodes = append(season.Episodes, tmdb.Episode{EpisodeNumber: 3, Name: "Bonus"})
	api.seasons[[2]int64{11, 1}] = season
	if err := s.Refresh(t.Context(), store.Due{Kind: store.DueTitle, Media: media.MediaSeries, TMDBID: 11}); err != nil {
		t.Fatal(err)
	}
	if sn, err := s.Season(t.Context(), 11, 1); err != nil || len(sn.Episodes) != 3 {
		t.Fatalf("season not renewed: %+v, %v", sn, err)
	}
	if _, err := s.Season(t.Context(), 11, 2); !errors.Is(err, ErrNotFound) {
		t.Fatalf("removed season: %v", err)
	}
}

// Titles TMDB does not know have negative numbers, which never leave MediaManager.
func TestTMDBIsNeverAskedForOwnTitles(t *testing.T) {
	api := library()
	s, _, _ := service(t, api)
	for _, kind := range []string{media.MediaMovie, media.MediaSeries} {
		_, _ = s.Details(t.Context(), kind, -11)
	}
	_, _ = s.Season(t.Context(), -11, 1)
	_ = s.fetchSeason(t.Context(), s.cfg.Get(), -11, 1)
	if len(api.calls) != 0 {
		t.Errorf("%v", api.calls)
	}
}

func (f *fakeAPI) OtherNames(context.Context, bool, int64) ([]tmdb.OtherName, error) {
	return nil, nil
}
