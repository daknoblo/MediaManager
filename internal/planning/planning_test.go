package planning

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/store/storetest"
	"github.com/daknoblo/MediaManager/internal/tasks"
	"github.com/daknoblo/MediaManager/internal/titles"
)

// world answers requests to TMDB from prepared bodies.
type world struct {
	mu       sync.Mutex
	bodies   map[string]string
	requests []*url.URL
	status   int
}

func (w *world) RoundTrip(r *http.Request) (*http.Response, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.requests = append(w.requests, r.URL)
	status, body := http.StatusOK, w.bodies[strings.TrimPrefix(r.URL.Path, "/3")]
	if body == "" {
		status = http.StatusNotFound
	}
	if w.status != 0 {
		status = w.status
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func (w *world) count(path string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, u := range w.requests {
		if path == "" || strings.TrimPrefix(u.Path, "/3") == path {
			n++
		}
	}
	return n
}

func (w *world) last(path string) url.Values {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, u := range slices.Backward(w.requests) {
		if strings.TrimPrefix(u.Path, "/3") == path {
			return u.Query()
		}
	}
	return nil
}

func inDays(n int) string { return time.Now().AddDate(0, 0, n).Format(time.DateOnly) }

type fixture struct {
	*Service
	tmdb       *world
	alice, bob domain.Actor
	admin      domain.Actor
	st         *store.Store
	cfg        *config.Manager
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	cfg, err := config.Load(storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	settings := cfg.Get()
	settings.TMDB = config.TMDBSettings{APIKey: "fixture", Language: "de-DE", Region: "DE"}
	settings.Scan.TMDBRateLimitRPS = 50
	settings.Sources = append(settings.Sources, config.Source{ID: "home", Type: media.Jellyfin, Name: "Home", Enabled: true,
		Libraries: []config.Library{{ID: "all", Name: "All", Enabled: true}}})
	if err := cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storetest.At(t, t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	w := &world{bodies: map[string]string{
		"/movie/1": `{"id":1,"title":"Alpha","release_date":"` + inDays(20) + `","release_dates":{"results":[{"iso_3166_1":"US","release_dates":[{"type":3,"release_date":"` + inDays(3) + `T00:00:00.000Z"}]},
			{"iso_3166_1":"DE","release_dates":[{"type":3,"release_date":"` + inDays(25) + `T00:00:00.000Z"},{"type":4,"release_date":"` + inDays(80) + `T00:00:00.000Z"}]}]}}`,
		"/movie/2": `{"id":2,"title":"Beta","release_date":"2001-01-01","watch/providers":{"results":{"DE":{"flatrate":[{"provider_id":9},{"provider_id":1796}],"buy":[{"provider_id":2}]}}}}`,
		"/tv/3": `{"id":3,"name":"Gamma","status":"Returning Series","first_air_date":"2020-01-01","next_episode_to_air":{"season_number":2,"episode_number":3,"name":"Third","air_date":"` + inDays(10) + `"},
			"seasons":[{"season_number":1,"episode_count":2},{"season_number":2,"episode_count":4}]}`,
		"/tv/3/season/1": `{"episodes":[{"season_number":1,"episode_number":1,"air_date":"2020-01-01"}]}`,
		"/tv/3/season/2": `{"episodes":[{"season_number":2,"episode_number":1,"air_date":"` + inDays(-3) + `"},{"season_number":2,"episode_number":2,"name":"Second","air_date":"` + inDays(3) + `"},
			{"season_number":2,"episode_number":3,"name":"Third","air_date":"` + inDays(10) + `"},{"season_number":2,"episode_number":4,"name":"Fourth","air_date":"` + inDays(10) + `"}]}`,
		"/watch/providers/movie": `{"results":[
			{"provider_id":8,"provider_name":"Netflix","logo_path":"/n.jpg","display_priorities":{"DE":0}},
			{"provider_id":1796,"provider_name":"Netflix basic with Ads","display_priorities":{"DE":5}},
			{"provider_id":9,"provider_name":"Amazon Prime Video","display_priorities":{"DE":1}},
			{"provider_id":2,"provider_name":"Apple TV","display_priorities":{"DE":7}}]}`,
		"/watch/providers/tv": `{"results":[
			{"provider_id":8,"provider_name":"Netflix","display_priorities":{"DE":0}},
			{"provider_id":2303,"provider_name":"Paramount Plus Premium","display_priorities":{"DE":9}},
			{"provider_id":582,"provider_name":"Paramount+ Amazon Channel","display_priorities":{"DE":8}}]}`,
		"/genre/movie/list": `{"genres":[{"id":28,"name":"Action"},{"id":27,"name":"Horror"}]}`,
		"/genre/tv/list":    `{"genres":[{"id":10759,"name":"Action & Adventure"},{"id":10764,"name":"Reality"}]}`,
		"/discover/movie": `{"page":1,"total_pages":7,"total_results":130,"results":[{"id":1,"title":"Alpha","popularity":5,"vote_average":6,"release_date":"2024-01-01"},
			{"id":2,"title":"Beta","popularity":9,"vote_average":8,"release_date":"2023-01-01"}]}`,
		"/discover/tv":  `{"page":1,"total_pages":2,"total_results":30,"results":[{"id":3,"name":"Gamma","popularity":7,"vote_average":7,"first_air_date":"2025-01-01"}]}`,
		"/search/movie": `{"results":[{"id":2,"title":"Beta"}]}`,
		"/search/tv":    `{"results":[{"id":3,"name":"Gamma"}]}`,
		"/search/multi": `{"results":[{"id":9,"media_type":"person","name":"Beta"},{"id":2,"media_type":"movie","title":"Beta"},{"id":3,"media_type":"tv","name":"Gamma"}]}`,
	}}
	old := http.DefaultTransport
	http.DefaultTransport = w
	t.Cleanup(func() { http.DefaultTransport = old })

	model := titles.New(cfg, st, nil)
	queue := tasks.New(st, cfg.Gate(), nil)
	f := &fixture{tmdb: w, st: st, cfg: cfg}
	f.Service = New(cfg, st, model, library.New(cfg, st, model, nil), queue, nil)
	person := func(email string, role domain.Role) domain.Actor {
		if _, err := st.CreateUser(t.Context(), email, domain.UserChange{Role: role}); err != nil {
			t.Fatal(err)
		}
		u, err := st.UserByEmail(t.Context(), email)
		if err != nil {
			t.Fatal(err)
		}
		return domain.UserActor(u)
	}
	f.alice, f.bob = person("alice@example.com", domain.RoleUser), person("bob@example.com", domain.RoleUser)
	f.admin = person("admin@example.com", domain.RoleAdmin)
	return f
}

// own puts titles on the media server.
func (f *fixture) own(t *testing.T, items ...media.Item) {
	t.Helper()
	src, _ := f.cfg.Get().Source("home")
	for i := range items {
		items[i].ID = "home/" + strconv.Itoa(i)
		items[i].References = []media.Reference{{ID: "home", Type: media.Jellyfin, LibraryID: "home/all", ItemID: strconv.Itoa(i)}}
	}
	if err := f.st.SaveSourceAttempt(t.Context(), "home", src.Fingerprint(), &media.Snapshot{Items: items}, ""); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) set(t *testing.T, who domain.Actor, kind string, id int64, status domain.WatchStatus) {
	t.Helper()
	if err := f.SetStatus(t.Context(), who, kind, id, status); err != nil {
		t.Fatal(err)
	}
}

// work runs all queued tasks.
func (f *fixture) work(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); f.queue.Run(ctx) }()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		// First the schedule: once it is saved, its task is there as well.
		saved, scheduleErr := f.st.Schedule(t.Context(), TaskProviders)
		open := 0
		for _, typ := range []string{TaskFollow, TaskProviders} {
			tasks, err := f.st.OpenTasks(t.Context(), typ)
			if err != nil {
				t.Fatal(err)
			}
			open += len(tasks)
		}
		if scheduleErr == nil && saved != nil && open == 0 {
			break
		}
	}
	cancel()
	<-done
}

func keys(entries []Entry) []string {
	var out []string
	for _, e := range entries {
		out = append(out, e.Title.Name+":"+string(e.Status))
	}
	slices.Sort(out)
	return out
}

func TestEveryoneSeesOnlyTheOwnList(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	f.set(t, f.alice, media.MediaMovie, 1, domain.StatusPlanned)
	f.set(t, f.alice, media.MediaMovie, 2, domain.StatusWatched)
	f.set(t, f.bob, media.MediaMovie, 2, domain.StatusDropped)
	f.set(t, f.bob, media.MediaSeries, 3, domain.StatusWatching)
	f.work(t)

	for _, tc := range []struct {
		who  domain.Actor
		list []string
	}{
		{f.alice, []string{"Alpha:planned", "Beta:watched"}},
		{f.bob, []string{"Beta:dropped", "Gamma:watching"}},
		{f.admin, nil},
	} {
		list, err := f.Watchlist(ctx, tc.who)
		if err != nil || !slices.Equal(keys(list), tc.list) {
			t.Errorf("%s sees %v, want %v (%v)", tc.who.Label, keys(list), tc.list, err)
		}
	}

	// The calendar follows the own list, too.
	names := func(who domain.Actor) []string {
		events, err := f.Calendar(ctx, who, CalendarQuery{Days: 90})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range events {
			if !slices.Contains(out, e.Name) {
				out = append(out, e.Name)
			}
		}
		return out
	}
	if a, b, c := names(f.alice), names(f.bob), names(f.admin); !slices.Equal(a, []string{"Alpha"}) || !slices.Equal(b, []string{"Gamma"}) || c != nil {
		t.Errorf("calendars: alice %v, bob %v, admin %v", a, b, c)
	}

	// Status on title pages.
	for who, want := range map[*domain.Actor]domain.WatchStatus{&f.alice: domain.StatusWatched, &f.bob: domain.StatusDropped, &f.admin: ""} {
		d, err := f.Title(ctx, *who, media.MediaMovie, 2, -1)
		if err != nil || d.Status != want {
			t.Errorf("%s: status %q, want %q (%v)", who.Label, d.Status, want, err)
		}
	}

	// Changing and removing touches nobody else.
	f.set(t, f.alice, media.MediaMovie, 2, domain.StatusWatching)
	f.set(t, f.alice, media.MediaMovie, 1, "")
	list, _ := f.Watchlist(ctx, f.bob)
	if !slices.Equal(keys(list), []string{"Beta:dropped", "Gamma:watching"}) {
		t.Errorf("bob's list changed: %v", keys(list))
	}

	// Deleting an account takes its list along and nothing else.
	if err := f.st.DeleteUser(ctx, f.alice.UserID); err != nil {
		t.Fatal(err)
	}
	if rows, err := f.st.UserTitles(ctx, f.alice.UserID); err != nil || len(rows) != 0 {
		t.Errorf("list of a deleted account: %v, %v", rows, err)
	}
	if list, _ := f.Watchlist(ctx, f.bob); len(list) != 2 {
		t.Errorf("bob lost titles: %v", keys(list))
	}
}

func TestPersonalDataNeedsAPerson(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	disabled := domain.UserActor(domain.User{ID: f.alice.UserID, Disabled: true, Role: domain.RoleUser})
	for name, actor := range map[string]domain.Actor{"system": domain.SystemActor(), "cli": domain.OperatorActor(), "nobody": {}, "disabled": disabled,
		"waiting": domain.UserActor(domain.User{ID: f.alice.UserID}), "forged": {Type: domain.ActorUser, UserID: f.alice.UserID}} {
		checks := map[string]error{}
		_, checks["watchlist"] = f.Watchlist(ctx, actor)
		_, checks["statuses"] = f.Statuses(ctx, actor)
		checks["set"] = f.SetStatus(ctx, actor, media.MediaMovie, 1, domain.StatusPlanned)
		_, checks["calendar"] = f.Calendar(ctx, actor, CalendarQuery{})
		_, _, checks["providers"] = f.Providers(ctx, actor)
		checks["choose"] = f.SetProviders(ctx, actor, nil)
		_, checks["discover"] = f.Discover(ctx, actor, Filter{})
		_, checks["title"] = f.Title(ctx, actor, media.MediaMovie, 1, -1)
		for what, err := range checks {
			if !errors.Is(err, domain.ErrForbidden) {
				t.Errorf("%s as %s: %v", what, name, err)
			}
		}
	}
	if n := f.tmdb.count(""); n != 0 {
		t.Errorf("%d requests for refused callers", n)
	}
	if _, err := f.ProviderList(ctx, f.alice); !errors.Is(err, domain.ErrForbidden) {
		t.Errorf("list for corrections: %v", err)
	}
	if err := f.SetProviderGroup(ctx, f.alice, 8, "netflix"); !errors.Is(err, domain.ErrForbidden) {
		t.Errorf("shared grouping: %v", err)
	}
}

func TestSetStatusChecksInputAndTitle(t *testing.T) {
	f := newFixture(t)
	for _, tc := range []struct {
		kind   string
		id     int64
		status domain.WatchStatus
		want   error
	}{
		{media.MediaMovie, 1, "loved", ErrInvalid}, {"game", 1, domain.StatusPlanned, ErrInvalid}, {media.MediaMovie, -1, domain.StatusPlanned, ErrInvalid},
		{media.MediaMovie, 404, domain.StatusPlanned, ErrNotFound},
	} {
		if err := f.SetStatus(t.Context(), f.alice, tc.kind, tc.id, tc.status); !errors.Is(err, tc.want) {
			t.Errorf("%+v: %v", tc, err)
		}
	}
	if list, _ := f.Watchlist(t.Context(), f.alice); len(list) != 0 {
		t.Errorf("invalid input was stored: %v", keys(list))
	}
}

// What somebody has dropped must not even show in what is missing from the answer.
func TestTheCalendarForProgramsKeepsTheListPrivate(t *testing.T) {
	f := newFixture(t)
	f.own(t, media.Item{Type: media.Series, Name: "Gamma", ProviderIDs: map[string]string{"Tmdb": "3"}})
	if err := f.titles.Sync(t.Context(), media.MediaSeries, 3); err != nil {
		t.Fatal(err)
	}
	f.set(t, f.alice, media.MediaSeries, 3, domain.StatusDropped)
	owner := domain.User{ID: f.alice.UserID, Email: "alice@example.com", Role: domain.RoleUser, Modules: []domain.Permission{domain.LibraryView}}
	for personal, want := range map[bool]bool{false: true, true: false} {
		program := domain.AgentActor(owner, domain.Token{ID: 1, UserID: owner.ID, Modules: owner.Modules, Personal: personal})
		events, err := f.Calendar(t.Context(), program, CalendarQuery{Days: 30, Scope: ScopeLibrary})
		if err != nil || (len(events) > 0) != want {
			t.Errorf("personal %v: %d events, %v", personal, len(events), err)
		}
	}
}

func TestCalendarCombinesListAndInventory(t *testing.T) {
	f := newFixture(t)
	f.own(t, media.Item{Type: media.Series, Name: "Gamma", ProviderIDs: map[string]string{"Tmdb": "3"}})
	if err := f.titles.Sync(t.Context(), media.MediaSeries, 3); err != nil {
		t.Fatal(err)
	}
	f.set(t, f.alice, media.MediaMovie, 1, domain.StatusPlanned)
	f.work(t)
	type line struct {
		date, name, release string
		first, last         int
		owned               bool
	}
	read := func(who domain.Actor, q CalendarQuery) []line {
		t.Helper()
		events, err := f.Calendar(t.Context(), who, q)
		if err != nil {
			t.Fatal(err)
		}
		var out []line
		for _, e := range events {
			out = append(out, line{e.Date, e.Name, e.Release, e.FirstNumber, e.LastNumber, e.Owned})
		}
		return out
	}
	second := line{inDays(3), "Gamma", "", 2, 2, true}
	double := line{inDays(10), "Gamma", "", 3, 4, true} // both on one day
	cinema := line{inDays(25), "Alpha", media.ReleaseCinema, 0, 0, false}
	digital := line{inDays(80), "Alpha", media.ReleaseDigital, 0, 0, false}
	for name, tc := range map[string]struct {
		who  domain.Actor
		q    CalendarQuery
		want []line
	}{
		"everything":     {f.alice, CalendarQuery{Days: 90}, []line{second, double, cinema, digital}},
		"next 30 days":   {f.alice, CalendarQuery{Days: 30}, []line{second, double, cinema}},
		"own list":       {f.alice, CalendarQuery{Days: 90, Scope: ScopeMine}, []line{cinema, digital}},
		"inventory":      {f.alice, CalendarQuery{Days: 90, Scope: ScopeLibrary}, []line{second, double}},
		"series":         {f.alice, CalendarQuery{Days: 90, Kind: media.MediaSeries}, []line{second, double}},
		"somebody else":  {f.bob, CalendarQuery{Days: 90}, []line{second, double}},
		"unknown values": {f.bob, CalendarQuery{Days: 7, Kind: "x", Scope: "y"}, []line{second, double}},
	} {
		if got := read(tc.who, tc.q); !slices.Equal(got, tc.want) {
			t.Errorf("%s:\n got %v\nwant %v", name, got, tc.want)
		}
	}
	f.set(t, f.bob, media.MediaSeries, 3, domain.StatusDropped)
	if got := read(f.bob, CalendarQuery{Days: 90}); got != nil {
		t.Errorf("a dropped series is still announced: %v", got)
	}
}

func TestProvidersAreGroupedAndChosenPerPerson(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	if _, loading, err := f.Providers(ctx, f.alice); err != nil || !loading {
		t.Fatalf("first visit: loading %v, %v", loading, err)
	}
	f.work(t)
	names := func() map[string]string {
		groups, loading, err := f.Providers(ctx, f.alice)
		if err != nil || loading {
			t.Fatal(loading, err)
		}
		out := map[string]string{}
		for _, g := range groups {
			var ids []string
			for _, p := range g.Members {
				ids = append(ids, strconv.FormatInt(p.ID, 10))
			}
			out[g.Name] = g.Key + " " + strings.Join(ids, ",")
		}
		return out
	}
	want := map[string]string{"Netflix": "netflix 8,1796", "Amazon Prime Video": "amazon-prime-video 9", "Apple TV": "apple-tv 2", "Paramount+": "paramount-plus 582,2303"}
	if got := names(); len(got) != len(want) || got["Netflix"] != want["Netflix"] || got["Paramount+"] != want["Paramount+"] {
		t.Fatalf("groups %v, want %v", got, want)
	}

	choice := map[string]domain.ProviderChoice{"netflix": {Subscribed: true}, "apple-tv": {Wanted: true}}
	if err := f.SetProviders(ctx, f.alice, choice); err != nil {
		t.Fatal(err)
	}
	if err := f.SetProviders(ctx, f.alice, map[string]domain.ProviderChoice{"made-up": {Wanted: true}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("unknown group: %v", err)
	}
	for who, n := range map[*domain.Actor]int{&f.alice: 2, &f.bob: 0, &f.admin: 0} {
		groups, _, err := f.Providers(ctx, *who)
		if err != nil {
			t.Fatal(err)
		}
		chosen := 0
		for _, g := range groups {
			if g.Subscribed || g.Wanted {
				chosen++
			}
		}
		if chosen != n {
			t.Errorf("%s: %d chosen, want %d", who.Label, chosen, n)
		}
	}

	// A renamed service keeps the choice, a missing one becomes inactive.
	f.tmdb.bodies["/watch/providers/movie"] = `{"results":[{"provider_id":8,"provider_name":"Netflix Next","display_priorities":{"DE":0}}]}`
	f.tmdb.bodies["/watch/providers/tv"] = `{"results":[]}`
	if err := f.refreshProviders(ctx); err != nil {
		t.Fatal(err)
	}
	groups, _, err := f.Providers(ctx, f.alice)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range groups {
		if g.Active != (g.Key == "netflix") || (g.Key == "netflix" && !g.Subscribed) {
			t.Errorf("after the refresh: %+v", g)
		}
	}

	// An administrator corrects a grouping for everybody.
	if err := f.SetProviderGroup(ctx, f.admin, 2303, "netflix"); err != nil {
		t.Fatal(err)
	}
	if got := names()["Paramount+"]; got == "" && names()["Paramount+ Amazon Channel"] == "" {
		t.Errorf("correction lost the rest of the group: %v", names())
	}
	if err := f.SetProviderGroup(ctx, f.admin, 2303, "made-up"); !errors.Is(err, ErrInvalid) {
		t.Errorf("unknown target: %v", err)
	}
}

func TestDiscoverAsksForTheChosenProvidersOnly(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	f.own(t, media.Item{Type: media.Movie, Name: "Beta", ProviderIDs: map[string]string{"Tmdb": "2"}})
	if r, err := f.Discover(ctx, f.alice, Filter{}); err != nil || !r.Loading {
		t.Fatalf("%+v, %v", r, err)
	}
	f.work(t)
	if r, err := f.Discover(ctx, f.alice, Filter{}); err != nil || len(r.Providers)+len(r.Titles) != 0 || f.tmdb.count("/discover/movie") != 0 {
		t.Fatalf("without a choice: %+v, %v", r, err)
	}
	discover := func(filter Filter) Result {
		t.Helper()
		r, err := f.Discover(ctx, f.alice, filter)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	asked := func() string { return f.tmdb.last("/discover/movie").Get("with_watch_providers") }
	choose := func(c map[string]domain.ProviderChoice) {
		t.Helper()
		if err := f.SetProviders(ctx, f.alice, c); err != nil {
			t.Fatal(err)
		}
	}
	choose(map[string]domain.ProviderChoice{"netflix": {Subscribed: true}})
	r := discover(Filter{})
	if asked() != "8|1796" || r.Pages != 7 || r.Total != 160 || len(r.Titles) != 3 || r.Titles[0].Name != "Beta" || r.Titles[1].Name != "Gamma" || !r.Titles[0].Owned {
		t.Fatalf("asked for %s, got %+v", asked(), r)
	}
	// Combined genres name every genre once.
	if len(r.Genres) != 3 || r.Genres[0].Name != "Action" || r.Genres[2].Name != "Reality" {
		t.Fatalf("genres %+v", r.Genres)
	}
	choose(map[string]domain.ProviderChoice{"apple-tv": {Wanted: true}})
	discover(Filter{Sort: SortRating})
	if asked() != "2" {
		t.Errorf("wanted offer: %s", asked())
	}
	discover(Filter{Subscribed: true, Sort: SortRating, Page: 2})
	if asked() != "8|1796" {
		t.Errorf("subscriptions: %s", asked())
	}
	discover(Filter{Genre: 28, New: true})
	movies, series := f.tmdb.last("/discover/movie"), f.tmdb.last("/discover/tv")
	if movies.Get("with_genres") != "28" || series.Get("with_genres") != "10759" || movies.Get("primary_release_date.lte") != inDays(0) || movies.Get("sort_by") != "primary_release_date.desc" {
		t.Errorf("new action titles: %v, %v", movies, series)
	}
	before := f.tmdb.count("/discover/movie")
	if r := discover(Filter{Genre: 10764}); len(r.Titles) != 1 || f.tmdb.count("/discover/movie") != before {
		t.Errorf("a series genre returned movies: %+v", r)
	}

	// Titles the person knows can be left out.
	f.set(t, f.alice, media.MediaMovie, 1, domain.StatusWatched)
	f.set(t, f.alice, media.MediaSeries, 3, domain.StatusDropped)
	f.set(t, f.bob, media.MediaSeries, 3, domain.StatusPlanned)
	if r := discover(Filter{HideOwned: true, HideWatched: true, HideAbandoned: true}); len(r.Titles) != 0 || r.Hidden != 3 {
		t.Errorf("known titles are shown: %+v", r)
	}
	if r := discover(Filter{HideOwned: true}); len(r.Titles) != 2 || r.Titles[0].Status != domain.StatusDropped {
		t.Errorf("only owned titles are hidden: %+v", r)
	}

	// Looking for a title shows what is known about it. The same is asked for once, but only
	// for the same person.
	for range 2 {
		if r, err := f.Lookup(t.Context(), f.alice, " beta "); err != nil || len(r) != 2 || !r[0].Owned || r[1].Kind != media.MediaSeries || r[1].Status != domain.StatusDropped || f.tmdb.last("/search/multi").Get("query") != "beta" {
			t.Errorf("search: %+v, %v", r, err)
		}
	}
	if n := f.tmdb.count("/search/multi"); n != 1 {
		t.Errorf("asked %d times", n)
	}
	if r, err := f.Lookup(t.Context(), f.bob, "beta"); err != nil || r[1].Status != domain.StatusPlanned || f.tmdb.count("/search/multi") != 2 {
		t.Errorf("somebody else: %+v, %v", r, err)
	}
	for _, text := range []string{"", "  ", strings.Repeat("x", 201)} {
		if _, err := f.Lookup(t.Context(), f.bob, text); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", text, err)
		}
	}

	// The same list is asked for once.
	n := f.tmdb.count("")
	discover(Filter{})
	discover(Filter{})
	if f.tmdb.count("") != n {
		t.Errorf("%d additional requests for cached lists", f.tmdb.count("")-n)
	}
}

func TestOnePersonCannotUseUpTheBudget(t *testing.T) {
	f := newFixture(t)
	busy := 0
	for i := range 80 {
		if _, err := f.Lookup(t.Context(), f.alice, "x"+strconv.Itoa(i)); errors.Is(err, ErrBusy) {
			busy++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if busy == 0 || f.tmdb.count("") > 65 {
		t.Fatalf("%d refused, %d requests", busy, f.tmdb.count(""))
	}
	if _, err := f.Lookup(t.Context(), f.bob, "x"); err != nil {
		t.Fatalf("somebody else is locked out: %v", err)
	}
}

// Whether a title is already stored tells that somebody looked at it. The answer
// must therefore be the same as for a title nobody ever opened.
func TestTitlePageDoesNotTellWhatOthersOpened(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	f.set(t, f.alice, media.MediaMovie, 2, domain.StatusPlanned)
	if _, err := f.Title(ctx, f.alice, media.MediaSeries, 3, 1); err != nil {
		t.Fatal(err)
	}
	carol, dave := f.bob, f.bob // budgets and memories belong to user IDs
	carol.UserID, dave.UserID = 1001, 1002
	outcomes := func(who domain.Actor) []error {
		_, stored := f.Title(ctx, who, media.MediaMovie, 2, -1)
		_, season := f.Title(ctx, who, media.MediaSeries, 3, 1)
		_, unknown := f.Title(ctx, who, media.MediaMovie, 1, -1)
		return []error{stored, season, unknown, f.SetStatus(ctx, who, media.MediaMovie, 2, domain.StatusPlanned)}
	}
	expect := func(what string, want error, got []error) {
		t.Helper()
		for i, err := range got {
			if !errors.Is(err, want) {
				t.Errorf("%s, case %d: %v, want %v", what, i, err, want)
			}
		}
	}
	for f.titles.Spend(f.bob.UserID, 1) == nil {
	}
	expect("without budget", ErrBusy, outcomes(f.bob))
	for f.titles.Spend(f.admin.UserID, 1) == nil {
	}
	_, search := f.library.Search(ctx, f.admin, media.Movie, "x")
	_, track := f.library.Track(ctx, f.admin, media.Movie, 2)
	expect("shared collection without budget", ErrBusy, []error{search, track})

	settings := f.cfg.Get()
	settings.TMDB.APIKey = ""
	if err := f.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	expect("without key", ErrNotConfigured, outcomes(carol))
	if _, err := f.Title(ctx, f.alice, media.MediaMovie, 2, -1); err != nil {
		t.Errorf("the own title is gone: %v", err)
	}

	settings.TMDB.APIKey = "fixture"
	if err := f.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	n := f.tmdb.count("/movie/2") + f.tmdb.count("/tv/3") + f.tmdb.count("/tv/3/season/1")
	for range 2 {
		if _, err := f.Title(ctx, dave, media.MediaMovie, 2, -1); err != nil {
			t.Fatal(err)
		}
		if _, err := f.Title(ctx, dave, media.MediaSeries, 3, 1); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.tmdb.count("/movie/2") + f.tmdb.count("/tv/3") + f.tmdb.count("/tv/3/season/1") - n; got != 3 {
		t.Errorf("%d requests for two titles and a season opened twice, want 3", got)
	}
}

func TestStatusChangesAreChargedAndFollowedOnce(t *testing.T) {
	f := newFixture(t)
	f.set(t, f.alice, media.MediaSeries, 3, domain.StatusPlanned)
	f.work(t)
	f.set(t, f.alice, media.MediaSeries, 3, domain.StatusWatching)
	if open, err := f.st.OpenTasks(t.Context(), TaskFollow); err != nil || len(open) != 0 {
		t.Errorf("a complete title is requested again: %+v, %v", open, err)
	}
	if recent, err := f.queue.Recent(t.Context(), 50); err != nil || slices.ContainsFunc(recent, func(t domain.Task) bool { return t.Type == TaskFollow }) {
		t.Errorf("the list of tasks tells that somebody follows a title: %+v, %v", recent, err)
	}
	for f.titles.Spend(f.alice.UserID, 1) == nil {
	}
	if err := f.SetStatus(t.Context(), f.alice, media.MediaSeries, 3, domain.StatusWatched); err != nil {
		t.Errorf("a title on the own list cannot be changed without budget: %v", err)
	}
	if d, err := f.Title(t.Context(), f.alice, media.MediaSeries, 3, 2); err != nil || d.Season == nil || len(d.Season.Episodes) != 4 {
		t.Errorf("the season of a followed series is missing without budget: %+v, %v", d.SeasonErr, err)
	}
	f.set(t, f.alice, media.MediaSeries, 3, "")
	if err := f.SetStatus(t.Context(), f.alice, media.MediaSeries, 3, domain.StatusPlanned); !errors.Is(err, ErrBusy) {
		t.Errorf("following again is free: %v", err)
	}
}

// The own list gives access to the current season. If it could not be loaded for
// this person, episodes on the page would come from somebody else.
func TestFollowingLoadsTheCurrentSeasonItself(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	f.set(t, f.alice, media.MediaSeries, 3, domain.StatusWatching)
	if _, err := f.Title(ctx, f.bob, media.MediaSeries, 3, -1); err != nil {
		t.Fatal(err)
	}
	f.tmdb.mu.Lock()
	f.tmdb.status = http.StatusUnauthorized
	f.tmdb.mu.Unlock()
	if err := f.SetStatus(ctx, f.bob, media.MediaSeries, 3, domain.StatusPlanned); err == nil {
		t.Fatal("the series was added although its season could not be loaded")
	}
	if events, err := f.Calendar(ctx, f.bob, CalendarQuery{Days: 30, Scope: ScopeMine}); err != nil || len(events) != 0 {
		t.Errorf("the calendar shows what somebody else loaded: %+v, %v", events, err)
	}
	if d, err := f.Title(ctx, f.alice, media.MediaSeries, 3, 2); err != nil || d.Season == nil {
		t.Errorf("the follower lost the season: %v, %v", d.SeasonErr, err)
	}
}

// Someone could open a title, reset the metadata without a key and look again:
// what is still there is on somebody's list.
func TestResetDoesNotTellWhatOthersFollow(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	f.set(t, f.alice, media.MediaMovie, 2, domain.StatusPlanned)
	if _, err := f.Title(ctx, f.admin, media.MediaMovie, 2, -1); err != nil {
		t.Fatal(err)
	}
	settings := f.cfg.Get()
	settings.TMDB.APIKey = ""
	if err := f.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.ResetData(ctx, store.ResetMetadata); err != nil {
		t.Fatal(err)
	}
	f.Forget()
	if _, err := f.Title(ctx, f.admin, media.MediaMovie, 2, -1); !errors.Is(err, ErrNotConfigured) {
		t.Errorf("the page tells that the title is on a list: %v", err)
	}
	if _, err := f.library.Track(ctx, f.admin, media.Movie, 2); err == nil {
		t.Error("the shared collection tells that the title is on a list")
	}
}

func TestTitlePageShowsOffersOfTheRegion(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	if d, err := f.Title(ctx, f.alice, media.MediaMovie, 2, -1); err != nil || !d.OffersPending {
		t.Fatalf("before the provider list is known: %+v, %v", d, err)
	}
	f.work(t)
	if err := f.SetProviders(ctx, f.alice, map[string]domain.ProviderChoice{"netflix": {Subscribed: true}}); err != nil {
		t.Fatal(err)
	}
	d, err := f.Title(ctx, f.alice, media.MediaMovie, 2, -1)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, o := range d.Offers {
		got = append(got, o.Kind+" "+o.Provider.Name+" "+strconv.FormatBool(o.Subscribed))
	}
	want := []string{"flatrate Amazon Prime Video false", "flatrate Netflix basic with Ads true", "buy Apple TV false"}
	if !slices.Equal(got, want) {
		t.Fatalf("offers %v, want %v", got, want)
	}
	if n := f.tmdb.count("/movie/2"); n != 1 {
		t.Errorf("%d requests for one title", n)
	}
	s, err := f.Title(ctx, f.alice, media.MediaSeries, 3, 2)
	if err != nil || s.Season == nil || len(s.Season.Episodes) != 4 || f.tmdb.count("/tv/3/season/1") != 0 {
		t.Fatalf("season: %+v, %v", s.Season, err)
	}
	if _, err := f.Title(ctx, f.alice, media.MediaSeries, 3, 9); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing season: %v", err)
	}
}
