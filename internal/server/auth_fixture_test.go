package server

import (
	"context"
	"net/http"
	"testing"

	"github.com/daknoblo/MediaManager/internal/audit"
	"github.com/daknoblo/MediaManager/internal/auth"
)

const testAdmin = "admin@example.com"

// fixedIdentity stands in for a verified Access token.
type fixedIdentity string

func (f fixedIdentity) Authenticate(*http.Request) (auth.Identity, error) {
	return auth.Identity{Email: string(f)}, nil
}

func testAccess(t *testing.T, s *Server, authenticator auth.Authenticator) *Access {
	t.Helper()
	log := audit.New(s.store, s.log)
	accounts := auth.NewAccounts(s.store, log)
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
