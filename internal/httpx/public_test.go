package httpx

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func TestOnlyPublicAddressesCount(t *testing.T) {
	for address, want := range map[string]bool{
		"8.8.8.8": true, "2606:4700::1111": true,
		"127.0.0.1": false, "10.1.2.3": false, "172.17.0.2": false, "192.168.1.1": false, "169.254.169.254": false, "100.64.0.1": false, "0.0.0.0": false,
		"224.0.0.1": false, "255.255.255.255": false, "::1": false, "fe80::1": false, "fd00::1": false, "::ffff:127.0.0.1": false, "::ffff:10.0.0.1": false,
		"64:ff9b::7f00:1": false, "2002:7f00:1::": false, "2001:0:1::1": false,
	} {
		if got := Public(netip.MustParseAddr(address)); got != want {
			t.Errorf("%s: %v", address, got)
		}
	}
}

func TestTheOwnNetworkIsOutOfReachExceptForTheTrustedHost(t *testing.T) {
	reached := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached++
		if r.URL.Path == "/away" {
			http.Redirect(w, r, strings.Replace("http://"+r.Host+"/", "127.0.0.1", "localhost", 1), http.StatusFound)
		}
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	get := func(trusted, address string) error {
		resp, err := NewPublicClient(trusted).Get(address)
		if err == nil {
			_ = resp.Body.Close()
		}
		return err
	}
	for _, address := range []string{srv.URL, strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)} {
		if err := get("", address); !errors.Is(err, ErrPrivate) {
			t.Errorf("%s: %v", address, err)
		}
	}
	if err := get(host, srv.URL); err != nil || reached != 1 {
		t.Fatalf("trusted host: %v, reached %d times", err, reached)
	}
	// The exception does not extend to where the trusted host sends one.
	if err := get(host, srv.URL+"/away"); !errors.Is(err, ErrPrivate) || reached != 2 {
		t.Fatalf("redirect from the trusted host: %v, reached %d times", err, reached)
	}
}

// Whoever owns a name on the internet can point it at the own network of others.
func TestOnlyNamesOfTheOwnNetworkMayBePrivate(t *testing.T) {
	for address, want := range map[string]bool{
		"indexer:5076": true, "192.168.1.5:80": true, "[fd00::1]:80": true, "indexer.lan:80": true, "indexer.home.arpa:80": true,
		"indexer.example.com:443": false, "indexer.co.uk:80": false, "INDEXER.NET.:80": false, "me.github.io:443": false, "nonsense": false,
	} {
		if got := internal(address); got != want {
			t.Errorf("%s: %v", address, got)
		}
	}
}
