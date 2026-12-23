package auth

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const testAudience = "0123456789abcdef"

// team imitates the certificate endpoint of a Cloudflare Access team.
type team struct {
	*httptest.Server
	mu      sync.Mutex
	broken  bool
	keys    map[string]*rsa.PrivateKey
	fetches int
}

func newTeam(t *testing.T) *team {
	t.Helper()
	tm := &team{keys: map[string]*rsa.PrivateKey{}}
	tm.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/cdn-cgi/access/certs" {
			http.NotFound(w, r)
			return
		}
		tm.mu.Lock()
		defer tm.mu.Unlock()
		tm.fetches++
		if tm.broken {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		var set struct {
			Keys []map[string]string `json:"keys"`
		}
		for kid, key := range tm.keys {
			set.Keys = append(set.Keys, map[string]string{
				"kid": kid, "kty": "RSA", "alg": "RS256", "use": "sig",
				"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
				"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
			})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(set)
	}))
	t.Cleanup(tm.Close)
	return tm
}

func newKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func (tm *team) setKeys(keys map[string]*rsa.PrivateKey) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	tm.keys = keys
}

func segment(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(data)
}

func sign(t *testing.T, key *rsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	payload := segment(t, map[string]string{"alg": "RS256", "kid": kid, "typ": "JWT"}) + "." + segment(t, claims)
	sum := sha256.Sum256([]byte(payload))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return payload + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func (tm *team) claims(change map[string]any) map[string]any {
	now := time.Now()
	c := map[string]any{
		"iss": tm.URL, "aud": []string{testAudience}, "sub": "subject-1", "type": "app",
		"email": "Person@Example.com",
		"iat":   now.Unix(), "nbf": now.Unix(), "exp": now.Add(time.Hour).Unix(),
	}
	for k, v := range change {
		if v == nil {
			delete(c, k)
		} else {
			c[k] = v
		}
	}
	return c
}

func requestWith(token string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "https://media.example.com/", nil)
	if token != "" {
		r.Header.Set(AccessHeader, token)
	}
	return r
}

func TestAccessAcceptsOnlyTokensOfThisApplication(t *testing.T) {
	tm := newTeam(t)
	key := newKey(t)
	tm.setKeys(map[string]*rsa.PrivateKey{"k1": key})
	access := NewAccess(tm.URL, testAudience)
	now := time.Now()

	id, err := access.Authenticate(requestWith(sign(t, key, "k1", tm.claims(nil))))
	if err != nil || id.Email != "person@example.com" {
		t.Fatalf("valid token: %+v, %v", id, err)
	}

	valid := sign(t, key, "k1", tm.claims(nil))
	parts := strings.Split(valid, ".")
	unsigned := segment(t, map[string]string{"alg": "none", "typ": "JWT"}) + "." + parts[1] + "."
	forged := parts[0] + "." + segment(t, tm.claims(map[string]any{"email": "admin@example.com"})) + "." + parts[2]

	for name, token := range map[string]string{
		"foreign key":    sign(t, newKey(t), "k1", tm.claims(nil)),
		"unknown key id": sign(t, newKey(t), "other", tm.claims(nil)),
		"other team":     sign(t, key, "k1", tm.claims(map[string]any{"iss": "https://other.cloudflareaccess.com"})),
		"other app":      sign(t, key, "k1", tm.claims(map[string]any{"aud": []string{"another-application"}})),
		"no audience":    sign(t, key, "k1", tm.claims(map[string]any{"aud": nil})),
		"expired":        sign(t, key, "k1", tm.claims(map[string]any{"exp": now.Add(-time.Minute).Unix()})),
		"no expiry":      sign(t, key, "k1", tm.claims(map[string]any{"exp": nil})),
		"not yet valid":  sign(t, key, "k1", tm.claims(map[string]any{"nbf": now.Add(time.Hour).Unix()})),
		"unusable email": sign(t, key, "k1", tm.claims(map[string]any{"email": "not an address"})),
		"alg none":       unsigned,
		"changed claims": forged,
		"garbage":        "garbage",
	} {
		t.Run(name, func(t *testing.T) {
			if id, err := access.Authenticate(requestWith(token)); !errors.Is(err, ErrInvalidToken) {
				t.Fatalf("got %+v, %v", id, err)
			}
		})
	}
}

