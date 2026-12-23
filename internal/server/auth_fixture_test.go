package server

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/audit"
	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/reset"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/titles"
)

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
	s.library, s.resets = services.Library, services.Resets
}

func testServices(cfg *config.Manager, st *store.Store, log *slog.Logger) Services {
	return Services{Library: library.New(cfg, st, titles.New(cfg, st, log), log), Resets: reset.New(cfg, st)}
}

// knownTitle stores current details, so that no request to TMDB is needed.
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
