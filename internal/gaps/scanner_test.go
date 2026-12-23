package gaps

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/connectors/tmdb"
	jellyfin "github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
)

type fakeJF struct {
	items    map[string][]jellyfin.Item
	episodes map[string][]jellyfin.Item
}

func (f *fakeJF) catalog(settings config.Settings) jellyfin.Catalog {
	var c jellyfin.Catalog
	var libraries []config.Library
	for _, src := range settings.Sources {
		libraries = append(libraries, src.Libraries...)
	}
	for _, lib := range libraries {
		if !lib.Enabled {
			continue
		}
		c.Libraries = append(c.Libraries, jellyfin.Library{ID: lib.ID, Name: lib.Name})
		for _, item := range f.items[lib.ID] {
			item.Episodes = f.episodes[item.ID]
			item.References = []jellyfin.Reference{{ID: "test", Type: "jellyfin", LibraryID: lib.ID, LibraryName: lib.Name}}
			c.Items = append(c.Items, item)
		}
	}
	return c
}

type fakeTMDB struct {
	movies      map[int64]tmdb.Movie
	collections map[int64]tmdb.Collection
	tv          map[int64]tmdb.TVShow
	seasons     map[string]tmdb.Season
}

func (f *fakeTMDB) Movie(_ context.Context, id int64) (tmdb.Movie, error) {
	m, ok := f.movies[id]
	if !ok {
		return tmdb.Movie{}, tmdb.ErrNotFound
	}
	return m, nil
}
func (f *fakeTMDB) Collection(_ context.Context, id int64) (tmdb.Collection, error) {
	c, ok := f.collections[id]
	if !ok {
		return tmdb.Collection{}, tmdb.ErrNotFound
	}
	return c, nil
}
func (f *fakeTMDB) TV(_ context.Context, id int64) (tmdb.TVShow, error) {
	t, ok := f.tv[id]
	if !ok {
		return tmdb.TVShow{}, tmdb.ErrNotFound
	}
	return t, nil
}
func (f *fakeTMDB) Season(_ context.Context, tvID int64, n int) (tmdb.Season, error) {
	s, ok := f.seasons[fmt.Sprintf("%d-%d", tvID, n)]
	if !ok {
		return tmdb.Season{}, tmdb.ErrNotFound
	}
	return s, nil
}
func (f *fakeTMDB) SearchMovie(_ context.Context, _ string, _ int) ([]tmdb.MovieSearchResult, error) {
	return nil, nil
}
func (f *fakeTMDB) SearchTV(_ context.Context, _ string, _ int) ([]tmdb.TVSearchResult, error) {
	return nil, nil
}

func intptr(i int) *int { return &i }

func TestScanFindsGaps(t *testing.T) {
	jf := &fakeJF{
		items: map[string][]jellyfin.Item{
			"lib1": {
				{ID: "m1", Name: "Movie X", Type: "Movie", ProviderIDs: map[string]string{"Tmdb": "200"}},
				{ID: "s1", Name: "Show A", Type: "Series", ProviderIDs: map[string]string{"Tmdb": "100"}},
			},
		},
		episodes: map[string][]jellyfin.Item{
			"s1": {
				{Type: "Episode", ParentIndexNumber: intptr(1), IndexNumber: intptr(1)},
				{Type: "Episode", ParentIndexNumber: intptr(1), IndexNumber: intptr(2)},
				// season 1 episode 3 missing; entire season 2 missing
			},
		},
	}
	td := &fakeTMDB{
		movies: map[int64]tmdb.Movie{
			200: {ID: 200, Title: "Movie X", BelongsToCollection: &tmdb.CollectionRef{ID: 500, Name: "X Collection"}},
		},
		collections: map[int64]tmdb.Collection{
			500: {ID: 500, Name: "X Collection", Parts: []tmdb.CollectionPart{
				{ID: 200, Title: "Movie X", ReleaseDate: "2018-01-01"},
				{ID: 201, Title: "Movie X 2", ReleaseDate: "2020-01-01"}, // missing, released
				{ID: 202, Title: "Movie X 3", ReleaseDate: "2030-01-01"}, // future, ignored
			}},
		},
		tv: map[int64]tmdb.TVShow{
			100: {ID: 100, Name: "Show A", Seasons: []tmdb.SeasonSummary{
				{SeasonNumber: 0, EpisodeCount: 2}, // specials, excluded by default
				{SeasonNumber: 1, EpisodeCount: 3},
				{SeasonNumber: 2, EpisodeCount: 2},
			}},
		},
		seasons: map[string]tmdb.Season{
			"100-1": {SeasonNumber: 1, Episodes: []tmdb.Episode{
				{EpisodeNumber: 1, AirDate: "2020-01-01"},
				{EpisodeNumber: 2, AirDate: "2020-01-08"},
				{EpisodeNumber: 3, AirDate: "2020-01-15"},
			}},
			"100-2": {SeasonNumber: 2, Episodes: []tmdb.Episode{
				{EpisodeNumber: 1, AirDate: "2021-01-01"},
				{EpisodeNumber: 2, AirDate: "2021-01-08"},
			}},
		},
	}

	settings := config.Settings{
		Sources: []config.Source{{Libraries: []config.Library{{ID: "lib1", Name: "Mixed", Enabled: true}}}},
		Scan:    config.ScanSettings{IncludeSpecials: false},
	}

	s := New(jf.catalog(settings), td, settings, nil)
	s.now = func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }

	res, err := s.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.ItemsScanned != 2 {
		t.Errorf("ItemsScanned = %d, want 2", res.ItemsScanned)
	}

	var gotSeason, gotEpisodes, gotCollection int
	for _, f := range res.Findings {
		switch f.Kind {
		case store.KindMissingSeason:
			gotSeason++
			if f.SeasonNumber == nil || *f.SeasonNumber != 2 {
				t.Errorf("missing season: unexpected season %v", f.SeasonNumber)
			}
		case store.KindMissingEpisodes:
			gotEpisodes++
			if f.SeasonNumber == nil || *f.SeasonNumber != 1 {
				t.Errorf("missing episodes: unexpected season %v", f.SeasonNumber)
			}
		case store.KindMissingCollection:
			gotCollection++
			if f.TMDBID != 500 {
				t.Errorf("missing collection: tmdb id %d, want 500", f.TMDBID)
			}
		}
	}
	if gotSeason != 1 {
		t.Errorf("missing-season findings = %d, want 1", gotSeason)
	}
	if gotEpisodes != 1 {
		t.Errorf("missing-episodes findings = %d, want 1", gotEpisodes)
	}
	if gotCollection != 1 {
		t.Errorf("missing-collection findings = %d, want 1", gotCollection)
	}
}

