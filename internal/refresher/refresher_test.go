package refresher

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/daknoblo/MediaManager/internal/activity"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/logbuf"
	"github.com/daknoblo/MediaManager/internal/maintenance"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/reset"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/store/storetest"
	"github.com/daknoblo/MediaManager/internal/tasks"
	"github.com/daknoblo/MediaManager/internal/titles"
)

type fixture struct {
	*Refresher
	tracker *activity.Tracker
	queue   *tasks.Queue
	db      *sql.DB
	logs    *logbuf.Buffer
	stdout  *bytes.Buffer

	mu     sync.Mutex
	paths  []string
	answer func(r *http.Request) (int, string)
}

func (f *fixture) requested() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.paths)
}

func (f *fixture) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.paths = append(f.paths, strings.TrimPrefix(r.URL.Path, "/3"))
	f.mu.Unlock()
	status, body := f.answer(r)
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// movieAnswer echoes a movie with the requested ID.
func movieAnswer(r *http.Request) (int, string) {
	id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	return http.StatusOK, `{"id":` + id + `,"title":"Renewed","release_date":"2001-01-01"}`
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	cfg, err := config.Load(storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	settings := cfg.Get()
	settings.TMDB = config.TMDBSettings{APIKey: "secret-key", Language: "de-DE", Region: "DE"}
	settings.Scan.TMDBRateLimitRPS = 50
	settings.Cache.RefreshPercent = 100
	if err := cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	f := &fixture{tracker: activity.New(), db: db, logs: logbuf.New(20), stdout: &bytes.Buffer{}, answer: movieAnswer}
	log := slog.New(logbuf.NewHandler(slog.NewTextHandler(f.stdout, nil), f.logs))
	f.queue = tasks.New(st, cfg.Gate(), log)
	f.Refresher = New(cfg, st, titles.New(cfg, st, log), f.queue, log, f.tracker)
	old := http.DefaultTransport
	http.DefaultTransport = f
	t.Cleanup(func() { http.DefaultTransport = old })
	return f
}

func (f *fixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := f.db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

// movie stores a title of the inventory whose details expired some hours ago.
func (f *fixture) movie(t *testing.T, id int64, name string, expiredHours int) {
	t.Helper()
	at := time.Now().Add(-time.Duration(expiredHours) * time.Hour)
	if err := f.store.SaveTitle(t.Context(), media.Title{Kind: media.MediaMovie, TMDBID: id, Name: name, Language: "de-DE", Region: "DE",
		FetchedAt: at.Add(-time.Hour), ExpiresAt: at}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Title(t.Context(), media.MediaMovie, id, store.UseInventory); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) state() activity.State { return f.tracker.Snapshot()[1] }

func TestRefreshRenewsOnlyOutdatedTitlesLongestOverdueFirst(t *testing.T) {
	f := newFixture(t)
	f.movie(t, 1, "One", 5)
	f.movie(t, 2, "Two", 50)
	f.movie(t, 3, "Fresh", -50)
	if err := f.refresh(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if got := f.requested(); !slices.Equal(got, []string{"/movie/2", "/movie/1"}) {
		t.Fatalf("requested %v", got)
	}
	if s := f.state(); s.Status != activity.Completed || s.Done != 2 || s.Total != 2 {
		t.Fatalf("activity %+v", s)
	}
	if err := f.refresh(t.Context(), false); err != nil || len(f.requested()) != 2 {
		t.Fatalf("renewed titles are due again: %v, %v", f.requested(), err)
	}
	// Someone who asks for it gets everything renewed.
	if err := f.refresh(t.Context(), true); err != nil || len(f.requested()) != 5 {
		t.Fatalf("manual run: %v, %v", f.requested(), err)
	}
	if got, err := f.store.Title(t.Context(), media.MediaMovie, 1, store.UseNone); err != nil || got.Name != "Renewed" {
		t.Fatalf("%+v, %v", got, err)
	}
}

func TestFailuresAreExplainedAndDoNotBlockOthers(t *testing.T) {
	f := newFixture(t)
	settings := f.cfg.Get()
	settings.Cache.RefreshPercent = 50 // one of two per run
	if err := f.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	f.movie(t, 1, "Broken", 50)
	f.movie(t, 2, "Fine", 5)
	f.answer = func(r *http.Request) (int, string) {
		if strings.HasSuffix(r.URL.Path, "/1") {
			return http.StatusServiceUnavailable, ""
		}
		return movieAnswer(r)
	}
	for range 3 {
		if err := f.refresh(t.Context(), false); err != nil {
			t.Fatal(err)
		}
		if s := f.state(); len(f.requested()) == 1 && (s.Status != activity.Partial || s.Failures != 1 || len(s.Diagnostics) != 1 ||
			s.Diagnostics[0].Current != "Broken" || s.Diagnostics[0].Query != "/movie/1") {
			t.Fatalf("failure without a reason: %+v", s)
		}
	}
	if got := f.requested(); !slices.Equal(got, []string{"/movie/1", "/movie/2"}) {
		t.Fatalf("requested %v", got)
	}
	if got, err := f.store.Title(t.Context(), media.MediaMovie, 1, store.UseNone); err != nil || got.Name != "Broken" {
		t.Fatalf("the failure lost stored data: %+v, %v", got, err)
	}
	if strings.Contains(f.stdout.String(), "secret-key") {
		t.Fatal("the key was logged")
	}
}

// What a single person follows appears neither in logs nor in the progress view.
func TestPersonalTitlesAreNeverNamed(t *testing.T) {
	f := newFixture(t)
	f.movie(t, 4711, "Private taste", 5)
	user, err := f.store.CreateUser(t.Context(), "user@example.com", domain.UserChange{})
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE titles SET used_at = NULL`)
	f.exec(t, `INSERT INTO user_titles(user_id, title_id, status, updated_at) SELECT ?, id, 'planned', '' FROM titles`, user)
	f.answer = func(*http.Request) (int, string) { return http.StatusInternalServerError, "" }
	if err := f.refresh(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if len(f.requested()) != 1 {
		t.Fatalf("the title was not refreshed: %v", f.requested())
	}
	if s := f.state(); s.Total != 0 || s.Done != 0 || s.Failures != 0 {
		t.Fatalf("the progress view counts personal titles: %+v", s)
	}
	var shown strings.Builder
	shown.WriteString(f.stdout.String())
	for _, d := range f.state().Diagnostics {
		shown.WriteString(d.Current + d.Query + d.Subject)
	}
	if text := shown.String(); strings.Contains(text, "4711") || strings.Contains(text, "Private taste") {
		t.Fatalf("a personal title was named: %s", text)
	}
}

func TestRefreshStopsWhenTMDBAsksForAPause(t *testing.T) {
	f := newFixture(t)
	f.movie(t, 1, "One", 5)
	f.movie(t, 2, "Two", 6)
	f.answer = func(*http.Request) (int, string) { return http.StatusTooManyRequests, "" }
	ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
	defer cancel()
	if err := f.refresh(ctx, false); err != nil {
		t.Fatal(err)
	}
	for _, path := range f.requested() {
		if path != "/movie/2" {
			t.Fatalf("went on after the refusal: %v", f.requested())
		}
	}
	due, err := f.titles.Due(t.Context(), usedSince(f.cfg.Get().Cache), 10, false)
	if err != nil || len(due) != 2 {
		t.Fatalf("titles are no longer due: %v, %v", due, err)
	}
}

func TestWaitingEmptyAndCancelled(t *testing.T) {
	f := newFixture(t)
	if err := f.refresh(t.Context(), false); err != nil || f.state().Status != activity.Completed || f.state().Total != 0 {
		t.Fatalf("nothing to do: %+v, %v", f.state(), err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := f.refresh(ctx, false); err == nil || f.state().Status != activity.Cancelled {
		t.Fatalf("cancelled: %+v, %v", f.state(), err)
	}
	settings := f.cfg.Get()
	settings.TMDB.APIKey = ""
	if err := f.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	if err := f.refresh(t.Context(), false); err != nil || f.state().Status != activity.Waiting {
		t.Fatalf("without a key: %+v, %v", f.state(), err)
	}
	if err := f.Trigger(t.Context()); err == nil || f.Busy(t.Context()) {
		t.Fatal("manual work accepted without a key")
	}
}

func TestCleanupKeepsWhatSomebodyNeeds(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	for id, name := range map[int64]string{1: "Unused", 2: "Recently used", 3: "Shared collection", 4: "On a list"} {
		f.movie(t, id, name, 24*50)
	}
	old := time.Now().AddDate(0, 0, -40).UTC()
	f.exec(t, `UPDATE titles SET used_at = ? WHERE tmdb_id <> 2`, old.Format("2006-01-02T15:04:05.000Z"))
	if err := f.store.MutateVirtual(ctx, media.VirtualEntry{Type: media.Movie, TMDBID: 3, Title: "Shared collection"}, false); err != nil {
		t.Fatal(err)
	}
	user, err := f.store.CreateUser(ctx, "user@example.com", domain.UserChange{})
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO user_titles(user_id, title_id, status, updated_at) SELECT ?, id, 'planned', '' FROM titles WHERE tmdb_id = 4`, user)
	for _, key := range []string{"/search/old", "/search/recent"} {
		if err := f.store.TMDBCachePut(ctx, key, []byte(`{}`), time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	f.exec(t, `UPDATE tmdb_cache SET last_used_at = ? WHERE cache_key = '/search/old'`, old.Format(time.RFC3339Nano))

	settings := f.cfg.Get()
	settings.Cache.CleanupEnabled = false
	if err := f.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	if err := f.cleanup(ctx); err != nil || f.state().Status != activity.Idle {
		t.Fatal("disabled cleanup did something")
	}
	settings.Cache.CleanupEnabled = true
	if err := f.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	if err := f.cleanup(ctx); err != nil || f.state().Status != activity.Completed || f.state().Phase != activity.Cleanup {
		t.Fatalf("%+v, %v", f.state(), err)
	}
	for id, kept := range map[int64]bool{1: false, 2: true, 3: true, 4: true} {
		if got, err := f.store.Title(ctx, media.MediaMovie, id, store.UseNone); err != nil || (got != nil) != kept {
			t.Errorf("title %d kept: %v, want %v (%v)", id, got != nil, kept, err)
		}
	}
	if n, err := f.store.TMDBCacheCount(ctx); err != nil || n != 1 {
		t.Errorf("%d lists left, %v", n, err)
	}
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.cleanup(context.Background()); err == nil || f.state().Status != activity.Failed {
		t.Fatal("a storage failure was reported as success")
	}
}

func TestManualRefreshRunsOnceAsATask(t *testing.T) {
	f := newFixture(t)
	settings := f.cfg.Get()
	settings.Cache.RefreshEnabled = false
	if err := f.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	f.movie(t, 1, "One", 5)
	entered, release := make(chan struct{}), make(chan struct{})
	f.answer = func(r *http.Request) (int, string) {
		close(entered)
		select {
		case <-release:
		case <-r.Context().Done():
		}
		return movieAnswer(r)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); f.queue.Run(ctx) }()
	defer func() { cancel(); <-done }()
	if err := f.Trigger(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the manual run never started")
	}
	if err := f.Trigger(ctx); !errors.Is(err, maintenance.ErrBusy) {
		t.Fatalf("second manual start: %v", err)
	}
	if err := reset.New(f.cfg, f.store).Apply(ctx, store.ResetMetadata, f.cfg.Gate().Token(), nil); !errors.Is(err, maintenance.ErrBusy) {
		t.Fatalf("reset during a refresh: %v", err)
	}
	close(release)
	for deadline := time.Now().Add(5 * time.Second); f.Busy(ctx) && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	recent, err := f.queue.Recent(ctx, 1)
	if err != nil || len(recent) != 1 || recent[0].State != domain.TaskDone || recent[0].Type != TaskRefresh {
		t.Fatalf("%+v, %v", recent, err)
	}
}

func TestNextCleanupUsesLocalCalendarAcrossDST(t *testing.T) {
	location, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		now  time.Time
		want time.Time
	}{
		{"before daily cleanup", time.Date(2026, 2, 12, 2, 0, 0, 0, location), time.Date(2026, 2, 12, 3, 0, 0, 0, location)},
		{"exact deadline goes to next day", time.Date(2026, 2, 12, 3, 0, 0, 0, location), time.Date(2026, 2, 13, 3, 0, 0, 0, location)},
		{"spring forward", time.Date(2026, 3, 28, 4, 0, 0, 0, location), time.Date(2026, 3, 29, 3, 0, 0, 0, location)},
		{"fall back", time.Date(2026, 10, 24, 4, 0, 0, 0, location), time.Date(2026, 10, 25, 3, 0, 0, 0, location)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := nextCleanup(tc.now); !got.Equal(tc.want) {
				t.Fatalf("next cleanup = %v, want %v", got, tc.want)
			}
		})
	}
}
