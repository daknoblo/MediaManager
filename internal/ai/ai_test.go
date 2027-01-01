package ai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/foundry"
	"github.com/daknoblo/MediaManager/internal/store/storetest"
)

type asked struct {
	path, query, auth string
	body              map[string]any
}

// service answers requests with the given handler and records them.
func service(t *testing.T, handler func(n int, a asked, w http.ResponseWriter)) (string, func() []asked) {
	t.Helper()
	var mu sync.Mutex
	var all []asked
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		a := asked{path: r.URL.Path, query: r.URL.RawQuery, auth: r.Header.Get("Authorization")}
		if err := json.Unmarshal(raw, &a.body); err != nil {
			t.Errorf("request is not JSON: %v", err)
		}
		mu.Lock()
		all = append(all, a)
		n := len(all)
		mu.Unlock()
		handler(n, a, w)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []asked { mu.Lock(); defer mu.Unlock(); return slices.Clone(all) }
}

func manual(t *testing.T, change func(*config.AISettings)) *Service {
	t.Helper()
	cfg, err := config.Load(storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cfg.Close() })
	settings := cfg.Get()
	settings.AI = config.AISettings{Enabled: true, APIKey: "key", Model: "standard"}
	change(&settings.AI)
	if err := cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	return New(cfg, foundry.Identity{}, nil)
}

const chatAnswer = `{"choices":[{"message":{"role":"assistant","content":"{\"ok\":true}"}}]}`

func TestAskAcceptsRootsAndFullAddresses(t *testing.T) {
	address, requests := service(t, func(_ int, a asked, w http.ResponseWriter) {
		if strings.HasSuffix(a.path, "/responses") {
			_, _ = io.WriteString(w, `{"output":[{"type":"reasoning"},{"type":"message","content":[{"type":"output_text","text":"{\"ok\":true}"}]}]}`)
			return
		}
		_, _ = io.WriteString(w, chatAnswer)
	})
	for endpoint, want := range map[string]string{
		"/v1":                             "/v1/chat/completions",
		"/v1/":                            "/v1/chat/completions",
		"/v1/chat/completions":            "/v1/chat/completions",
		"/v1/chat/completions?version=22": "/v1/chat/completions",
		"/openai/v1/responses":            "/openai/v1/responses",
	} {
		s := manual(t, func(a *config.AISettings) { a.Endpoint = address + endpoint })
		text, err := s.Ask(t.Context(), Question{Task: Suggestions, System: "system", User: "user"})
		var out struct{ OK bool }
		if err != nil || Decode(text, &out) != nil || !out.OK {
			t.Fatalf("%s: %q, %v", endpoint, text, err)
		}
		all := requests()
		last := all[len(all)-1]
		if last.path != want || last.auth != "Bearer key" || last.body["model"] != "standard" {
			t.Errorf("%s: asked %+v", endpoint, last)
		}
		if strings.Contains(endpoint, "?") != (last.query != "") {
			t.Errorf("%s: query %q", endpoint, last.query)
		}
		if _, sent := last.body["temperature"]; sent {
			t.Error("a temperature excludes reasoning models")
		}
	}
}

func TestAskAdaptsToWhatTheModelSupports(t *testing.T) {
	address, requests := service(t, func(_ int, a asked, w http.ResponseWriter) {
		switch {
		case a.body["response_format"] != nil:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"'response_format' of type 'json_object' is not supported with this model."}}`)
		case strings.HasSuffix(a.path, "/chat/completions"):
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"The chatCompletion operation does not work with the specified model. Use the responses API."}}`)
		default:
			if a.body["store"] != false {
				t.Errorf("the service may keep the request: %v", a.body)
			}
			_, _ = io.WriteString(w, `{"output":[{"content":[{"type":"output_text","text":"{}"}]}]}`)
		}
	})
	s := manual(t, func(a *config.AISettings) { a.Endpoint, a.SuggestionsModel = address, "special" })
	if text, err := s.Ask(t.Context(), Question{Task: Suggestions, System: "s", User: "u"}); err != nil || text != "{}" {
		t.Fatalf("%q, %v", text, err)
	}
	all := requests()
	if len(all) != 3 || all[2].path != "/responses" || all[0].body["model"] != "special" {
		t.Fatalf("%+v", all)
	}
}