func TestScanCollectsUpcoming(t *testing.T) {
	jf := &fakeJF{
		items: map[string][]jellyfin.Item{
			"lib1": {
				{ID: "m1", Name: "Movie X", Type: "Movie", ProviderIDs: map[string]string{"Tmdb": "200"}},
				{ID: "s1", Name: "Show A", Type: "Series", ProviderIDs: map[string]string{"Tmdb": "100"}},
			},
		},
		episodes: map[string][]jellyfin.Item{
			"s1": {{Type: "Episode", ParentIndexNumber: intptr(1), IndexNumber: intptr(1)}},
		},
	}
	td := &fakeTMDB{
		movies: map[int64]tmdb.Movie{
			200: {ID: 200, Title: "Movie X", BelongsToCollection: &tmdb.CollectionRef{ID: 500, Name: "X Collection"}},
		},
		collections: map[int64]tmdb.Collection{
			500: {ID: 500, Name: "X Collection", PosterPath: "/col.jpg", Parts: []tmdb.CollectionPart{
				{ID: 200, Title: "Movie X", ReleaseDate: "2018-01-01"},
				{ID: 202, Title: "Movie X 3", ReleaseDate: "2026-06-01", PosterPath: "/x3.jpg"},
				{ID: 203, Title: "Movie X 4"}, // announced without a date
			}},
		},
		tv: map[int64]tmdb.TVShow{
			100: {
				ID: 100, Name: "Show A", PosterPath: "/show.jpg",
				Seasons: []tmdb.SeasonSummary{
					{SeasonNumber: 1, EpisodeCount: 1},
					{SeasonNumber: 2, EpisodeCount: 2},
					{SeasonNumber: 3, EpisodeCount: 0}, // announced, no episodes listed yet
				},
				NextEpisodeToAir: &tmdb.Episode{SeasonNumber: 3, EpisodeNumber: 1, Name: "Return", AirDate: "2026-09-01"},
			},
		},
		seasons: map[string]tmdb.Season{
			"100-1": {SeasonNumber: 1, Episodes: []tmdb.Episode{
				{EpisodeNumber: 1, AirDate: "2020-01-01"},
			}},
			"100-2": {SeasonNumber: 2, Episodes: []tmdb.Episode{
				{EpisodeNumber: 1, Name: "Tide", AirDate: "2026-03-05"},
				{EpisodeNumber: 2, Name: "Undertow", AirDate: "2026-03-12"},
			}},
		},
	}

	settings := config.Settings{Sources: []config.Source{{Libraries: []config.Library{{ID: "lib1", Name: "Mixed", Enabled: true}}}}}
	s := New(jf.catalog(settings), td, settings, nil)
	s.now = func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }

	res, err := s.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Upcoming) != 5 {
		t.Fatalf("Upcoming = %d entries, want 5: %+v", len(res.Upcoming), res.Upcoming)
	}
	// Dated entries come first, in chronological order; undated ones last.
	wantDates := []string{"2026-03-05", "2026-03-12", "2026-06-01", "2026-09-01", ""}
	for i, want := range wantDates {
		if got := res.Upcoming[i].ReleaseDate; got != want {
			t.Errorf("Upcoming[%d].ReleaseDate = %q, want %q", i, got, want)
		}
	}
	if got := res.Upcoming[0]; got.Kind != store.UpcomingEpisode || got.SeasonNumber != 2 ||
		got.EpisodeNumber != 1 || got.SourceTitle != "Show A" || got.PosterPath != "/show.jpg" {
		t.Errorf("first upcoming episode = %+v", got)
	}
	if got := res.Upcoming[3]; got.SeasonNumber != 3 || got.Title != "Return" {
		t.Errorf("next_episode_to_air entry = %+v", got)
	}
	if got := res.Upcoming[2]; got.Kind != store.UpcomingCollectionPart ||
		got.MediaType != store.MediaMovie || got.SourceTitle != "X Collection" || got.PosterPath != "/x3.jpg" {
		t.Errorf("upcoming collection part = %+v", got)
	}
	if got := res.Upcoming[4].PosterPath; got != "/col.jpg" {
		t.Errorf("undated part poster = %q, want the collection poster", got)
	}
	// Unreleased parts must not show up as gaps.
	for _, f := range res.Findings {
		if f.Kind == store.KindMissingCollection {
			t.Errorf("unreleased parts produced a missing-collection finding: %+v", f)
		}
	}
}