func TestAccessFollowsKeyRotation(t *testing.T) {
	tm := newTeam(t)
	first, second := newKey(t), newKey(t)
	tm.setKeys(map[string]*rsa.PrivateKey{"k1": first})
	access := newAccess(tm.URL, testAudience, 0)
	for range 3 {
		if _, err := access.Authenticate(requestWith(sign(t, first, "k1", tm.claims(nil)))); err != nil {
			t.Fatal(err)
		}
	}
	if tm.fetches != 1 {
		t.Fatalf("keys were fetched %d times for known tokens", tm.fetches)
	}
	tm.setKeys(map[string]*rsa.PrivateKey{"k2": second})
	if _, err := access.Authenticate(requestWith(sign(t, second, "k2", tm.claims(nil)))); err != nil {
		t.Fatalf("token signed with the new key: %v", err)
	}
	// The key set answers waiting requests just before it replaces its cache.
	withdrawn := sign(t, first, "k1", tm.claims(nil))
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		_, err := access.Authenticate(requestWith(withdrawn))
		if errors.Is(err, ErrInvalidToken) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("token signed with the withdrawn key: %v", err)
		}
	}
}

func TestForgedKeyIDsDoNotFloodCloudflare(t *testing.T) {
	tm := newTeam(t)
	key := newKey(t)
	tm.setKeys(map[string]*rsa.PrivateKey{"k1": key})
	access := NewAccess(tm.URL, testAudience)
	forged := newKey(t)
	for range 20 {
		if _, err := access.Authenticate(requestWith(sign(t, forged, "invented", tm.claims(nil)))); !errors.Is(err, ErrInvalidToken) {
			t.Fatal(err)
		}
	}
	if _, err := access.Authenticate(requestWith(sign(t, key, "k1", tm.claims(nil)))); err != nil {
		t.Fatal(err)
	}
	if tm.fetches != 1 {
		t.Fatalf("20 forged tokens caused %d key requests", tm.fetches)
	}

	// An unusable answer is neither kept nor asked for again at once.
	tm.broken = true
	tm.fetches = 0
	access = NewAccess(tm.URL, testAudience)
	for range 20 {
		if _, err := access.Authenticate(requestWith(sign(t, key, "k1", tm.claims(nil)))); !errors.Is(err, ErrInvalidToken) {
			t.Fatal(err)
		}
	}
	if tm.fetches != 1 {
		t.Fatalf("an unusable answer was requested %d times", tm.fetches)
	}
}

func TestAccessRejectsServiceTokens(t *testing.T) {
	tm := newTeam(t)
	key := newKey(t)
	tm.setKeys(map[string]*rsa.PrivateKey{"k1": key})
	access := NewAccess(tm.URL, testAudience)
	for name, change := range map[string]map[string]any{
		"service token":              {"common_name": "client.access", "sub": "", "email": nil},
		"service token with address": {"common_name": "client.access"},
		"no subject":                 {"sub": ""},
		"no email":                   {"email": nil},
	} {
		t.Run(name, func(t *testing.T) {
			var service *ServiceTokenError
			id, err := access.Authenticate(requestWith(sign(t, key, "k1", tm.claims(change))))
			if !errors.As(err, &service) {
				t.Fatalf("got %+v, %v", id, err)
			}
		})
	}
}

func TestPlainEmailHeaderIsNoSignIn(t *testing.T) {
	r := requestWith("")
	r.Header.Set("Cf-Access-Authenticated-User-Email", "admin@example.com")
	r.Header.Set("Cookie", "CF_Authorization=admin@example.com")
	if id, err := NewAccess(newTeam(t).URL, testAudience).Authenticate(r); !errors.Is(err, ErrNoCredentials) {
		t.Fatalf("got %+v, %v", id, err)
	}
}

func TestDevelopmentSignInIsLocal(t *testing.T) {
	dev := NewDev("admin@example.com")
	for name, tc := range map[string]struct {
		remote, header string
		ok             bool
	}{
		"loopback": {"127.0.0.1:5000", "", true},
		"network":  {"192.0.2.10:5000", "", false},
		"tunnel":   {"127.0.0.1:5000", "Cf-Ray", false},
	} {
		t.Run(name, func(t *testing.T) {
			r := requestWith("")
			r.RemoteAddr = tc.remote
			if tc.header != "" {
				r.Header.Set(tc.header, "x")
			}
			if _, err := dev.Authenticate(r); (err == nil) != tc.ok {
				t.Fatalf("got %v", err)
			}
		})
	}
}
