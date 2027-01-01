package store

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

// season stores what TMDB says about a season of series 7: names of episodes with their
// numbers there.
func (s *Store) season(t *testing.T, number int, id int64, episodes ...media.Episode) {
	t.Helper()
	known, err := s.Title(t.Context(), media.MediaSeries, 7, UseNone)
	if err != nil {
		t.Fatal(err)
	}
	title := media.Title{Kind: media.MediaSeries, TMDBID: 7, Name: "Harbour", FetchedAt: time.Now(), ExpiresAt: time.Now()}
	if known != nil {
		title.Seasons = slices.DeleteFunc(known.Seasons, func(sn media.Season) bool { return sn.Number == number || sn.TMDBID == id })
	}
	title.Seasons = append(title.Seasons, media.Season{Number: number, TMDBID: id, EpisodeCount: len(episodes)})
	if err := s.SaveTitle(t.Context(), title); err != nil {
		t.Fatal(err)
	}
	for i := range episodes {
		episodes[i].Season, episodes[i].Number = number, i+1
	}
	if err := s.SaveSeason(t.Context(), 7, media.Season{Number: number, Episodes: episodes, FetchedAt: time.Now(), ExpiresAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
}

func open(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "mediamanager.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func (s *Store) onlyHidden(t *testing.T) HiddenGap {
	t.Helper()
	list, err := s.HiddenGaps(t.Context())
	if err != nil || len(list) != 1 {
		t.Fatalf("%+v, %v", list, err)
	}
	return list[0]
}

func TestAHiddenEpisodeKeepsItsIdentity(t *testing.T) {
	a := media.Episode{TMDBID: 101, Name: "Arrival", AirDate: "2020-01-01"}
	b := media.Episode{TMDBID: 102, Name: "Storm", AirDate: "2020-01-08"}
	n := media.Episode{TMDBID: 103, Name: "Prologue", AirDate: "2019-12-24"}
	hide := func(t *testing.T, episode int) *Store {
		st := open(t)
		st.season(t, 1, 11, a, b)
		if err := st.HideGaps(t.Context(), []HiddenGap{{Kind: media.MediaSeries, TMDBID: 7, Season: 1, Episode: episode, Name: "Harbour"}}); err != nil {
			t.Fatal(err)
		}
		return st
	}
	for name, tc := range map[string]struct {
		change  func(*testing.T, *Store)
		season  int
		episode int
		gone    bool
	}{
		"nothing changes":            {func(*testing.T, *Store) {}, 1, 2, false},
		"another one comes before":   {func(t *testing.T, st *Store) { st.season(t, 1, 11, n, a, b) }, 1, 3, false},
		"it moves to another season": {func(t *testing.T, st *Store) { st.season(t, 1, 11, a); st.season(t, 2, 12, b) }, 2, 1, false},
		"it is entered anew": {func(t *testing.T, st *Store) {
			st.season(t, 1, 11, a, media.Episode{TMDBID: 999, Name: "Storm (1)", AirDate: b.AirDate})
		}, 1, 2, false},
		"the next one moves up, same day": {func(t *testing.T, st *Store) {
			st.season(t, 1, 11, a, media.Episode{TMDBID: 103, Name: "Harbour lights", AirDate: b.AirDate}, media.Episode{TMDBID: 104, Name: "Tide", AirDate: b.AirDate})
		}, 1, 2, true},
		"its name is only a number": {func(t *testing.T, st *Store) {
			if _, err := st.db.ExecContext(t.Context(), `UPDATE hidden_gaps SET part_name = 'Storm 2'`); err != nil {
				t.Fatal(err)
			}
			st.season(t, 1, 11, a, media.Episode{TMDBID: 103, Name: "Storm 2", AirDate: "2020-01-15"})
		}, 1, 2, true},
		"something else is there": {func(t *testing.T, st *Store) { st.season(t, 1, 11, a, n) }, 1, 2, true},
		"TMDB takes it away":      {func(t *testing.T, st *Store) { st.season(t, 1, 11, a) }, 1, 2, true},
		"nothing is stored any more": {func(t *testing.T, st *Store) {
			if _, err := st.db.ExecContext(t.Context(), `DELETE FROM titles`); err != nil {
				t.Fatal(err)
			}
		}, 1, 2, false},
	} {
		t.Run(name, func(t *testing.T) {
			st := hide(t, 2)
			tc.change(t, st)
			if v := st.onlyHidden(t); v.Season != tc.season || v.Episode != tc.episode || v.Gone != tc.gone || !strings.HasPrefix(v.PartName, "Storm") {
				t.Errorf("%+v", v)
			}
		})
	}
	st := hide(t, media.AllOf)
	st.season(t, 1, 12, a)
	st.season(t, 2, 11, a, b)
	if v := st.onlyHidden(t); v.Season != 2 || v.Episode != media.AllOf {
		t.Errorf("the season got another number: %+v", v)
	}
}

func hits(names ...string) (out []Hit) {
	for _, n := range names {
		out = append(out, Hit{Identity: n, Name: n, IndexerID: 1, Indexer: "One", Size: 1e9, Link: "http://prowlarr/" + n})
	}
	return out
}

func TestWhatIsFoundForGapsIsReplacedAndTurnedDown(t *testing.T) {
	st := open(t)
	ctx := t.Context()
	st.season(t, 1, 11, media.Episode{TMDBID: 1}, media.Episode{TMDBID: 2}, media.Episode{TMDBID: 3})
	title := media.Title{Kind: media.MediaSeries, TMDBID: 7, Name: "Harbour"}
	found := func(episode int, names ...string) FoundGap {
		return FoundGap{Search{Title: title, Scope: domain.Scope{Season: 1, Episode: episode}}, hits(names...)}
	}
	done := func(episodes []int, whole bool, list ...FoundGap) {
		t.Helper()
		if err := st.GapAsked(ctx, title.Kind, 7, 1, 0, time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := st.GapDone(ctx, GapSearch{Kind: title.Kind, TMDBID: 7, Season: 1, DoneAt: time.Now()}, episodes, whole, list); err != nil {
			t.Fatal(err)
		}
	}
	episodes := func() (out []int) {
		t.Helper()
		list, err := st.FoundForGaps(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range list {
			out = append(out, q.Scope.Episode)
		}
		slices.Sort(out)
		return out
	}
	done([]int{1, 2}, true, found(1, "a"), found(2, "b", "B "))
	done([]int{2}, false, found(2, "c"))
	if got := episodes(); !slices.Equal(got, []int{1, 2}) {
		t.Fatalf("%v", got)
	}
	done([]int{3}, false)
	done([]int{1, 2, 3}, true, found(0, "pack"))
	if got := episodes(); !slices.Equal(got, []int{0}) {
		t.Fatalf("%v", got)
	}
	done([]int{3}, false, found(3, "d"))
	if got := episodes(); !slices.Equal(got, []int{0, 3}) {
		t.Fatalf("one episode replaces the whole season: %v", got)
	}
	list, _ := st.FoundForGaps(ctx)
	for _, q := range list {
		if err := st.DismissGap(ctx, q.ID); err != nil {
			t.Fatal(err)
		}
	}
	known, err := st.GapSearches(ctx)
	if err != nil || len(known) != 1 || len(known[0].Dismissed) != 2 || !slices.Contains(known[0].Dismissed, "pack") || known[0].Tries != 1 || len(episodes()) != 0 {
		t.Fatalf("%+v, %v", known, err)
	}
	// Hiding drops what waits for a decision, but not what somebody has asked for.
	done([]int{1}, false, found(1, "e"))
	task := func(int64) (domain.Task, error) { return domain.Task{Type: "x", Key: "x"}, nil }
	if _, _, err := st.AddSearch(ctx, Search{Title: title, Scope: domain.Scope{Season: 1, Episode: 1}, Purpose: domain.PurposeMissing, Origin: domain.OriginPerson}, nil, task); err != nil {
		t.Fatal(err)
	}
	if err := st.HideGaps(ctx, []HiddenGap{{Kind: media.MediaSeries, TMDBID: 7, Season: 1, Episode: 2, Name: "Harbour"}}); err != nil {
		t.Fatal(err)
	}
	if got := episodes(); !slices.Equal(got, []int{1}) {
		t.Fatalf("another episode is gone: %v", got)
	}
	if err := st.HideGaps(ctx, []HiddenGap{{Kind: media.MediaSeries, TMDBID: 7, Season: 1, Episode: media.AllOf, Name: "Harbour"}}); err != nil {
		t.Fatal(err)
	}
	if rest, err := st.Searches(ctx, 10); err != nil || len(rest) != 1 || rest[0].Origin != domain.OriginPerson {
		t.Fatalf("%+v, %v", rest, err)
	}
}

// All episodes of a season can come out on one day, so that says nothing about which one it is.
func TestEpisodesOfOneDayAreNotTheSame(t *testing.T) {
	st := open(t)
	day := func(id int64, name string) media.Episode {
		return media.Episode{TMDBID: id, Name: name, AirDate: "2020-01-01"}
	}
	st.season(t, 1, 11, day(1, "Arrival"), day(2, "Storm"), day(3, "Harbour lights"))
	if err := st.HideGaps(t.Context(), []HiddenGap{{Kind: media.MediaSeries, TMDBID: 7, Season: 1, Episode: 2, Name: "Harbour"}}); err != nil {
		t.Fatal(err)
	}
	st.season(t, 1, 11, media.Episode{TMDBID: 1, Name: "Arrival", AirDate: "2019-12-31"}, day(3, "Harbour lights"))
	if v := st.onlyHidden(t); !v.Gone {
		t.Errorf("another episode is hidden: %+v", v)
	}
}

func TestShownGapsAreSearchedForSoon(t *testing.T) {
	st := open(t)
	ctx, long := t.Context(), time.Now().AddDate(0, 0, -20)
	if err := st.HideGaps(ctx, []HiddenGap{{Kind: media.MediaSeries, TMDBID: 7, Season: 1, Episode: 2, Name: "Harbour"}}); err != nil {
		t.Fatal(err)
	}
	for season := range 3 {
		if err := st.GapAsked(ctx, media.MediaSeries, 7, season, 0, long); err != nil {
			t.Fatal(err)
		}
		if err := st.GapDone(ctx, GapSearch{Kind: media.MediaSeries, TMDBID: 7, Season: season, DoneAt: long, Tries: 5}, nil, true, nil); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := st.ShowGaps(ctx, []int64{st.onlyHidden(t).ID}); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	list, err := st.GapSearches(ctx)
	if err != nil || len(list) != 3 {
		t.Fatal(list, err)
	}
	for _, v := range list {
		if shown := v.Season == 1; v.Open() != shown || (v.Tries == 0) != shown || v.AskedAt.IsZero() {
			t.Errorf("%+v", v)
		}
	}
}
