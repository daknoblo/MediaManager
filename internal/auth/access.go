package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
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
	return newAccess(issuer, audience, keyRefetchInterval)
}

// keyRefetchInterval bounds how often forged key IDs can trigger a request to
// Cloudflare. New keys are announced days before old ones expire.
const keyRefetchInterval = 30 * time.Second

func newAccess(issuer, audience string, refetch time.Duration) Authenticator {
	issuer = strings.TrimSuffix(issuer, "/")
	ctx := oidc.ClientContext(context.Background(), &http.Client{
		Timeout: 10 * time.Second, Transport: &throttle{interval: refetch},
	})
	keys := oidc.NewRemoteKeySet(ctx, issuer+"/cdn-cgi/access/certs")
	return &accessAuthenticator{verifier: oidc.NewVerifier(issuer, keys, &oidc.Config{
		ClientID:             audience,
		SupportedSigningAlgs: []string{oidc.RS256},
	})}
}

// keyRetryInterval is the pause after a failed key request.
const keyRetryInterval = 3 * time.Second

var errKeysUnavailable = errors.New("auth: signing keys are temporarily unavailable")

// throttle repeats the last usable answer until interval has passed and pauses
// after failures. It serves the single certificate URL.
type throttle struct {
	interval time.Duration

	mu      sync.Mutex
	fetched time.Time
	failed  time.Time
	header  http.Header
	body    []byte
}

func (t *throttle) RoundTrip(r *http.Request) (*http.Response, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.body == nil || time.Since(t.fetched) >= t.interval {
		if time.Since(t.failed) < keyRetryInterval {
			return nil, errKeysUnavailable
		}
		header, body, err := fetchKeys(r)
		if err != nil {
			t.failed = time.Now()
			return nil, err
		}
		t.fetched, t.header, t.body = time.Now(), header, body
	}
	return &http.Response{
		Status: "200 OK", StatusCode: http.StatusOK, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: t.header.Clone(), Body: io.NopCloser(bytes.NewReader(t.body)), ContentLength: int64(len(t.body)), Request: r,
	}, nil
}

func fetchKeys(r *http.Request) (http.Header, []byte, error) {
	resp, err := http.DefaultTransport.RoundTrip(r)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, nil, err
	}
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &set) != nil || len(set.Keys) == 0 {
		return nil, nil, fmt.Errorf("auth: no signing keys at %s (status %d)", r.URL.Host, resp.StatusCode)
	}
	return resp.Header, body, nil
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
