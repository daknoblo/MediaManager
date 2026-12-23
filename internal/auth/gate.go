package auth

import (
	"context"
	"errors"
	"net"
	"net/http"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/store"
)

// SessionCookie holds an emergency session.
const SessionCookie = "mm_session"

var (
	// ErrNotConfigured means only the setup page can be shown.
	ErrNotConfigured = errors.New("auth: sign-in is not configured")
	// ErrHost means the request used an unexpected Host header.
	ErrHost = errors.New("auth: unexpected host")
)

// Session is the outcome of authenticating one request.
type Session struct {
	User domain.User
	// Emergency marks a session opened with a login link.
	Emergency bool
}

// Gate authenticates requests.
type Gate struct {
	// Authenticator is nil while the configuration is incomplete.
	Authenticator Authenticator
	Accounts      *Accounts
	Hosts         Hosts
	Mode          string
	Problems      []string
}

// ViaCloudflare reports whether a request came through Cloudflare. Emergency
// sign-in only works on the direct port.
func ViaCloudflare(r *http.Request) bool {
	for _, header := range []string{"Cf-Ray", "Cf-Connecting-Ip", "Cf-Visitor", AccessHeader} {
		if r.Header.Get(header) != "" {
			return true
		}
	}
	return false
}

// Identify returns the account behind a request. A verified Access token proves
// the request passed Cloudflare; every other way in additionally requires an
// expected Host header.
func (g *Gate) Identify(r *http.Request) (Session, error) {
	if token := sessionToken(r); token != "" && !ViaCloudflare(r) {
		if !g.Hosts.Allowed(r.Host) {
			return Session{}, ErrHost
		}
		user, err := g.Accounts.SessionUser(r.Context(), token, ClientAddr(r))
		if err == nil {
			return Session{User: user, Emergency: true}, nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return Session{}, err
		}
	}
	if g.Authenticator == nil {
		return Session{}, ErrNotConfigured
	}
	if g.Mode == ModeDev && !g.Hosts.Allowed(r.Host) {
		return Session{}, ErrHost
	}
	identity, err := g.Authenticator.Authenticate(r)
	if err != nil {
		if errors.Is(err, ErrNoCredentials) && !g.Hosts.Allowed(r.Host) {
			return Session{}, ErrHost
		}
		return Session{}, err
	}
	user, err := g.Accounts.SignIn(r.Context(), identity)
	if err != nil {
		return Session{}, err
	}
	return Session{User: user}, nil
}

// ClientAddr is the network address a request came from, without the port.
func ClientAddr(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func sessionToken(r *http.Request) string {
	c, err := r.Cookie(SessionCookie)
	if err != nil {
		return ""
	}
	return c.Value
}

type actorKey struct{}

// WithActor attaches the authenticated actor to a request context.
func WithActor(ctx context.Context, a domain.Actor) context.Context {
	return context.WithValue(ctx, actorKey{}, a)
}

// ActorFrom returns the authenticated actor, or an actor without any rights.
func ActorFrom(ctx context.Context) domain.Actor {
	a, _ := ctx.Value(actorKey{}).(domain.Actor)
	return a
}
