package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/i18n"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/scheduler"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/store/storetest"
	"github.com/daknoblo/MediaManager/internal/web"
)

// newTestServer returns a Server wired to a throwaway config directory.
// Form parsing only needs current settings, so nothing else has to be built.
func newTestServer(t *testing.T) *Server {
	t.Helper()
	mgr, err := config.Load(storetest.Dir(t))
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	return &Server{cfg: mgr, uploads: make(chan struct{}, uploadsAtOnce)}
}

func parse(t *testing.T, s *Server, values url.Values) (config.Settings, []string) {
	t.Helper()
	req := httptest.NewRequest("POST", "/settings", strings.NewReader(values.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if err := req.ParseForm(); err != nil {
		t.Fatalf("ParseForm: %v", err)
	}
	return parseSettingsFormFrom(req, s.cfg.Get())
}

// baseForm carries the numeric fields so validation-relevant values stay sane.
func baseForm() url.Values {
	return url.Values{
		"locale": {"en"}, "log_level": {"info"},
		"scan_interval": {"60"}, "scan_rate": {"1"},
		"cache_refresh_interval": {"15"}, "cache_refresh_percent": {"1"},
		"cache_cleanup_max_age": {"30"},
	}
}

// TestStoredKeyIsNotSentToANewHost is the regression test for the credential
// exfiltration path: pointing the endpoint at another host while leaving the
// key field blank must never produce the pair (new host, stored key), because
// saving probes the endpoint straight away.
func TestStoredKeyIsNotSentToANewHost(t *testing.T) {
	s := newTestServer(t)

	initial := baseForm()
	initial.Set("ai_endpoint", "https://ai.example.com/v1/chat")
	initial.Set("ai_api_key", "ai-secret")
	initial.Set("tmdb_api_key", "td-secret")
	ns, pending := parse(t, s, initial)
	if len(pending) != 0 {
		t.Fatalf("first configuration should not hold anything back, got %v", pending)
	}
	if err := s.cfg.Save(ns); err != nil {
		t.Fatalf("Save: %v", err)
	}

	attack := baseForm()
	attack.Set("ai_endpoint", "http://attacker.tld")
	attack.Set("ai_api_key", "") // blank on purpose: inherit the stored key
	got, pending := parse(t, s, attack)

	if got.AI.Endpoint == "http://attacker.tld" && got.AI.APIKey == "ai-secret" {
		t.Fatal("stored key would be sent to the attacker-supplied host")
	}
	if got.AI.Endpoint != "https://ai.example.com/v1/chat" {
		t.Fatalf("endpoint should stay put until a key arrives, got %q", got.AI.Endpoint)
	}
	if len(pending) != 1 || pending[0] != sectionAI {
		t.Fatalf("expected the AI section to be held back, got %v", pending)
	}
	if got.TMDB.APIKey != "td-secret" {
		t.Fatal("unchanged TMDB endpoint should keep its stored key")
	}
}

// Unrelated fields of the same form must still be saved while a section is
// held back, otherwise a pending key would freeze the whole page.
func TestHeldBackSectionDoesNotBlockOtherFields(t *testing.T) {
	s := newTestServer(t)

	initial := baseForm()
	initial.Set("ai_endpoint", "https://ai.example.com/v1")
	initial.Set("ai_api_key", "ai-secret")
	ns, _ := parse(t, s, initial)
	if err := s.cfg.Save(ns); err != nil {
		t.Fatalf("Save: %v", err)
	}

	edit := baseForm()
	edit.Set("ai_endpoint", "http://attacker.tld") // held back
	edit.Set("scan_rate", "2")                     // must still apply
	edit.Set("log_level", "debug")
	got, pending := parse(t, s, edit)

	if len(pending) != 1 {
		t.Fatalf("expected one held-back section, got %v", pending)
	}
	if got.Scan.TMDBRateLimitRPS != 2 {
		t.Errorf("unrelated field was not applied: rate=%f", got.Scan.TMDBRateLimitRPS)
	}
	if got.LogLevel != "debug" {
		t.Errorf("unrelated field was not applied: logLevel=%q", got.LogLevel)
	}
}

func TestStoredKeyIsKeptWhenHostIsUnchanged(t *testing.T) {
	s := newTestServer(t)

	initial := baseForm()
	initial.Set("ai_endpoint", "https://ai.example.com/v1")
	initial.Set("ai_api_key", "ai-secret")
	ns, _ := parse(t, s, initial)
	if err := s.cfg.Save(ns); err != nil {
		t.Fatalf("Save: %v", err)
	}

	// Same host, only the path changes and the key field stays blank.
	edit := baseForm()
	edit.Set("ai_endpoint", "https://ai.example.com/v2")
	got, pending := parse(t, s, edit)

	if got.AI.APIKey != "ai-secret" {
		t.Fatalf("key was dropped although the host did not change: %q", got.AI.APIKey)
	}
	if got.AI.Endpoint != "https://ai.example.com/v2" {
		t.Fatalf("same-host edit was not applied: %q", got.AI.Endpoint)
	}
	if len(pending) != 0 {
		t.Fatalf("unexpected hold-back: %v", pending)
	}
}

// A freshly supplied key is always honoured, even when the host changes.
func TestNewKeyIsAcceptedForANewHost(t *testing.T) {
	s := newTestServer(t)

	initial := baseForm()
	initial.Set("ai_endpoint", "https://ai.example.com/v1")
	initial.Set("ai_api_key", "ai-secret")
	ns, _ := parse(t, s, initial)
	if err := s.cfg.Save(ns); err != nil {
		t.Fatalf("Save: %v", err)
	}

	moved := baseForm()
	moved.Set("ai_endpoint", "https://newhost.local/v1")
	moved.Set("ai_api_key", "ai-new")
	got, pending := parse(t, s, moved)

	if got.AI.APIKey != "ai-new" {
		t.Fatalf("explicit key not applied: %q", got.AI.APIKey)
	}
	if got.AI.Endpoint != "https://newhost.local/v1" {
		t.Fatalf("new endpoint not applied: %q", got.AI.Endpoint)
	}
	if len(pending) != 0 {
		t.Fatalf("unexpected hold-back: %v", pending)
	}
}

// The stored API key must never travel to a host the user just typed in.
// sameEndpointHost is what decides that, so pin its behaviour down.
func TestSameEndpointHost(t *testing.T) {
	cases := []struct {
		name     string
		old, new string
		want     bool
	}{
		{"unchanged", "http://jellyfin.local:8096", "http://jellyfin.local:8096", true},
		{"first time configured", "", "http://attacker.tld", true},
		{"scheme upgrade keeps host", "http://jellyfin.local", "https://jellyfin.local", true},
		{"path changes only", "http://jellyfin.local:8096", "http://jellyfin.local:8096/jf", true},
		{"case insensitive", "http://Jellyfin.Local:8096", "http://jellyfin.local:8096", true},
		{"different host", "http://jellyfin.local:8096", "http://attacker.tld", false},
		{"different port", "http://jellyfin.local:8096", "http://jellyfin.local:9999", false},
		{"cleared endpoint", "http://jellyfin.local:8096", "", false},
		{"subdomain is a different host", "http://jellyfin.local", "http://evil.jellyfin.local", false},
		{"host as a prefix is not enough", "http://jellyfin.local", "http://jellyfin.local.evil.tld", false},
		// A downgrade would put the reused key on the wire in cleartext.
		{"https downgraded to http", "https://jellyfin.local", "http://jellyfin.local", false},
		{"https stays https", "https://jellyfin.local", "https://jellyfin.local/jf", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sameEndpointHost(tc.old, tc.new); got != tc.want {
				t.Fatalf("sameEndpointHost(%q, %q) = %v, want %v", tc.old, tc.new, got, tc.want)
			}
		})
	}
}

func testJellyfinSource() config.Source {
	return config.Source{ID: "jf", Name: "Jellyfin", Type: "jellyfin", Enabled: true,
		Jellyfin:  config.JellyfinSettings{URL: "http://jellyfin.local:8096", APIKey: "jf"},
		Libraries: []config.Library{{ID: "l1", Name: "Movies", Enabled: true}}}
}

// An empty list must never be presented as a statement about the library
// unless a successful scan actually produced it.
func TestScanConfigured(t *testing.T) {
	full := func() config.Settings {
		s := config.Defaults()
		s.Sources = append(s.Sources, testJellyfinSource())
		s.TMDB.APIKey = "td"
		return s
	}
	if !scanConfigured(full()) {
		t.Fatal("a complete configuration should count as configured")
	}

	cases := map[string]func(*config.Settings){
		"no tmdb key": func(s *config.Settings) { s.TMDB.APIKey = "" },
	}
	virtual := config.Defaults()
	virtual.TMDB.APIKey = "td"
	if !scanConfigured(virtual) {
		t.Fatal("TMDB-only virtual collections must be runnable")
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			s := full()
			mutate(&s)
			if scanConfigured(s) {
				t.Fatalf("%s should not count as configured", name)
			}
		})
	}
}

