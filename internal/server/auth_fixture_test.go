package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/ai"
	"github.com/daknoblo/MediaManager/internal/audit"
	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/chain"
	"github.com/daknoblo/MediaManager/internal/clearing"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/disk"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/foundry"
	"github.com/daknoblo/MediaManager/internal/history"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/planning"
	"github.com/daknoblo/MediaManager/internal/reset"
	"github.com/daknoblo/MediaManager/internal/sorting"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/tasks"
	"github.com/daknoblo/MediaManager/internal/titles"
	"github.com/daknoblo/MediaManager/internal/usage"
	"github.com/daknoblo/MediaManager/internal/wishes"
)

// testAhead moves the clock of the intake, which waits until nothing changes any more.
var testAhead atomic.Int64

// Handlers reach storage only through services, so tests keep their own handle.
var testStores sync.Map

func testStore(s *Server) *store.Store {
	st, _ := testStores.Load(s)
	return st.(*store.Store)
}

// useStore connects the services of s to st.
func useStore(s *Server, st *store.Store) {
	testStores.Store(s, st)
	services := testServices(s.cfg, st, s.log)
	s.library, s.resets, s.planning, s.tasks = services.Library, services.Resets, services.Planning, services.Tasks
	s.history, s.wishes, s.files = services.History, services.Wishes, services.Files
	s.acquire, s.sorting, s.changes, s.clearing = services.Acquisition, services.Sorting, services.Changes, services.Clearing
	s.chain, s.usage = services.Chain, services.Usage
	s.finder = s.newFinder()
	s.ai = ai.New(s.cfg, foundry.Identity{}, s.log)
}

func testServices(cfg *config.Manager, st *store.Store, log *slog.Logger) Services {
	model, queue := titles.New(cfg, st, log), tasks.New(st, cfg.Gate(), log)
	lib := library.New(cfg, st, model, log)
	plan := planning.New(cfg, st, model, lib, queue, log)
	root := filepath.Join(filepath.Dir(cfg.Path()), "media")
	if err := os.MkdirAll(root, 0o755); err != nil {
		panic(err)
	}
	reader := disk.New(root)
	reader.Retries = nil
	files := inventory.New(cfg, st, reader, testProbe{}, model, lib, ai.New(cfg, foundry.Identity{}, log), queue, log, nil)
	lib.WithFiles(files)
	wish := wishes.New(st, plan, lib, log)
	effects := fileops.New(cfg)
	changes := fileops.NewFiles(effects, st, root, queue, audit.New(st, log), log)
	acquire := acquisition.New(cfg, st, effects, model, lib, files, wish, queue, log).WithMedia(changes)
	sorter := sorting.New(sorting.Parts{Config: cfg, Store: st, Disk: reader, Files: files, Changes: changes, Effects: effects, Titles: model, Downloads: acquire, AI: ai.New(cfg, foundry.Identity{}, log), Queue: queue, Log: log, Now: func() time.Time { return time.Now().Add(time.Duration(testAhead.Load())) }})
	files.WithAlternatives(acquire.Alternatives)
	return Services{Files: files, Usage: usage.New(st, files, changes, reader, queue, log), Acquisition: acquire, Sorting: sorter, Changes: changes, Library: lib,
		Clearing: clearing.New(clearing.Parts{Config: cfg, Store: st, Disk: reader, Files: files, Library: lib, Changes: changes, Acquisition: acquire, Sorting: sorter, Log: log}),
		Chain:    chain.New(chain.Parts{Acquisition: acquire, Sorting: sorter, Files: files, Library: lib, Titles: model, Wishes: wish, Changes: changes}),
		Resets:   reset.New(cfg, st), Planning: plan, Tasks: queue,
		History: history.New(cfg, st, model, lib, queue, log, plan.RefreshSuggestions), Wishes: wish}
}

// knownTitle stores current details, so that no request to TMDB is needed.
type fixedAnswers map[string]string

func (a fixedAnswers) RoundTrip(r *http.Request) (*http.Response, error) {
	status, body := http.StatusOK, a[strings.TrimPrefix(r.URL.Path, "/3")]
	if body == "" {
		status = http.StatusNotFound
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// fakeTMDB answers requests by path; everything else is not found.
func fakeTMDB(t *testing.T, answers map[string]string) {
	t.Helper()
	old := http.DefaultTransport
	http.DefaultTransport = fixedAnswers(answers)
	t.Cleanup(func() { http.DefaultTransport = old })
}

func knownTitle(t *testing.T, s *Server, title media.Title) {
	t.Helper()
	settings := s.cfg.Get()
	title.Language, title.Region = settings.TMDB.Language, settings.TMDB.Region
	title.FetchedAt, title.ExpiresAt = time.Now(), time.Now().Add(time.Hour)
	if err := testStore(s).SaveTitle(t.Context(), title); err != nil {
		t.Fatal(err)
	}
}

const testAdmin = "admin@example.com"

// fixedIdentity stands in for a verified Access token.
type fixedIdentity string

func (f fixedIdentity) Authenticate(*http.Request) (auth.Identity, error) {
	return auth.Identity{Email: string(f)}, nil
}

func testAccess(t *testing.T, s *Server, authenticator auth.Authenticator) *Access {
	t.Helper()
	log := audit.New(testStore(s), s.log)
	accounts := auth.NewAccounts(testStore(s), log)
	if err := accounts.EnsureAdmin(context.Background(), testAdmin); err != nil {
		t.Fatal(err)
	}
	return &Access{Audit: log, Gate: &auth.Gate{
		Authenticator: authenticator, Accounts: accounts, Mode: auth.ModeAccess, Hosts: auth.NewHosts(nil, false),
	}}
}

// testHandler serves requests as the administrator.
func testHandler(t *testing.T, s *Server) http.Handler {
	t.Helper()
	if s.access == nil {
		s.WithAccess(testAccess(t, s, fixedIdentity(testAdmin)))
	}
	return s.Handler()
}
