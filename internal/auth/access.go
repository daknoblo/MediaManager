package auth

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
)

// AccessHeader carries the signed token Cloudflare Access adds to every request.
// The plain e-mail header next to it is never read: anyone inside the network
// could set it.
const AccessHeader = "Cf-Access-Jwt-Assertion"

var (
	// ErrNoCredentials means the request carries no sign-in at all.
	ErrNoCredentials = errors.New("auth: no credentials")
	// ErrInvalidToken means the token failed verification.
	ErrInvalidToken = errors.New("auth: invalid token")
)

// ServiceTokenError rejects a Cloudflare service token. Machines have no
// account and must not use the web interface.
type ServiceTokenError struct{ ClientID string }

func (e *ServiceTokenError) Error() string {
	return "auth: service tokens have no access to the web interface"
}

// Identity is a verified person.
type Identity struct {
	Email string
}

// Authenticator verifies who sent a request.
type Authenticator interface {
	Authenticate(r *http.Request) (Identity, error)
}

type accessAuthenticator struct {
	verifier *oidc.IDTokenVerifier
}

// NewAccess verifies Cloudflare Access tokens of one application. The signing
// keys come from the team's certificate endpoint and are fetched again when a
// token names an unknown key, which covers rotation.
func NewAccess(issuer, audience string) Authenticator {
	issuer = strings.TrimSuffix(issuer, "/")
	ctx := oidc.ClientContext(context.Background(), &http.Client{Timeout: 10 * time.Second})
	keys := oidc.NewRemoteKeySet(ctx, issuer+"/cdn-cgi/access/certs")
	return &accessAuthenticator{verifier: oidc.NewVerifier(issuer, keys, &oidc.Config{
		ClientID:             audience,
		SupportedSigningAlgs: []string{oidc.RS256},
	})}
}

func (a *accessAuthenticator) Authenticate(r *http.Request) (Identity, error) {
	raw := strings.TrimSpace(r.Header.Get(AccessHeader))
	if raw == "" {
		return Identity{}, ErrNoCredentials
	}
	// Verifies the signature, issuer, audience, expiry and not-before.
	token, err := a.verifier.Verify(r.Context(), raw)
	if err != nil {
		return Identity{}, fmt.Errorf("%w: %v", ErrInvalidToken, err)
	}
	var claims struct {
		Email      string `json:"email"`
		CommonName string `json:"common_name"`
	}
	if err := token.Claims(&claims); err != nil {
		return Identity{}, fmt.Errorf("%w: %v", ErrInvalidToken, err)
	}
	if claims.CommonName != "" || claims.Email == "" || token.Subject == "" {
		return Identity{}, &ServiceTokenError{ClientID: claims.CommonName}
	}
	email, err := NormalizeEmail(claims.Email)
	if err != nil {
		return Identity{}, fmt.Errorf("%w: %v", ErrInvalidToken, err)
	}
	return Identity{Email: email}, nil
}

type devAuthenticator struct{ email string }

// NewDev signs every loopback request in as one test account.
func NewDev(email string) Authenticator { return devAuthenticator{email} }

func (d devAuthenticator) Authenticate(r *http.Request) (Identity, error) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	// A tunnel on the same machine also connects from the loopback address.
	if err != nil || !isLoopback(host) || ViaCloudflare(r) {
		return Identity{}, ErrNoCredentials
	}
	return Identity{Email: d.email}, nil
}