func TestDataStateKeyMapping(t *testing.T) {
	cases := map[string]string{
		web.DataUnconfigured: "common.stateUnconfigured",
		web.DataScanning:     "common.stateScanning",
		web.DataNeverScanned: "common.stateNeverScanned",
	}
	cat, err := i18n.Load()
	if err != nil {
		t.Fatalf("i18n.Load: %v", err)
	}
	tr := cat.For("en")
	for state, key := range cases {
		if got := tr.T(key); got == "" || got == key {
			t.Fatalf("state %q maps to %q which has no translation", state, key)
		}
	}
}

// dataState is what keeps an empty list from being read as a result, so pin
// down every branch of it.
func TestDataState(t *testing.T) {
	newServer := func(t *testing.T) (*Server, *config.Manager) {
		t.Helper()
		dir := storetest.Dir(t)
		mgr, err := config.Load(dir)
		if err != nil {
			t.Fatalf("config.Load: %v", err)
		}
		st, err := store.Open(filepath.Join(dir, "mediamanager.db"))
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		t.Cleanup(func() { _ = st.Close() })
		log := slog.New(slog.NewTextHandler(io.Discard, nil))
		s := &Server{cfg: mgr, log: log, sched: scheduler.New(mgr, st, log)}
		useStore(s, st)
		return s, mgr
	}
	configure := func(t *testing.T, mgr *config.Manager) {
		t.Helper()
		cfg := mgr.Get()
		cfg.Sources = append(cfg.Sources, testJellyfinSource())
		cfg.TMDB.APIKey = "td"
		if err := mgr.Save(cfg); err != nil {
			t.Fatalf("Save: %v", err)
		}
	}

	t.Run("unconfigured", func(t *testing.T) {
		s, _ := newServer(t)
		if got := s.dataState(context.Background()); got != web.DataUnconfigured {
			t.Fatalf("got %q, want %q", got, web.DataUnconfigured)
		}
	})

	t.Run("never scanned once configured", func(t *testing.T) {
		s, mgr := newServer(t)
		configure(t, mgr)
		if got := s.dataState(context.Background()); got != web.DataNeverScanned {
			t.Fatalf("got %q, want %q", got, web.DataNeverScanned)
		}
	})

	t.Run("legacy successful runs require a new source scan", func(t *testing.T) {
		s, mgr := newServer(t)
		configure(t, mgr)
		ctx := context.Background()
		id, err := testStore(s).StartScanRun(ctx)
		if err != nil {
			t.Fatalf("StartScanRun: %v", err)
		}
		if err := testStore(s).FinishScanRun(ctx, id, media.StatusSuccess, "", 1, 10, 0, nil, nil, nil); err != nil {
			t.Fatalf("FinishScanRun: %v", err)
		}
		if got := s.dataState(ctx); got != web.DataLegacy {
			t.Fatalf("got %q, want %q", got, web.DataLegacy)
		}
	})
}