func TestBusyServicesAreAskedAgainAndFailuresStayVague(t *testing.T) {
	old := retryBase
	retryBase = time.Millisecond
	t.Cleanup(func() { retryBase = old })
	status := http.StatusTooManyRequests
	address, requests := service(t, func(n int, _ asked, w http.ResponseWriter) {
		if status == http.StatusTooManyRequests && n == 3 {
			_, _ = io.WriteString(w, chatAnswer)
			return
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"error":{"message":"you asked about Secret title","code":"nope"}}`)
	})
	s := manual(t, func(a *config.AISettings) { a.Endpoint = address })
	if _, err := s.Ask(t.Context(), Question{Task: Suggestions, System: "s", User: "Secret title"}); err != nil || len(requests()) != 3 {
		t.Fatalf("%v after %d requests", err, len(requests()))
	}
	for code, want := range map[int]error{401: ErrDenied, 403: ErrDenied, 404: ErrModel, 429: ErrBusy, 500: ErrUnavailable, 400: ErrUnavailable} {
		status = code
		_, err := s.Ask(t.Context(), Question{Task: Suggestions, System: "s", User: "Secret title"})
		if !errors.Is(err, want) || strings.Contains(err.Error(), "Secret") {
			t.Errorf("%d: %v", code, err)
		}
	}
}

// A busy service is asked again later. By then the permission to ask can be gone.
func TestNothingIsSentOnceItIsNoLongerAllowed(t *testing.T) {
	old := retryBase
	retryBase = time.Millisecond
	t.Cleanup(func() { retryBase = old })
	withdrawn := false
	address, requests := service(t, func(_ int, _ asked, w http.ResponseWriter) {
		withdrawn = true
		w.WriteHeader(http.StatusTooManyRequests)
	})
	s := manual(t, func(a *config.AISettings) { a.Endpoint = address })
	q := Question{Task: Suggestions, System: "s", User: "Secret title", Destination: s.DestinationID(), Allowed: func(context.Context) error {
		if withdrawn {
			return ErrNotAllowed
		}
		return nil
	}}
	if _, err := s.Ask(t.Context(), q); !errors.Is(err, ErrNotAllowed) || len(requests()) != 1 {
		t.Fatalf("%v after %d requests", err, len(requests()))
	}
	// Whoever agreed to one service has not agreed to its successor.
	settings := s.cfg.Get()
	settings.AI.Endpoint = "https://elsewhere.example.test/v1"
	if err := s.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	withdrawn = false
	if _, err := s.Ask(t.Context(), q); !errors.Is(err, ErrNotAllowed) || len(requests()) != 1 {
		t.Fatalf("%v after %d requests", err, len(requests()))
	}
}

func TestAIIsOffUntilItIsSwitchedOnAndConfigured(t *testing.T) {
	for name, change := range map[string]func(*config.AISettings){
		"switched off": func(a *config.AISettings) { a.Enabled, a.Endpoint = false, "https://ai.example.test/v1" },
		"no address":   func(*config.AISettings) {},
	} {
		s := manual(t, change)
		if s.Ready() || s.Destination() != "" || s.DestinationID() != "" {
			t.Errorf("%s: ready", name)
		}
		if _, err := s.Ask(t.Context(), Question{Task: Suggestions, System: "s", User: "u"}); !errors.Is(err, ErrNotConfigured) {
			t.Errorf("%s: %v", name, err)
		}
	}
	first := manual(t, func(a *config.AISettings) { a.Endpoint = "https://ai.example.test/v1" })
	second := manual(t, func(a *config.AISettings) { a.Endpoint = "https://other.example.test/v1" })
	if first.Destination() != "ai.example.test" || first.DestinationID() == second.DestinationID() {
		t.Error("consent for one service must not extend to another")
	}
}

// azureWorld stands in for sign-in, Resource Manager and two accounts.
type azureWorld struct {
	mu       sync.Mutex
	hosts    []string
	auth     []string
	inferred int // status of model requests
	group    int
}

const testGroup = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.CognitiveServices/accounts"

func (a *azureWorld) RoundTrip(r *http.Request) (*http.Response, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	status, body := http.StatusOK, ""
	account := func(name, deployments string) {
		if strings.HasSuffix(r.URL.Path, "/deployments") {
			body = `{"value":[` + deployments + `]}`
		} else {
			body = `{"id":"` + testGroup + "/" + name + `","location":"westeurope","properties":{"endpoint":"https://` + name + `.openai.azure.com/"}}`
		}
	}
	deployment := func(account, name string) string {
		return `{"id":"` + testGroup + "/" + account + "/deployments/" + name + `","name":"` + name + `","properties":{"provisioningState":"Succeeded","model":{"name":"` + name + `","format":"OpenAI"}}}`
	}
	switch path := r.URL.Path; {
	case r.URL.Host == "login.microsoftonline.com":
		body = `{"token_type":"Bearer","expires_in":3600,"access_token":"token"}`
	case r.URL.Host != "management.azure.com":
		a.hosts, a.auth = append(a.hosts, r.URL.Host), append(a.auth, r.Header.Get("Authorization"))
		if status, body = a.inferred, chatAnswer; status != http.StatusOK {
			body = `{}`
		}
	case path == testGroup:
		status = a.group
		body = `{"value":[{"id":"` + testGroup + `/first","kind":"OpenAI"},{"id":"` + testGroup + `/second","kind":"AIServices"}]}`
	case strings.HasPrefix(path, testGroup+"/first"):
		account("first", deployment("first", "gpt-4o"))
	case strings.HasPrefix(path, testGroup+"/second"):
		account("second", deployment("second", "gpt-6.3-astra")+","+deployment("second", "gpt-image-2"))
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func TestAzureUsesTheWholeResourceGroup(t *testing.T) {
	world := &azureWorld{inferred: http.StatusOK, group: http.StatusOK}
	old := http.DefaultTransport
	http.DefaultTransport = world
	t.Cleanup(func() { http.DefaultTransport = old })
	s := manual(t, func(*config.AISettings) {})
	const id = "00000000-0000-0000-0000-000000000000"
	s.identity = foundry.Identity{ResourceID: testGroup + "/first", TenantID: id, ClientID: id, ClientSecret: "hidden"}
	s.azure = foundry.NewProviderWith(s.identity, &http.Client{Transport: world})

	v := s.View(t.Context(), true)
	if v.Problem != "" || v.Loading || len(v.Accounts) != 2 || len(v.Models) != 2 || v.Automatic != "gpt-6.3-astra · second" {
		t.Fatalf("%+v", v)
	}
	ask := func() error {
		_, err := s.Ask(t.Context(), Question{Task: Suggestions, System: "s", User: "u"})
		return err
	}
	if err := ask(); err != nil {
		t.Fatal(err)
	}
	settings := s.cfg.Get()
	settings.AI.Deployment = JoinDeployment("first", "gpt-4o")
	if err := s.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	if err := ask(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(world.hosts, []string{"second.openai.azure.com", "first.openai.azure.com"}) || world.auth[0] != "Bearer token" {
		t.Fatalf("asked %v with %v", world.hosts, world.auth)
	}
	settings.AI.Deployment = JoinDeployment("first", "gone")
	if err := s.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	if err := ask(); Problem(err) != "model" {
		t.Fatalf("a deployment that is gone: %v", err)
	}
	settings.AI.Deployment = ""
	if err := s.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	world.inferred, world.group = http.StatusForbidden, http.StatusForbidden
	if err := ask(); Problem(err) != "denied" {
		t.Fatalf("missing role: %v", err)
	}
	if v = s.View(t.Context(), true); len(v.Notices) != 1 || v.Notices[0].Code != foundry.WarnGroupDenied || len(v.Models) != 2 {
		t.Fatalf("missing role on the group: %+v", v)
	}
}

func TestIncompleteAzureVariablesAreNamed(t *testing.T) {
	s := manual(t, func(a *config.AISettings) { a.Endpoint = "https://ai.example.test/v1" })
	s.identity = foundry.Identity{ClientID: "x"}
	s.azure = foundry.NewProvider(s.identity)
	if v := s.View(t.Context(), false); !v.Azure || len(v.Missing) != 3 || s.Ready() {
		t.Fatalf("%+v; half a configuration must not fall back to the endpoint", v)
	}
	if u, _ := url.Parse("https://ai.example.test"); s.Destination() == u.Host {
		t.Fatal("wrong destination")
	}
}

// Consent is for one address as a whole and ends with every change of the service, even
// if the former one is chosen again later.
func TestConsentIsForOneServiceWithoutInterruption(t *testing.T) {
	const first = "https://ai.example.test/v1"
	s := manual(t, func(a *config.AISettings) { a.Endpoint = first })
	agreed := s.DestinationID()
	set := func(change func(*config.AISettings)) string {
		t.Helper()
		settings := s.cfg.Get()
		change(&settings.AI)
		if err := s.cfg.Save(settings); err != nil {
			t.Fatal(err)
		}
		return s.DestinationID()
	}
	if set(func(a *config.AISettings) { a.Model, a.APIKey = "another-model", "another-key" }) != agreed {
		t.Error("another model of the same service needs new consent")
	}
	if set(func(a *config.AISettings) { a.Generation = "" }) == agreed {
		t.Error("an unknown generation keeps consent")
	}
	agreed = s.DestinationID()
	path := set(func(a *config.AISettings) { a.Endpoint = "https://ai.example.test/somebody-else/v1" })
	if s.Destination() != "ai.example.test" || path == agreed {
		t.Error("another path on the same server keeps consent")
	}
	if set(func(a *config.AISettings) { a.Endpoint = first }) == agreed {
		t.Error("consent comes back together with the former service")
	}

	// The environment can choose another service than before the restart.
	before := s.DestinationID()
	for _, resource := range []string{testGroup + "/one", ""} {
		s = New(s.cfg, foundry.Identity{ResourceID: resource, TenantID: "t", ClientID: "c", ClientSecret: "s"}, nil)
		if resource == "" {
			s = New(s.cfg, foundry.Identity{}, nil)
		}
		if s.DestinationID() == before {
			t.Error("a restart with another service keeps consent")
		}
		before = s.DestinationID()
	}
}
