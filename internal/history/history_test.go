package history

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/importers"
	"github.com/daknoblo/MediaManager/internal/importers/table"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/source"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/tasks"
	"github.com/daknoblo/MediaManager/internal/titles"
)

// details answers requests for the details of the invented titles.
type details struct{}

func (details) RoundTrip(r *http.Request) (*http.Response, error) {
	status, body := http.StatusNotFound, `{}`
	for _, v := range world {
		if r.URL.Path != fmt.Sprintf("/3/%s/%d", v.kind, v.id) {
			continue
		}
		status = http.StatusOK
		if v.kind == "movie" {
			body = fmt.Sprintf(`{"id":%d,"title":%q,"release_date":%q}`, v.id, v.de, v.date)
			continue
		}
		var seasons []string
		for n, episodes := range v.seasons {
			seasons = append(seasons, fmt.Sprintf(`{"season_number":%d,"episode_count":%d}`, n, len(episodes)))
		}
		body = fmt.Sprintf(`{"id":%d,"name":%q,"status":"Ended","first_air_date":%q,"seasons":[%s]}`, v.id, v.de, v.date, strings.Join(seasons, ","))
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// mediaServer pretends that people have watched something on a media server.
type mediaServer struct {
	watched map[string][]media.Watched
	err     error
}

func (m *mediaServer) Libraries(context.Context) ([]media.Library, error) { return nil, nil }
func (m *mediaServer) Snapshot(context.Context) (media.Snapshot, error)   { return media.Snapshot{}, nil }
func (m *mediaServer) Accounts(context.Context) ([]media.Account, error) {
	return []media.Account{{ID: "a1", Name: "ada"}, {ID: "b1", Name: "ben"}}, m.err
}
func (m *mediaServer) Watched(_ context.Context, account string) ([]media.Watched, error) {
	return m.watched[account], m.err
}

type fixture struct {
	*Service
	st                *store.Store
	cfg               *config.Manager
	logs              *bytes.Buffer
	alice, bob, admin domain.Actor
	server            *mediaServer
	changes           int
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	cfg, err := config.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cfg.Close() })
	settings := cfg.Get()
	settings.TMDB = config.TMDBSettings{APIKey: "fixture", Language: "de-DE", Region: "DE"}
	settings.Scan.TMDBRateLimitRPS = 50
	settings.Sources = append(settings.Sources, config.Source{ID: "home", Type: media.Jellyfin, Name: "Home", Enabled: true,
		Jellyfin: config.JellyfinSettings{URL: "https://media.example.test", APIKey: "x"}, Libraries: []config.Library{{ID: "all", Name: "All", Enabled: true}}})
	if err := cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	old := http.DefaultTransport
	http.DefaultTransport = details{}
	t.Cleanup(func() { http.DefaultTransport = old })

	f := &fixture{st: st, cfg: cfg, logs: &bytes.Buffer{}, server: &mediaServer{watched: map[string][]media.Watched{}}}
	log := slog.New(slog.NewTextHandler(f.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	model := titles.New(cfg, st, log)
	f.Service = New(cfg, st, model, library.New(cfg, st, model, log), tasks.New(st, cfg.Gate(), log), log, func(context.Context, int64) { f.changes++ })
	requests := 0
	f.catalog = func(_ config.Settings, language string) catalog {
		short, _, _ := strings.Cut(language, "-")
		return tmdbIn{short, &requests}
	}
	f.Service.server = func(config.Source) (source.Adapter, error) { return f.server, nil }
	roles, err := st.Roles(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	person := func(email, builtin string) domain.Actor {
		for _, r := range roles {
			if r.Builtin == builtin {
				if _, err := st.CreateUser(t.Context(), email, "", &r.ID); err != nil {
					t.Fatal(err)
				}
			}
		}
		u, err := st.UserByEmail(t.Context(), email)
		if err != nil {
			t.Fatal(err)
		}
		return domain.UserActor(u)
	}
	f.alice, f.bob, f.admin = person("alice@example.com", domain.BuiltinUser), person("bob@example.com", domain.BuiltinUser), person("admin@example.com", domain.BuiltinAdmin)
	return f
}

func (f *fixture) upload(t *testing.T, who domain.Actor, file string) Upload {
	t.Helper()
	u, err := f.Import(t.Context(), who, []byte(file), importers.Options{})
	if err != nil {
		t.Fatal(err)
	}
	f.run(t, f.match, who)
	return u
}

func (f *fixture) run(t *testing.T, work func(context.Context, int64) error, who domain.Actor) {
	t.Helper()
	if err := work(t.Context(), who.UserID); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) overview(t *testing.T, who domain.Actor) Overview {
	t.Helper()
	o, err := f.Overview(t.Context(), who)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func (f *fixture) accept(t *testing.T, who domain.Actor) {
	t.Helper()
	if err := f.Apply(t.Context(), who, true); err != nil {
		t.Fatal(err)
	}
	f.run(t, f.digest, who)
}

func (f *fixture) statuses(t *testing.T, who domain.Actor) map[string]domain.WatchStatus {
	t.Helper()
	s, err := f.st.UserStatuses(t.Context(), who.UserID)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func ago(days int) string { return time.Now().AddDate(0, 0, -days).Format("02.01.2006") }

func file(lines ...string) string {
	out := "Title,Date\n"
	for i := 0; i+1 < len(lines); i += 2 {
		out += fmt.Sprintf("%q,%s\n", lines[i], lines[i+1])
	}
	return out
}

func TestImportCountsOnlyAfterItIsAccepted(t *testing.T) {
	f := newFixture(t)
	text := file("Der Möwenturm: Staffel 1: Ebbe", ago(5), "Der Möwenturm: Staffel 1: Flut", ago(4), "Zug, der nie hält", ago(300), "Glashaus", ago(40), "Zug, der nie hält", ago(300))
	if u := f.upload(t, f.alice, text); u.Added != 5 || u.Known != 0 {
		t.Fatalf("%+v", u)
	}
	o := f.overview(t, f.alice)
	if o.Import == nil || o.Import.State != domain.ImportReady || o.Counts.Titles[domain.MatchFound] != 2 || o.Counts.Lines[domain.MatchReview] != 1 || o.Titles != 0 {
		t.Fatalf("preview: %+v", o)
	}
	if _, err := f.Import(t.Context(), f.alice, []byte(text), importers.Options{}); !errors.Is(err, domain.ErrImportOpen) {
		t.Fatalf("a second file while one is open: %v", err)
	}
	f.accept(t, f.alice)
	if o = f.overview(t, f.alice); o.Import != nil || o.Titles != 2 || o.Groups != 1 || f.changes != 1 {
		t.Fatalf("accepted: %+v, %d changes", o, f.changes)
	}
	if s := f.statuses(t, f.alice); s["series:1"] != domain.StatusWatching || s["movie:101"] != domain.StatusWatched || len(s) != 2 {
		t.Fatalf("statuses: %v", s)
	}

	// The same file again, and a later one that contains it.
	if _, err := f.Import(t.Context(), f.alice, []byte(text), importers.Options{}); !errors.Is(err, ErrNothingNew) {
		t.Fatalf("the same file: %v", err)
	}
	if u := f.upload(t, f.alice, file("Der Möwenturm: Staffel 1: Das Leuchtfeuer", ago(1), "Glashaus", ago(20))+strings.SplitN(text, "\n", 2)[1]); u.Added != 2 || u.Known != 5 {
		t.Fatalf("a later file: %+v", u)
	}
	f.accept(t, f.alice)
	page, err := f.Watched(t.Context(), f.alice, media.MediaSeries, "", 1)
	if err != nil || page.Total != 1 || page.Items[0].Times != 3 || page.Items[0].Units != 3 {
		t.Fatalf("history: %+v, %v", page, err)
	}

	// A decision counts for all lines and is remembered.
	groups, err := f.Review(t.Context(), f.alice, 1, false)
	if err != nil || len(groups.Items) != 1 || groups.Items[0].Lines != 2 {
		t.Fatalf("review: %+v, %v", groups, err)
	}
	if n, err := f.Decide(t.Context(), f.alice, []Decision{{Names: []int64{groups.Items[0].Names[0].ID}, Kind: media.MediaMovie, TMDBID: 108}}); err != nil || n != 1 {
		t.Fatalf("%d, %v", n, err)
	}
	f.upload(t, f.alice, file("Glashaus", ago(2)))
	f.accept(t, f.alice)
	events, err := f.st.WatchEvents(t.Context(), f.alice.UserID, media.MediaMovie, 108)
	if err != nil || len(events) != 3 {
		t.Fatalf("remembered decision: %+v, %v", events, err)
	}
}

func TestSeveralNamesOfASeriesAreDecidedAtOnce(t *testing.T) {
	f := newFixture(t)
	f.upload(t, f.alice, file("Uhrmacherin, die: Feder", ago(3), "Uhrmacherin, die: Zeiger", ago(2), "Uhrmacherin, die: Etwas anderes", ago(1)))
	groups, err := f.Review(t.Context(), f.alice, 1, false)
	if err != nil || len(groups.Items) != 1 || len(groups.Items[0].Names) != 3 {
		t.Fatalf("%+v, %v", groups, err)
	}
	if split, err := f.Review(t.Context(), f.alice, 1, true); err != nil || len(split.Items) != 3 {
		t.Fatalf("one by one: %+v, %v", split, err)
	}
	var ids []int64
	for _, n := range groups.Items[0].Names {
		ids = append(ids, n.ID)
	}
	if _, err := f.Decide(t.Context(), f.alice, []Decision{{Names: ids, Kind: media.MediaSeries, TMDBID: 9}}); err != nil {
		t.Fatal(err)
	}
	f.run(t, f.match, f.alice)
	f.accept(t, f.alice)
	events, err := f.st.WatchEvents(t.Context(), f.alice.UserID, media.MediaSeries, 9)
	if err != nil || len(events) != 3 || events[0].Known || events[1].Number != 3 || events[2].Number != 1 {
		t.Fatalf("%+v, %v", events, err)
	}
	// Ignoring them takes them out again.
	if _, err := f.Decide(t.Context(), f.alice, []Decision{{Names: ids}}); err != nil {
		t.Fatal(err)
	}
	if o := f.overview(t, f.alice); o.Titles != 0 {
		t.Fatalf("ignored names still count: %+v", o)
	}
}

// Every repetition would rebuild the events of the name while everybody waits.
func TestARepeatedNameIsDecidedOnce(t *testing.T) {
	f := newFixture(t)
	lines := []string{}
	for i := range 2000 {
		lines = append(lines, "Uhrmacherin, die: Feder", ago(i+1))
	}
	f.upload(t, f.alice, file(lines...))
	groups, err := f.Review(t.Context(), f.alice, 1, false)
	if err != nil || len(groups.Items) != 1 {
		t.Fatalf("%+v, %v", groups, err)
	}
	ids := slices.Repeat([]int64{groups.Items[0].Names[0].ID}, 10_000)
	if n, err := f.Decide(t.Context(), f.alice, slices.Repeat([]Decision{{Names: ids}}, 20)); err != nil || n != 1 {
		t.Fatalf("%d names changed, %v", n, err)
	}
	many := make([]int64, maxNames+1)
	for i := range many {
		many[i] = int64(i + 1)
	}
	if _, err := f.Decide(t.Context(), f.alice, []Decision{{Names: many[:maxNames]}, {Names: many[maxNames:]}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("too many names in one request: %v", err)
	}
}

func TestDeletingTheHistoryLeavesNothing(t *testing.T) {
	f := newFixture(t)
	const secret = "Der Möwenturm"
	f.upload(t, f.alice, file(secret+": Staffel 1: Ebbe", ago(5), "Kupferne Nächte", ago(3)))
	f.accept(t, f.alice)
	f.upload(t, f.bob, file(secret+": Staffel 1: Ebbe", ago(5)))
	f.accept(t, f.bob)
	// An own decision is no part of the history.
	if err := f.st.SetUserTitle(t.Context(), f.alice.UserID, media.Title{Kind: media.MediaMovie, TMDBID: 101, Name: "Zug"}, domain.StatusPlanned, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.st.ReplaceSuggestions(t.Context(), f.alice.UserID, store.SuggestedByRules, "", "", []store.Suggestion{{Kind: "movie", TMDBID: 7, Data: []byte(`{}`)}}); err != nil {
		t.Fatal(err)
	}
	count := func(who domain.Actor) string {
		t.Helper()
		var out []string
		for _, table := range []string{"imports", "import_titles", "import_rows", "watch_events", "user_suggestions"} {
			n, err := f.st.CountOwn(t.Context(), table, who.UserID)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, fmt.Sprint(n))
		}
		return strings.Join(out, " ")
	}
	bob := count(f.bob)
	if before := count(f.alice); before != "1 2 2 1 1" {
		t.Fatalf("before: %s", before)
	}
	if err := f.Delete(t.Context(), f.alice); err != nil {
		t.Fatal(err)
	}
	if after := count(f.alice); after != "0 0 0 0 0" || count(f.bob) != bob {
		t.Fatalf("after: %s, others: %s instead of %s", after, count(f.bob), bob)
	}
	if s := f.statuses(t, f.alice); len(s) != 1 || s["movie:101"] != domain.StatusPlanned {
		t.Fatalf("own list: %v", s)
	}
	if err := f.Delete(t.Context(), f.bob); err != nil {
		t.Fatal(err)
	}
	if left, err := f.st.Title(t.Context(), media.MediaSeries, 1, store.UseNone); err != nil || left != nil {
		t.Fatalf("the title still tells that somebody watched it: %+v, %v", left, err)
	}
	if text := f.logs.String(); strings.Contains(text, "wenturm") || strings.Contains(text, "Kupferne") {
		t.Fatalf("the log names titles:\n%s", text)
	}
	// Work that was running during the deletion must not bring anything back.
	if err := f.st.ReplaceSuggestions(t.Context(), f.alice.UserID, store.SuggestedByRules, "", "", []store.Suggestion{{Kind: "movie", TMDBID: 7, Data: []byte(`{}`)}}); err != nil {
		t.Fatal(err)
	}
	if after := count(f.alice); after != "0 0 0 0 0" {
		t.Fatalf("late results were stored: %s", after)
	}
	var out bytes.Buffer
	if err := f.Export(t.Context(), f.alice, &out); err != nil || strings.Count(out.String(), "\n") != 1 {
		t.Fatalf("export after deletion: %q, %v", out.String(), err)
	}
}

func TestDiscardedImportLeavesEarlierOnesAlone(t *testing.T) {
	f := newFixture(t)
	f.upload(t, f.alice, file("Der Möwenturm: Staffel 1: Ebbe", ago(5)))
	f.accept(t, f.alice)
	f.upload(t, f.alice, file("Der Möwenturm: Staffel 1: Flut", ago(4), "Copper Lake: Staffel 1: Der Steg", ago(3)))
	if err := f.Discard(t.Context(), f.alice); err != nil {
		t.Fatal(err)
	}
	if o := f.overview(t, f.alice); o.Import != nil || o.Titles != 1 || o.Counts.Lines[domain.MatchFound] != 1 {
		t.Fatalf("%+v", o)
	}
	if err := f.Apply(t.Context(), f.alice, true); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("nothing is left to accept: %v", err)
	}
}

func TestNobodyReachesAnotherHistory(t *testing.T) {
	f := newFixture(t)
	f.upload(t, f.alice, file("Glashaus", ago(5), "Der Möwenturm: Staffel 1: Ebbe", ago(5)))
	groups, err := f.Review(t.Context(), f.alice, 1, false)
	if err != nil || len(groups.Items) != 1 {
		t.Fatal(err)
	}
	id := groups.Items[0].Names[0].ID
	for _, other := range []domain.Actor{f.bob, f.admin} {
		if _, _, err := f.Search(t.Context(), other, id, ""); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("search: %v", err)
		}
		if n, _ := f.Decide(t.Context(), other, []Decision{{Names: []int64{id}}}); n != 0 {
			t.Error("somebody else decided")
		}
		if err := f.Discard(t.Context(), other); err != nil {
			t.Error(err)
		}
		if err := f.Apply(t.Context(), other, true); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("apply: %v", err)
		}
		if err := f.Delete(t.Context(), other); err != nil {
			t.Error(err)
		}
		if p, err := f.Matches(t.Context(), other, "", 1); err != nil || p.Total != 0 {
			t.Errorf("matches: %+v, %v", p, err)
		}
		var out bytes.Buffer
		if err := f.Export(t.Context(), other, &out); err != nil || strings.Contains(out.String(), "wenturm") {
			t.Errorf("export: %v", err)
		}
	}
	if o := f.overview(t, f.alice); o.Import == nil || o.Counts.Lines[domain.MatchFound] != 1 || o.Groups != 1 {
		t.Fatalf("somebody else changed the import: %+v", o)
	}
	for _, nobody := range []domain.Actor{domain.SystemActor(), domain.OperatorActor(), {}} {
		if _, err := f.Overview(t.Context(), nobody); !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("%v", err)
		}
		if err := f.Export(t.Context(), nobody, io.Discard); !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("%v", err)
		}
	}
}

func TestDecisionsOfThePersonStand(t *testing.T) {
	f := newFixture(t)
	set := func(kind string, id int64, status domain.WatchStatus) {
		t.Helper()
		if err := f.st.SetUserTitle(t.Context(), f.alice.UserID, media.Title{Kind: kind, TMDBID: id, Name: "x"}, status, nil); err != nil {
			t.Fatal(err)
		}
	}
	set(media.MediaSeries, 1, domain.StatusDropped)
	set(media.MediaMovie, 101, domain.StatusPlanned)
	set(media.MediaMovie, 109, domain.StatusPlanned)
	f.upload(t, f.alice, file("Der Möwenturm: Staffel 1: Ebbe", ago(0), "Zug, der nie hält", ago(0), "Kupferne Tage", ago(50), "Rückenwind 3", ago(9)))
	f.accept(t, f.alice)
	s := f.statuses(t, f.alice)
	if s["series:1"] != domain.StatusDropped || s["movie:101"] != domain.StatusWatched || s["movie:109"] != domain.StatusPlanned || s["movie:111"] != domain.StatusWatched {
		t.Fatalf("%v", s)
	}
	// Removed titles return only when more is watched.
	set(media.MediaMovie, 111, "")
	f.run(t, f.digest, f.alice)
	if s = f.statuses(t, f.alice); s["movie:111"] != "" {
		t.Fatalf("a removed title came back: %v", s)
	}
	if err := f.Configure(t.Context(), f.alice, false, true); err != nil {
		t.Fatal(err)
	}
	if s = f.statuses(t, f.alice); len(s) != 2 {
		t.Fatalf("switched off, derived statuses must go: %v", s)
	}
}

func TestMediaServerAddsToTheHistory(t *testing.T) {
	f := newFixture(t)
	src, _ := f.cfg.Get().Source("home")
	item := func(id, name, kind, tmdb string) media.Item {
		return media.Item{ID: "home/" + id, Name: name, Type: kind, ProviderIDs: map[string]string{"Tmdb": tmdb}, References: []media.Reference{{ID: "home", Type: media.Jellyfin, ItemID: id}}}
	}
	inventory := []media.Item{item("m", "Glashaus", media.Movie, "107"), item("s", "Copper Lake", media.Series, "2")}
	if err := f.st.SaveSourceAttempt(t.Context(), "home", src.Fingerprint(), &media.Snapshot{Items: inventory}, ""); err != nil {
		t.Fatal(err)
	}
	f.server.watched["a1"] = []media.Watched{{ItemID: "m", Date: "2024-01-02"}, {ItemID: "s", Season: 1, Number: 2}, {ItemID: "elsewhere", Date: "2024-01-02"}}

	if err := f.Link(t.Context(), f.alice, f.alice.UserID, "home", "a1"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("people cannot link themselves: %v", err)
	}
	if err := f.Link(t.Context(), f.admin, f.alice.UserID, "home", "unknown"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown account: %v", err)
	}
	if err := f.Link(t.Context(), f.admin, f.alice.UserID, "home", "a1"); err != nil {
		t.Fatal(err)
	}
	everybody := func() {
		t.Helper()
		if err := f.readServers(t.Context(), 0); err != nil {
			t.Fatal(err)
		}
	}
	everybody()
	f.run(t, f.digest, f.alice)
	if o := f.overview(t, f.alice); o.Titles != 2 || len(o.Servers) != 1 || o.Servers[0].Account != "ada" || o.Servers[0].SyncedAt.IsZero() {
		t.Fatalf("%+v", o)
	}
	if o := f.overview(t, f.bob); o.Titles != 0 || len(o.Servers) != 0 {
		t.Fatalf("bob: %+v", o)
	}
	// Marked as unwatched on the server, the event goes. A deleted file does not
	// change what somebody has seen.
	f.server.watched["a1"] = nil
	if err := f.st.SaveSourceAttempt(t.Context(), "home", src.Fingerprint(), &media.Snapshot{Items: inventory[:1]}, ""); err != nil {
		t.Fatal(err)
	}
	everybody()
	if p, err := f.Watched(t.Context(), f.alice, "", "", 1); err != nil || p.Total != 1 || p.Items[0].Title.TMDBID != 2 {
		t.Fatalf("%+v, %v", p, err)
	}
	// Deleting the history also stops the server from filling it again.
	f.server.watched["a1"] = []media.Watched{{ItemID: "m", Date: "2024-01-02"}}
	if err := f.Delete(t.Context(), f.alice); err != nil {
		t.Fatal(err)
	}
	everybody()
	if o := f.overview(t, f.alice); o.Titles != 0 || o.Jellyfin {
		t.Fatalf("after deletion: %+v", o)
	}
	if err := f.Configure(t.Context(), f.alice, true, true); err != nil {
		t.Fatal(err)
	}
	everybody()
	if o := f.overview(t, f.alice); o.Titles != 1 {
		t.Fatalf("switched on again: %+v", o)
	}
	// Another account brings another history.
	if err := f.Link(t.Context(), f.admin, f.alice.UserID, "home", "b1"); err != nil {
		t.Fatal(err)
	}
	if o := f.overview(t, f.alice); o.Titles != 0 {
		t.Fatalf("events of the previous account: %+v", o)
	}
}

func TestExportIsSafeForSpreadsheets(t *testing.T) {
	for text, want := range map[string]string{"=1+1": "'=1+1", "@home": "'@home", "-5 Grad": "'-5 Grad", "+1": "'+1", "Quiet": "Quiet", "": ""} {
		if got := harmless(text); got != want {
			t.Errorf("%q became %q", text, got)
		}
	}
}

// A file with numbers of TMDB leaves nothing to be recognized, also if names are the same.
// What somebody exports here can be taken over by another account.
func TestTitlesTheFileNamesAreNotLookedFor(t *testing.T) {
	f := newFixture(t)
	entry := func(day int, kind, what string) string {
		return fmt.Sprintf(`{"id":%d,"watched_at":"2025-02-%02dT12:00:00.000Z","action":"watch","type":%q,%s}`, day, day, kind, what)
	}
	show := func(id, number int, title string) string {
		return fmt.Sprintf(`"show":{"title":"The Canal Office","year":2005,"ids":{"tmdb":%d}},"episode":{"season":1,"number":%d,"title":%q}`, id, number, title)
	}
	text := "[" + strings.Join([]string{entry(1, "episode", show(3, 2, "Stocktaking")), entry(2, "episode", show(4, 2, "")), entry(3, "movie", `"movie":{"title":"Quiet","year":2014,"ids":{"tmdb":105}}`),
		entry(4, "movie", `"movie":{"title":"Quiet","year":2016,"ids":{"tmdb":106}}`), entry(5, "movie", `"movie":{"title":"Copper Days","ids":{"tmdb":null}}`)}, ",") + "]"
	if u := f.upload(t, f.alice, text); u.Added != 5 {
		t.Fatalf("%+v", u)
	}
	if o := f.overview(t, f.alice); o.Import.Source != "trakt" || o.Counts.Titles[domain.MatchFound] != 5 || o.Groups != 0 || o.Counts.Unknown != 0 {
		t.Fatalf("%+v", o)
	}
	f.accept(t, f.alice)
	if _, err := f.Import(t.Context(), f.alice, []byte(text), importers.Options{}); !errors.Is(err, ErrNothingNew) {
		t.Fatalf("the same file: %v", err)
	}
	var out bytes.Buffer
	if err := f.Export(t.Context(), f.alice, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"series/3", "series/4", "movie/105", "movie/106", "movie/109"} {
		if !strings.Contains(out.String(), want+"\n") {
			t.Errorf("%s is missing: %s", want, out.String())
		}
	}
	var ask *table.ColumnsError
	if _, err := f.Import(t.Context(), f.bob, out.Bytes(), importers.Options{}); !errors.As(err, &ask) || len(ask.Guess) != 5 {
		t.Fatalf("%v", err)
	}
	if _, err := f.Import(t.Context(), f.bob, out.Bytes(), importers.Options{Columns: ask.Guess, From: "elsewhere"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("%v", err)
	}
	if _, err := f.Import(t.Context(), f.bob, out.Bytes(), importers.Options{Columns: ask.Guess, From: "table"}); err != nil {
		t.Fatal(err)
	}
	f.run(t, f.match, f.bob)
	f.accept(t, f.bob)
	var again bytes.Buffer
	if err := f.Export(t.Context(), f.bob, &again); err != nil {
		t.Fatal(err)
	}
	if strings.ReplaceAll(again.String(), ",table,", ",trakt,") != out.String() {
		t.Errorf("%s\nbecame\n%s", out.String(), again.String())
	}
}
