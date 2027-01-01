package library

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/store/storetest"
	"github.com/daknoblo/MediaManager/internal/titles"
)

type fixture struct {
	*Service
	t      *testing.T
	st     *store.Store
	loader domain.Actor
	viewer domain.Actor
}

// newFixture has a series with gaps in two seasons, a series of movies with two missing parts
// and a movie on the shared collection.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(storetest.At(t, dir, "mediamanager.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg, err := config.LoadStore(dir, st)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{Service: New(cfg, st, titles.New(cfg, st, nil), nil), t: t, st: st}
	account := func(email string, modules ...domain.Permission) domain.Actor {
		id, err := st.CreateUser(t.Context(), email, domain.UserChange{Role: domain.RoleUser, Modules: modules})
		if err != nil {
			t.Fatal(err)
		}
		u, err := st.UserByID(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		return domain.UserActor(u)
	}
	f.loader = account("loader@example.com", domain.LibraryView, domain.Download)
	f.viewer = account("viewer@example.com", domain.LibraryView)
	f.compare(map[int][]int{1: {3}, 2: {1, 2, 5}})
	return f
}

// compare publishes a comparison with these episodes missing.
func (f *fixture) compare(missing map[int][]int) {
	f.t.Helper()
	ctx := f.t.Context()
	for _, v := range []media.VirtualEntry{{Type: media.Series, TMDBID: 7, Title: "Harbour"}, {Type: media.Movie, TMDBID: 20, Title: "Lantern"}} {
		if err := f.st.MutateVirtual(ctx, v, false); err != nil {
			f.t.Fatal(err)
		}
	}
	lib := media.Provenance{References: []media.Reference{{LibraryID: "shows"}}}
	series := media.MediaStat{Type: media.MediaSeries, TMDBID: 7, Title: "Harbour", Provenance: lib, LibraryAvailability: &media.LibraryAvailability{}}
	var gaps []media.Finding
	total := 0
	for sn := 1; sn <= 3; sn++ {
		list := missing[sn]
		series.Seasons = append(series.Seasons, media.SeasonStat{Number: sn, Total: 6, Episodes: 6 - len(list)})
		series.TotalEpisodes, series.Episodes = series.TotalEpisodes+6, series.Episodes+6-len(list)
		total += len(list)
		if len(list) == 0 {
			continue
		}
		detail, _ := json.Marshal(map[string]any{"seasonNumber": sn, "episodeCount": 6, "missingEpisodes": list, "airDates": map[string]string{"5": "2026-01-01"}})
		gaps = append(gaps, media.Finding{Kind: media.KindMissingEpisodes, MediaType: media.MediaSeries, TMDBID: 7, Title: "Harbour", SeasonNumber: &sn, Details: string(detail), Provenance: lib})
	}
	series.LibraryAvailability.ReleasedEpisodes, series.LibraryAvailability.Complete = 18, total == 0
	parts, _ := json.Marshal(map[string]any{"collectionName": "Glass", "missingParts": []map[string]any{{"tmdbId": 11, "title": "Glass II"}, {"tmdbId": 12, "title": "Glass III"}}})
	gaps = append(gaps, media.Finding{Kind: media.KindMissingCollection, MediaType: media.MediaMovie, TMDBID: 900, Title: "Glass", Details: string(parts)},
		media.Finding{Kind: media.KindMissingMovie, MediaType: media.MediaMovie, TMDBID: 20, Title: "Lantern", Details: `{"releaseDate":"2025-01-01"}`})
	_, revision, err := f.st.VirtualEntries(ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	id, err := f.st.StartScanRun(ctx)
	if err == nil {
		err = f.st.PublishScan(ctx, id, gaps, []media.LibrarySummary{{ID: "shows", Name: "Shows", Missing: total}}, []media.MediaStat{series}, nil, media.RunMetadata{Revision: revision})
	}
	if err != nil {
		f.t.Fatal(err)
	}
}

// open lists what is missing, in the form of GapRef.
func (f *fixture) open() []string {
	f.t.Helper()
	list, err := f.OpenGaps(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	out := []string{}
	for _, g := range list {
		if g.Kind == media.MediaMovie {
			out = append(out, GapRef{g.Kind, g.TMDBID, media.AllOf, media.AllOf}.String())
		}
		for _, n := range g.Episodes {
			out = append(out, GapRef{g.Kind, g.TMDBID, g.Season, n}.String())
		}
	}
	return out
}

func (f *fixture) hide(refs ...string) {
	f.t.Helper()
	var list []GapRef
	for _, r := range refs {
		ref, err := ParseGapRef(r)
		if err != nil {
			f.t.Fatal(err)
		}
		list = append(list, ref)
	}
	if err := f.HideGaps(f.t.Context(), f.loader, list, " not now "); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) hidden(who domain.Actor) []HiddenGap {
	f.t.Helper()
	list, err := f.Hidden(f.t.Context(), who)
	if err != nil {
		f.t.Fatal(err)
	}
	return list
}

func TestHiddenGapsCountNowhere(t *testing.T) {
	all := []string{"movie:11", "movie:12", "movie:20", "series:7:1:3", "series:7:2:1", "series:7:2:2", "series:7:2:5"}
	without := func(gone ...string) []string {
		return slices.DeleteFunc(slices.Clone(all), func(v string) bool { return slices.Contains(gone, v) })
	}
	for name, tc := range map[string]struct {
		hide  []string
		left  []string
		total int // episodes of the series that still count
	}{
		"nothing":            {nil, all, 18},
		"an episode":         {[]string{"series:7:2:2"}, without("series:7:2:2"), 17},
		"a season":           {[]string{"series:7:2"}, without("series:7:2:1", "series:7:2:2", "series:7:2:5"), 15},
		"both, and it again": {[]string{"series:7:2", "series:7:2:1", "series:7:2"}, without("series:7:2:1", "series:7:2:2", "series:7:2:5"), 15},
		"the series":         {[]string{"series:7"}, []string{"movie:11", "movie:12", "movie:20"}, 14},
		"a movie":            {[]string{"movie:20"}, without("movie:20"), 18},
		"one part":           {[]string{"movie:12"}, without("movie:12"), 18},
		"all parts":          {[]string{"collection:900"}, without("movie:11", "movie:12"), 18},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			if len(tc.hide) > 0 {
				f.hide(tc.hide...)
			}
			if got := f.open(); !slices.Equal(got, tc.left) {
				t.Errorf("%v", got)
			}
			run, err := f.CurrentRun(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			m := run.Media[0]
			if gone := 18 - tc.total; m.TotalEpisodes != tc.total || m.LibraryAvailability.ReleasedEpisodes != tc.total || run.Libraries[0].Missing != 4-gone || m.LibraryAvailability.Complete != (gone == 4) {
				t.Errorf("%d of %+v, library %+v", m.TotalEpisodes, m.LibraryAvailability, run.Libraries[0])
			}
			if v := f.View(t.Context()); v.Err != nil || v.Run.Media[0].TotalEpisodes != tc.total || v.Saved.Media[0].TotalEpisodes != 18 {
				t.Errorf("%+v", v.Run.Media[0])
			}
		})
	}
}

func TestHidingOutlastsComparisons(t *testing.T) {
	f := newFixture(t)
	f.hide("series:7:2", "series:7:1:3")
	if got := f.open(); !slices.Equal(got, []string{"movie:11", "movie:12", "movie:20"}) {
		t.Fatalf("%v", got)
	}
	// The file comes, and other episodes come out.
	f.compare(map[int][]int{1: {4}, 2: {6}, 3: {1}})
	if got := f.open(); !slices.Equal(got, []string{"movie:11", "movie:12", "movie:20", "series:7:1:4", "series:7:3:1"}) {
		t.Fatalf("%v", got)
	}
	states := map[string]string{}
	for _, v := range f.hidden(f.viewer) {
		states[GapRef{v.Kind, v.TMDBID, v.Season, v.Episode}.String()] = v.State
		if v.Reason != "not now" || v.Name != "Harbour" {
			t.Errorf("%+v", v)
		}
	}
	if states["series:7:1:3"] != HiddenNone || states["series:7:2"] != HiddenMissing {
		t.Errorf("%v", states)
	}
	// It is gone again.
	f.compare(map[int][]int{1: {3}})
	if got := f.open(); slices.Contains(got, "series:7:1:3") {
		t.Errorf("%v", got)
	}
	var ids []int64
	for _, v := range f.hidden(f.loader) {
		ids = append(ids, v.ID)
	}
	if err := f.ShowGaps(t.Context(), f.viewer, ids); !errors.Is(err, domain.ErrForbidden) {
		t.Errorf("without the module: %v", err)
	}
	if err := f.ShowGaps(t.Context(), f.loader, append(ids, 99)); !errors.Is(err, domain.ErrNotFound) || len(f.hidden(f.loader)) != 2 {
		t.Errorf("one that does not exist: %v", err)
	}
	if err := f.ShowGaps(t.Context(), f.loader, ids); err != nil {
		t.Fatal(err)
	}
	if got := f.open(); !slices.Contains(got, "series:7:1:3") {
		t.Errorf("%v", got)
	}
}

func TestAnApprovedWishComesFirst(t *testing.T) {
	f := newFixture(t)
	f.hide("series:7", "movie:12", "collection:900")
	wish := func(title media.Title, season int, state domain.WishState) {
		t.Helper()
		if err := f.st.AddWish(t.Context(), f.viewer.UserID, title, season, ""); err != nil {
			t.Fatal(err)
		}
		own, err := f.st.WishesOf(t.Context(), f.viewer.UserID, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range own {
			if w.Title.Key() == title.Key() && state != domain.WishOpen {
				if err := f.st.DecideWish(t.Context(), w.ID, f.loader.UserID, state, ""); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	series, part := media.Title{Kind: media.MediaSeries, TMDBID: 7, Name: "Harbour"}, media.Title{Kind: media.MediaMovie, TMDBID: 12, Name: "Glass III"}
	wish(series, 2, domain.WishOpen)
	if got := f.open(); !slices.Equal(got, []string{"movie:20"}) {
		t.Fatalf("a wish nobody has decided about: %v", got)
	}
	wish(part, 0, domain.WishApproved)
	own, _ := f.st.WishesOf(t.Context(), f.viewer.UserID, 10)
	for _, w := range own {
		if w.Season == 2 {
			if err := f.st.DecideWish(t.Context(), w.ID, f.loader.UserID, domain.WishApproved, ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := f.open(); !slices.Equal(got, []string{"movie:12", "movie:20", "series:7:2:1", "series:7:2:2", "series:7:2:5"}) {
		t.Fatalf("%v", got)
	}
	for _, v := range f.hidden(f.loader) {
		if v.State != HiddenWished {
			t.Errorf("%+v", v)
		}
	}
	// Whoever does not deal with wishes only sees what is still hidden, as if the rest had been
	// shown again.
	rest := map[string]int{}
	for _, v := range f.hidden(f.viewer) {
		rest[GapRef{v.Kind, v.TMDBID, v.Season, v.Episode}.String()+" "+v.State] = v.Count
	}
	if len(rest) != 2 || rest["series:7:1 missing"] != 1 || rest["movie:11 missing"] != 1 {
		t.Errorf("%v", rest)
	}
	for _, w := range own {
		if err := f.st.DecideWish(t.Context(), w.ID, f.loader.UserID, domain.WishRejected, ""); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.open(); !slices.Equal(got, []string{"movie:20"}) {
		t.Errorf("the wish is over: %v", got)
	}
}

func TestOnlyWhatEverybodyKnowsCanBeHidden(t *testing.T) {
	f := newFixture(t)
	ref := GapRef{media.MediaSeries, 7, media.AllOf, media.AllOf}
	if err := f.HideGaps(t.Context(), f.viewer, []GapRef{ref}, ""); !errors.Is(err, domain.ErrForbidden) {
		t.Errorf("without the module: %v", err)
	}
	other := ref
	other.TMDBID = 8 // known to an administrator at most
	if err := f.HideGaps(t.Context(), f.loader, []GapRef{ref, other}, ""); !errors.Is(err, domain.ErrNotFound) || len(f.hidden(f.loader)) != 0 {
		t.Errorf("a strange title: %v", err)
	}
	if err := f.HideGaps(t.Context(), f.loader, nil, ""); !errors.Is(err, ErrInvalid) {
		t.Errorf("nothing: %v", err)
	}
	for _, bad := range []string{"", "series", "series:", "series:0", "series:-7", "series:7:x", "series:7:1:2:3", "movie:7:1", "own:7", "series:7:-1", "series:7:99999", "movie:99999999999999999999"} {
		if r, err := ParseGapRef(bad); err == nil {
			t.Errorf("%q is %+v", bad, r)
		}
	}
	for _, good := range []string{"series:7", "series:7:0", "series:7:0:1", "series:7:2:0", "movie:7", "collection:7"} {
		if r, err := ParseGapRef(good); err != nil || r.String() != good {
			t.Errorf("%q is %+v, %v", good, r, err)
		}
	}
}

func TestNobodyCanWishForSpecials(t *testing.T) {
	for _, c := range []struct {
		kind           string
		wished, season int
		want           bool
	}{{media.MediaMovie, 0, 0, true}, {media.MediaSeries, 0, 0, false}, {media.MediaSeries, 0, 3, true}, {media.MediaSeries, 3, 3, true}, {media.MediaSeries, 3, 2, false}, {media.MediaSeries, 3, 0, false}} {
		if got := Wishes(c.kind, c.wished, c.season); got != c.want {
			t.Errorf("%+v", c)
		}
	}
}