// Probing costs network calls (and real money for the AI endpoint), so only
// the section that actually changed may be checked.
func TestChangedSections(t *testing.T) {
	htmx := func(field string) *http.Request {
		r := httptest.NewRequest("POST", "/settings", nil)
		r.Header.Set("HX-Request", "true")
		r.Header.Set("HX-Trigger-Name", field)
		return r
	}

	cases := map[string][]string{
		"jellyfin_url":     {},
		"jellyfin_api_key": {},
		"tmdb_api_key":     {sectionTMDB},
		"tmdb_language":    {sectionTMDB},
		"ai_endpoint":      {sectionAI},
		"ai_enabled":       {sectionAI},
		"log_level":        nil,
		"scan_interval":    nil,
		"cache_percent":    nil,
		"":                 nil,
	}
	for field, want := range cases {
		t.Run("field "+field, func(t *testing.T) {
			got := changedSections(htmx(field), nil)
			if len(got) != len(want) {
				t.Fatalf("field %q selected %v, want %v", field, got, want)
			}
			for _, w := range want {
				if !got[w] {
					t.Fatalf("field %q did not select %q", field, w)
				}
			}
		})
	}

	t.Run("held back sections are always reported", func(t *testing.T) {
		got := changedSections(htmx("log_level"), []string{sectionAI})
		if !got[sectionAI] {
			t.Fatal("a held-back section must be reported even when untouched")
		}
	})

	t.Run("a plain form post checks everything", func(t *testing.T) {
		got := changedSections(httptest.NewRequest("POST", "/settings", nil), nil)
		for _, s := range []string{sectionTMDB, sectionAI} {
			if !got[s] {
				t.Fatalf("non-HTMX post should check %q", s)
			}
		}
	})
}
