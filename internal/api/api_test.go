package api

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/acquisition/fakes"
	"github.com/daknoblo/MediaManager/internal/agent"
	"github.com/daknoblo/MediaManager/internal/ai"
	"github.com/daknoblo/MediaManager/internal/audit"
	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/chain"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/connectors/tmdb"
	"github.com/daknoblo/MediaManager/internal/disk"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/foundry"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/planning"
	"github.com/daknoblo/MediaManager/internal/scheduler"
	"github.com/daknoblo/MediaManager/internal/sorting"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/store/storetest"
	"github.com/daknoblo/MediaManager/internal/tasks"
	"github.com/daknoblo/MediaManager/internal/titles"
	"github.com/daknoblo/MediaManager/internal/wishes"
)

var update = flag.Bool("update", false, "write openapi.yaml")

func TestDescriptionIsCurrent(t *testing.T) {
	want := describe(agent.New(agent.Services{}, nil, slog.Default(), 0).Operations())
	if *update {
		if err := os.WriteFile("openapi.yaml", []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if string(openapi) != want {
		t.Fatal("openapi.yaml is out of date, run make openapi")
	}
}

type catalog struct{ titles.API }

func (catalog) Movie(_ context.Context, id int64) (tmdb.Movie, error) {
	if id > 3 {
		return tmdb.Movie{}, tmdb.ErrNotFound
	}
	return tmdb.Movie{ID: id, Title: []string{"", "Glasshouse", "Concealed", "Elsewhere"}[id], OriginalLanguage: "en", ReleaseDate: "2015-03-01", Runtime: 100, IMDbID: fmt.Sprintf("tt000000%d", id)}, nil
}

// offline answers for TMDB, so that no test leaves the computer.
type offline struct{ http.RoundTripper }

func (o offline) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Hostname() == "127.0.0.1" {
		return o.RoundTripper.RoundTrip(r)
	}
	status, body := http.StatusNotFound, "{}"
	switch r.URL.Path {
	case "/3/search/movie":
		found := []map[string]any{}
		for id := int64(1); id <= 3; id++ {
			if m, _ := (catalog{}).Movie(r.Context(), id); strings.EqualFold(m.Title, r.URL.Query().Get("query")) {
				found = append(found, map[string]any{"id": id, "title": m.Title, "release_date": m.ReleaseDate})
			}
		}
		raw, _ := json.Marshal(map[string]any{"results": found})
		status, body = http.StatusOK, string(raw)
	case "/3/search/tv":
		status, body = http.StatusOK, `{"results":[]}`
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// prober says that every file is a movie of the length TMDB knows.
type prober struct{}

func (prober) Available() bool { return true }

func (prober) Probe(_ context.Context, f *os.File) (domain.Technical, error) {
	height := 1080
	for _, h := range []int{720, 2160} {
		if strings.Contains(f.Name(), strconv.Itoa(h)+"p") {
			height = h
		}
	}
	return domain.Technical{Height: height, Width: height * 16 / 9, Duration: 6000, Codec: "h264", Range: domain.RangeSDR}, nil
}

type fixture struct {
	t        *testing.T
	url      string
	st       *store.Store
	cfg      *config.Manager
	files    *inventory.Service
	titles   *titles.Service
	accounts *auth.Accounts
	sab      *fakes.SAB
	prow     *fakes.Prowlarr
	logs     *lockedBuffer
	admin    domain.Actor
	sorter   *sorting.Service
	root     string
	ahead    atomic.Int64 // of the clock of the intake
	names    int
}

type lockedBuffer struct {
	mu  chan struct{}
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu <- struct{}{}
	defer func() { <-b.mu }()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu <- struct{}{}
	defer func() { <-b.mu }()
	return b.buf.String()
}

func newFixture(t *testing.T, most int) *fixture {
	t.Helper()
	old := http.DefaultTransport
	http.DefaultTransport = offline{old}
	t.Cleanup(func() { http.DefaultTransport = old })
	dir := t.TempDir()
	st, err := store.Open(storetest.At(t, dir, "mediamanager.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg, err := config.LoadStore(dir, st)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, st: st, cfg: cfg, logs: &lockedBuffer{mu: make(chan struct{}, 1)}, sab: fakes.NewSAB(),
		prow: fakes.NewProwlarr(&fakes.Indexer{ID: 1, Name: "One", Movie: []string{"q", "imdbId"}, Releases: []string{"Glasshouse.2015.1080p.WEB.x264-GRP", "Glasshouse.2015.2160p.WEB.x265-GRP"}})}
	t.Cleanup(f.sab.Close)
	t.Cleanup(f.prow.Close)
	log := slog.New(slog.NewTextHandler(f.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	trail := audit.New(st, log)
	f.accounts = auth.NewAccounts(st, trail)
	f.admin = domain.UserActor(f.account("admin@example.com", domain.RoleAdmin))
	settings := cfg.Get()
	settings.TMDB = config.TMDBSettings{APIKey: "tmdb-secret-key", Language: "en-US", Region: "DE"}
	settings.Downloads.SABnzbd = config.ServiceSettings{URL: f.sab.URL, APIKey: fakes.SABKey}
	settings.Downloads.Prowlarr = config.ServiceSettings{URL: f.prow.URL, APIKey: fakes.ProwlarrKey}
	if err := cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	model := titles.New(cfg, st, log).WithAPI(func(config.Settings) titles.API { return catalog{} })
	lib := library.New(cfg, st, model, log)
	queue := tasks.New(st, cfg.Gate(), log)
	root := filepath.Join(dir, "media")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	reader := disk.New(root)
	files := inventory.New(cfg, st, reader, prober{}, model, lib, ai.New(cfg, foundry.Identity{}, log), queue, log, nil)
	lib.WithFiles(files)
	f.files, f.titles = files, model
	plan := planning.New(cfg, st, model, lib, queue, log)
	wish := wishes.New(st, plan, lib, log)
	effects := fileops.New(cfg)
	changes := fileops.NewFiles(effects, st, root, queue, trail, log)
	acquire := acquisition.New(cfg, st, effects, model, lib, files, wish, queue, log).WithMedia(changes)
	f.root, f.sorter = root, sorting.New(sorting.Parts{Config: cfg, Store: st, Disk: reader, Files: files, Changes: changes, Effects: effects, Titles: model, Downloads: acquire, AI: ai.New(cfg, foundry.Identity{}, log), Queue: queue, Log: log, Now: func() time.Time { return time.Now().Add(time.Duration(f.ahead.Load())) }})
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() { defer close(ended); queue.Run(ctx) }()
	t.Cleanup(func() { stop(); <-ended })
	a := agent.New(agent.Services{Acquisition: acquire, Files: files, Sorting: f.sorter, Changes: changes, Library: lib, Planning: plan, Wishes: wish,
		Chain:     chain.New(chain.Parts{Acquisition: acquire, Sorting: f.sorter, Files: files, Library: lib, Titles: model, Wishes: wish, Changes: changes}),
		Scheduler: scheduler.New(cfg, st, log), Config: cfg}, trail, log, most)
	srv := httptest.NewServer(New(Options{Accounts: f.accounts, Agent: a, Audit: trail, Log: log}))
	t.Cleanup(srv.Close)
	f.url = srv.URL
	return f
}

// account creates an active account with these modules.
func (f *fixture) account(email string, role domain.Role, modules ...domain.Permission) domain.User {
	f.t.Helper()
	id, err := f.st.CreateUser(f.t.Context(), email, domain.UserChange{Role: role, Modules: modules})
	if err != nil {
		f.t.Fatal(err)
	}
	u, err := f.st.UserByID(f.t.Context(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return u
}

func (f *fixture) token(owner domain.User, personal bool, modules ...domain.Permission) string {
	f.t.Helper()
	f.names++
	secret, err := f.accounts.CreateToken(f.t.Context(), domain.UserActor(owner), "program "+strconv.Itoa(f.names), modules, personal)
	if err != nil {
		f.t.Fatal(err)
	}
	return secret
}

func (f *fixture) request(method, path, token, body string, change ...func(*http.Request)) (int, string) {
	f.t.Helper()
	r, err := http.NewRequestWithContext(f.t.Context(), method, f.url+path, strings.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	for _, c := range change {
		c(r)
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		f.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(raw)
}

type bearer string

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}

func (f *fixture) connect(token string) *mcp.ClientSession {
	f.t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := c.Connect(f.t.Context(), &mcp.StreamableClientTransport{Endpoint: f.url + "/mcp", HTTPClient: &http.Client{Transport: bearer(token)}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = session.Close() })
	return session
}

func call(t *testing.T, s *mcp.ClientSession, name string, args any) (map[string]any, bool) {
	t.Helper()
	r, err := s.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(r.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatal(err)
	}
	return out, r.IsError
}

func errorCode(out map[string]any) string {
	e, _ := out["error"].(map[string]any)
	code, _ := e["code"].(string)
	return code
}

func (f *fixture) audit() []domain.AuditEntry {
	f.t.Helper()
	list, err := f.st.AuditEntries(f.t.Context(), 0, 100_000)
	if err != nil {
		f.t.Fatal(err)
	}
	return list
}

// sample is input that gets past the validation of an operation.
func sample(op *agent.Op) map[string]any {
	out := map[string]any{}
	for _, name := range op.Input.Required {
		p := op.Input.Properties[name]
		switch {
		case len(p.Enum) > 0:
			out[name] = p.Enum[0]
		case p.Type == "boolean":
			out[name] = false
		case p.Type == "integer":
			out[name] = 999
		default:
			out[name] = "none"
		}
	}
	if _, ok := op.Input.Properties["wait_seconds"]; ok {
		out["wait_seconds"] = 0
	}
	return out
}

// send calls an operation over HTTP.
func (f *fixture) send(op *agent.Op, token string, in map[string]any) (int, string) {
	method, path, _ := strings.Cut(op.Route, " ")
	in = maps.Clone(in)
	for _, name := range pathParams(op.Route) {
		path = strings.ReplaceAll(path, "{"+name+"}", fmt.Sprint(in[name]))
		delete(in, name)
	}
	if method == http.MethodGet {
		q := []string{}
		for k, v := range in {
			q = append(q, k+"="+fmt.Sprint(v))
		}
		return f.request(method, Prefix+path+"?"+strings.Join(q, "&"), token, "")
	}
	raw, _ := json.Marshal(in)
	return f.request(method, Prefix+path, token, string(raw))
}

// Every operation is tried through both entrances with each permission alone, once
// limited by the role of the token and once by the role of its owner.
func TestRightsMatrix(t *testing.T) {
	f := newFixture(t, 0)
	before := f.cfg.Get()
	ops := agent.New(agent.Services{}, nil, slog.Default(), 0).Operations()
	seen := map[string]bool{}
	type who struct {
		name     string
		token    string
		can      []domain.Permission
		personal bool
	}
	everything := append(slices.Clone(domain.Modules), domain.Permission(""))
	var callers []who
	admin := f.account("owner@example.com", domain.RoleAdmin)
	for i, p := range everything {
		var only []domain.Permission
		if p != "" {
			only = []domain.Permission{p}
		}
		name := "only " + string(p)
		// What needs the library brings it along.
		only, err := domain.NormalizeModules(only)
		if err != nil {
			t.Fatal(err)
		}
		callers = append(callers, who{"token " + name, f.token(admin, false, only...), only, false})
		owner := f.account(fmt.Sprintf("p%d@example.com", i), domain.RoleUser, domain.Modules...)
		callers = append(callers, who{"owner " + name, f.token(owner, i%2 == 0, domain.Modules...), only, i%2 == 0})
		// The token keeps its modules, and its owner loses all others.
		if err := f.accounts.UpdateUser(t.Context(), f.admin, owner.ID, domain.UserChange{Role: domain.RoleUser, Modules: only}); err != nil {
			t.Fatal(err)
		}
	}
	for _, set := range [][]domain.Permission{{domain.LibraryView, domain.Download}, {domain.LibraryView, domain.Download, domain.Delete}} {
		callers = append(callers, who{fmt.Sprint(set), f.token(admin, false, set...), set, false})
	}
	for _, off := range domain.Modules {
		rest := slices.DeleteFunc(slices.Clone(domain.Modules), func(p domain.Permission) bool {
			return p == off || off == domain.LibraryView && domain.NeedsLibrary(p)
		})
		callers = append(callers, who{"all but " + string(off), f.token(admin, false, rest...), rest, false})
	}
	callers = append(callers, who{"admin", f.token(admin, true, domain.Modules...), domain.Modules, true})
	for _, c := range callers {
		session := f.connect(c.token)
		tools, err := session.ListTools(t.Context(), nil)
		if err != nil || len(tools.Tools) != len(ops) {
			t.Fatalf("tools: %v", err)
		}
		for _, op := range ops {
			seen[op.Route] = true
			want := slices.Contains(c.can, op.Access)
			switch op.Access {
			case agent.Approved:
				want = true
			case agent.Personal:
				want = c.personal
			}
			for _, p := range op.Also {
				want = want && slices.Contains(c.can, p)
			}
			// What these show without further input needs more.
			switch op.Name {
			case "get_calendar":
				want = slices.Contains(c.can, domain.LibraryView)
			case "list_wishes":
				want = slices.Contains(c.can, domain.Wish)
			case "execute_removal": // the plan could be about a download
				want = want && slices.Contains(c.can, domain.Download)
			}
			// These rights are never effective for a program, whoever owns it.
			if op.Access == domain.Settings || op.Access == domain.Users {
				t.Fatalf("%s offers settings or accounts to programs", op.Name)
			}
			status, body := f.send(op, c.token, sample(op))
			var out map[string]any
			_ = json.Unmarshal([]byte(body), &out)
			refused := status == http.StatusForbidden && slices.Contains([]string{agent.CodeForbidden, agent.CodePersonal}, errorCode(out))
			if refused == want || status == http.StatusInternalServerError {
				t.Errorf("HTTP %s as %s: %d %s", op.Name, c.name, status, body)
			}
			answer, isError := call(t, session, op.Name, sample(op))
			refused = isError && slices.Contains([]string{agent.CodeForbidden, agent.CodePersonal}, errorCode(answer))
			if refused == want || errorCode(answer) == agent.CodeInternal {
				t.Errorf("MCP %s as %s: %v", op.Name, c.name, answer)
			}
		}
	}
	if len(seen) != len(ops) {
		t.Error("two operations share a route")
	}
	if after := f.cfg.Get(); after.Safety != before.Safety || after.Downloads != before.Downloads {
		t.Error("a program changed settings")
	}
	refusals := map[string]bool{}
	for _, e := range f.audit() {
		if e.Outcome == audit.Rejected && e.Detail == agent.CodeForbidden {
			refusals[e.Action] = true
			if e.ActorType != domain.ActorAgent {
				t.Fatalf("not recorded as a program: %+v", e)
			}
		}
	}
	for _, op := range ops {
		if op.Access != agent.Approved && op.Access != agent.Personal && !refusals["agent."+op.Name] {
			t.Errorf("refusals of %s are not in the audit log", op.Name)
		}
	}
}

func TestOnlyTokensGetIn(t *testing.T) {
	f := newFixture(t, 0)
	owner := f.account("owner@example.com", domain.RoleUser, domain.LibraryView)
	token := f.token(owner, false, domain.LibraryView)
	const path = Prefix + "/overview"
	expect := func(name string, want int, method, path, token string, change ...func(*http.Request)) {
		t.Helper()
		if status, body := f.request(method, path, token, "", change...); status != want {
			t.Errorf("%s: %d %s", name, status, body)
		}
	}
	expect("valid", 200, "GET", path, token)
	expect("description", 200, "GET", Prefix+"/openapi.yaml", token)
	for _, p := range []string{path, "/mcp", "/", "/healthz", "/settings", Prefix + "/openapi.yaml"} {
		expect("no token "+p, 401, "GET", p, "")
		expect("wrong token "+p, 401, "GET", p, "mm_wrong")
	}
	expect("no prefix", 401, "GET", path, strings.TrimPrefix(token, auth.TokenPrefix))
	expect("token in the address", 401, "GET", path+"?token="+token, "")
	expect("header of the web interface", 401, "GET", path, "", func(r *http.Request) { r.Header.Set("Cf-Access-Jwt-Assertion", token) })
	expect("foreign host", 421, "GET", path, token, func(r *http.Request) { r.Host = "rebound.example.org" })
	expect("web page", 403, "GET", path, token, func(r *http.Request) { r.Header.Set("Origin", "https://evil.example.org") })
	expect("web page to MCP", 403, "POST", "/mcp", token, func(r *http.Request) { r.Header.Set("Origin", "https://evil.example.org") })
	for _, p := range []string{"/", "/healthz", "/settings", "/users", "/static/app.css", Prefix + "/settings", Prefix + "/tokens"} {
		expect("page "+p, 404, "GET", p, token)
	}
	if strings.Contains(f.logs.String(), token) {
		t.Error("the token is in the log")
	}

	if err := f.accounts.UpdateUser(t.Context(), f.admin, owner.ID, domain.UserChange{Role: owner.Role, Modules: owner.Modules, Disabled: true}); err != nil {
		t.Fatal(err)
	}
	expect("disabled owner", 403, "GET", path, token)
	expect("disabled owner over MCP", 403, "POST", "/mcp", token)
	if err := f.accounts.UpdateUser(t.Context(), f.admin, owner.ID, domain.UserChange{Role: owner.Role, Modules: owner.Modules}); err != nil {
		t.Fatal(err)
	}
	expect("enabled again", 200, "GET", path, token)
	tokens, err := f.accounts.AllTokens(t.Context(), f.admin)
	if err != nil || len(tokens) != 1 || tokens[0].LastUsed.IsZero() {
		t.Fatalf("tokens: %+v %v", tokens, err)
	}
	if err := f.accounts.RevokeToken(t.Context(), f.admin, tokens[0].ID); err != nil {
		t.Fatal(err)
	}
	expect("revoked", 401, "GET", path, token)
	var locked bool
	for _, e := range f.audit() {
		locked = locked || (e.Action == "agent.sign_in" && e.Detail == "locked" && e.Outcome == audit.Rejected)
		if strings.Contains(fmt.Sprintf("%+v", e), token) {
			t.Error("the token is in the audit log")
		}
	}
	if !locked {
		t.Error("use of a locked token is not recorded")
	}
}

func (f *fixture) agentToken() string {
	f.t.Helper()
	owner := f.account("owner@example.com", domain.RoleAdmin)
	return f.token(owner, false, domain.LibraryView, domain.Sort, domain.Download, domain.Wish)
}

func wait(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 400 {
		if ok() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("never happens: " + what)
}

func TestProgramLoadsARelease(t *testing.T) {
	f := newFixture(t, 0)
	token := f.agentToken()
	session := f.connect(token)
	var all strings.Builder
	use := func(name string, args map[string]any) map[string]any {
		t.Helper()
		out, isError := call(t, session, name, args)
		raw, _ := json.Marshal(out)
		all.Write(raw)
		if isError {
			t.Fatalf("%s: %s", name, raw)
		}
		return out
	}
	found := use("search_releases", map[string]any{"type": "movie", "tmdb_id": 1})
	releases := found["releases"].([]any)
	if found["state"] != "done" || len(releases) != 2 {
		t.Fatalf("search: %v", found)
	}
	release := map[string]any{"release_id": releases[0].(map[string]any)["release_id"]}

	safety := func(whatIf, delete bool) {
		t.Helper()
		if _, err := f.cfg.UpdateGlobals(func(c *config.Settings) error {
			c.Safety = config.SafetySettings{WhatIf: whatIf, AgentsMayDelete: delete}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	safety(true, false)
	if out := use("request_download", release); out["executed"] != false || out["reason"] != fileops.WhatIf || out["preview"] == nil || f.sab.Adds != 0 {
		t.Fatalf("preview: %v", out)
	}
	safety(false, false)
	first := use("request_download", release)
	second := use("request_download", release)
	if first["executed"] != true || second["executed"] != false || second["existing"] != true || first["download_id"] != second["download_id"] {
		t.Fatalf("%v, then %v", first, second)
	}
	id := first["download_id"]
	wait(t, "loading", func() bool { return use("download_status", map[string]any{"download_id": id})["job_id"] != nil })
	if queue, _ := f.sab.Jobs(); queue != 1 || f.sab.Adds != 1 {
		t.Fatalf("%d jobs", queue)
	}
	if out := use("control_download", map[string]any{"action": "pause", "download_id": id}); out["changed"] != 1.0 {
		t.Fatalf("pause: %v", out)
	}
	if out := use("get_task", map[string]any{"task_id": first["task_id"]}); out["download_id"] != id {
		t.Fatalf("task: %v", out)
	}
	use("list_downloads", nil)
	use("get_services", nil)
	use("get_overview", nil)
	if out, isError := call(t, session, "preview_removal", map[string]any{"download_ids": []any{id}}); !isError || errorCode(out) != agent.CodeForbidden {
		t.Fatalf("the role for programs can delete: %v", out)
	}

	// Another role may, but only once the setting allows it to programs.
	deleter := f.connect(f.token(f.account("second@example.com", domain.RoleAdmin), false, domain.Modules...))
	session = deleter
	remove := func() map[string]any {
		t.Helper()
		plan := use("preview_removal", map[string]any{"download_ids": []any{id}})
		return use("execute_removal", map[string]any{"plan_id": plan["plan_id"]})
	}
	if out := remove(); out["executed"] != false || out["reason"] != fileops.AgentsMayNotDelete || len(f.sab.Deleted) != 0 {
		t.Fatalf("deleting is off: %v", out)
	}
	safety(false, true)
	if out := remove(); out["executed"] != true || len(f.sab.Deleted) != 1 {
		t.Fatalf("deleting: %v", out)
	}

	seen := map[string]int{}
	for _, e := range f.audit() {
		seen[e.Action+" "+e.Outcome]++
		fmt.Fprintf(&all, "%+v", e)
	}
	for _, want := range []string{"agent.request_download preview", "agent.request_download ok", "agent.preview_removal rejected", "agent.preview_removal preview", "agent.execute_removal preview", "agent.execute_removal ok", "agent.control_download ok"} {
		if seen[want] == 0 {
			t.Errorf("not in the audit log: %s (%v)", want, seen)
		}
	}
	all.WriteString(f.logs.String())
	for _, secret := range []string{fakes.SABKey, fakes.ProwlarrKey, fakes.IndexerKey, "tmdb-secret-key", "protected-", f.prow.URL, f.prow.Files.URL, "/download?", token} {
		if strings.Contains(all.String(), secret) {
			t.Errorf("%q leaked", secret)
		}
	}
}

// addFile stores a file as a scan would.
func (f *fixture) addFile(folder string, hidden bool, name string, title int64) int64 {
	f.t.Helper()
	ctx := f.t.Context()
	folders, err := f.st.Folders(ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	d := domain.Folder{Path: folder, Role: domain.RoleMovies, AdminOnly: hidden}
	if i := slices.IndexFunc(folders, func(d domain.Folder) bool { return d.Path == folder }); i >= 0 {
		d = folders[i]
	} else if d.ID, err = f.st.AddFolder(ctx, d, func([]domain.Folder) error { return nil }); err != nil {
		f.t.Fatal(err)
	}
	parsed := naming.Parse(d.Role, name)
	if err := f.st.SaveSeen(ctx, d, naming.Version, []store.SeenFile{{Path: name, Size: 5e9, ModTime: 1, Name: &parsed}}); err != nil {
		f.t.Fatal(err)
	}
	open, err := f.st.Unexamined(ctx, d.ID, 99)
	if err != nil {
		f.t.Fatal(err)
	}
	u := open[slices.IndexFunc(open, func(u store.Unexamined) bool { return u.Path == name })]
	if err := f.st.SaveTechnical(ctx, u, domain.ProbeOK, "", 99, domain.Technical{Height: 1080, Width: 1920, Duration: 6000, Codec: "h264", Range: domain.RangeSDR}); err != nil {
		f.t.Fatal(err)
	}
	if title != 0 {
		known, err := f.titles.Details(ctx, media.MediaMovie, title)
		if err != nil {
			f.t.Fatal(err)
		}
		if err := f.st.AssignFiles(ctx, known, []store.Assignment{{FileID: u.ID}}); err != nil {
			f.t.Fatal(err)
		}
	}
	if err := f.files.Refresh(ctx); err != nil {
		f.t.Fatal(err)
	}
	return u.ID
}

// Folders only administrators see stay hidden from every program, even from those of
// an administrator.
func TestHiddenFoldersStayHidden(t *testing.T) {
	f := newFixture(t, 0)
	f.addFile("movies", false, "Glasshouse (2015)/Glasshouse (2015).mkv", 1)
	f.addFile("hidden", true, "Glasshouse (2015)/Glasshouse (2015) secret cut.mkv", 1)
	secret := f.addFile("hidden", true, "Concealed (2015)/Concealed (2015).mkv", 2)
	f.prow.Indexers[0].Releases = []string{"Concealed.2015.2160p.WEB.x265-GRP"}
	owner := f.account("owner@example.com", domain.RoleAdmin)
	session := f.connect(f.token(owner, true, domain.Modules...))
	person := domain.UserActor(owner)
	if list, err := f.files.Files(t.Context(), person, inventory.FileQuery{Size: 100}); err != nil || list.Total != 3 {
		t.Fatalf("the owner sees %d files, %v", list.Total, err)
	}
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"get_overview", nil}, {"list_files", nil}, {"list_files", map[string]any{"query": "secret"}}, {"list_variants", nil}, {"list_review_items", nil}, {"list_gaps", nil},
		{"search_titles", nil}, {"search_titles", map[string]any{"query": "Concealed"}}, {"get_title", map[string]any{"type": "movie", "tmdb_id": 1}}, {"get_calendar", nil}, {"list_downloads", nil}, {"list_wishes", nil},
	} {
		out, _ := call(t, session, c.tool, c.args)
		raw, _ := json.Marshal(out)
		for _, word := range []string{"secret cut", "hidden/", "Concealed"} {
			if strings.Contains(string(raw), word) {
				t.Errorf("%s shows %s: %s", c.tool, word, raw)
			}
		}
	}
	if out, _ := call(t, session, "list_files", nil); out["total"] != 1.0 {
		t.Errorf("files: %v", out)
	}
	for tool, args := range map[string]map[string]any{
		"resolve_review_item": {"file_id": secret, "ignore": true},
		"search_releases":     {"type": "movie", "tmdb_id": 2, "file_id": secret},
	} {
		if out, isError := call(t, session, tool, args); !isError || errorCode(out) != agent.CodeNotFound {
			t.Errorf("%s with a hidden file: %v", tool, out)
		}
	}
	// The title itself is public knowledge, so it can be searched for. That it exists
	// here is not.
	out, isError := call(t, session, "search_releases", map[string]any{"type": "movie", "tmdb_id": 2})
	raw, _ := json.Marshal(out)
	if isError || out["purpose"] != "missing" || out["compared_with"] != nil || strings.Contains(string(raw), "saved_bytes") {
		t.Errorf("search reveals the hidden file: %s", raw)
	}
}

func TestAnswersAreCut(t *testing.T) {
	const most = 40_000
	f := newFixture(t, most)
	for i := range 30 {
		f.addFile("movies", false, fmt.Sprintf("%02d %s.mkv", i, strings.Repeat("long name ", 200)), 0)
	}
	token := f.agentToken()
	got, cursor := 0, ""
	for pages := 0; ; pages++ {
		status, body := f.request("GET", Prefix+"/files?limit=5000&cursor="+cursor, token, "")
		if status != 200 || len(body) > most {
			t.Fatalf("%d, %d bytes", status, len(body))
		}
		var out struct {
			Files []any  `json:"files"`
			Total int    `json:"total"`
			Next  string `json:"next_cursor"`
		}
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatal(err)
		}
		got += len(out.Files)
		if cursor = out.Next; cursor == "" {
			if out.Total != 30 || got != 30 || pages < 2 {
				t.Fatalf("%d of %d in %d pages", got, out.Total, pages)
			}
			break
		}
	}
	if status, body := f.request("GET", Prefix+"/files?limit=3", token, ""); status != 200 || strings.Count(body, "file_id") != 3 {
		t.Errorf("limit: %d %s", status, body)
	}
}

func TestUnusableInput(t *testing.T) {
	f := newFixture(t, 0)
	token := f.agentToken()
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/files?limit=many", ""}, {"GET", "/files?limit=-1", ""}, {"GET", "/files?cursor=x", ""}, {"GET", "/files?unknown=1", ""}, {"GET", "/files?sort=evil", ""},
		{"GET", "/titles/person/1", ""}, {"GET", "/titles/movie/x", ""}, {"POST", "/downloads", "{"}, {"POST", "/downloads", "[]"}, {"POST", "/downloads", `{"release_id":"1"}`},
		{"POST", "/downloads", `{"release_id":1,"category":"movies"}`}, {"POST", "/downloads/control", `{"action":"delete","all":true}`}, {"POST", "/downloads/control", `{"action":"pause"}`},
		{"POST", "/downloads/control", `{"action":"pause","all":true,"download_id":1}`}, {"POST", "/downloads", `{"release_id":1}` + strings.Repeat(" ", maxBody)},
	} {
		if status, body := f.request(c.method, Prefix+c.path, token, c.body); status != http.StatusBadRequest {
			t.Errorf("%s %s %.40s: %d %s", c.method, c.path, c.body, status, body)
		}
	}
	if status, _ := f.request("GET", Prefix+"/downloads/"+strconv.Itoa(999), token, ""); status != http.StatusNotFound {
		t.Errorf("unknown download: %d", status)
	}
	if status, _ := f.request("DELETE", Prefix+"/downloads/1", token, ""); status != http.StatusMethodNotAllowed && status != http.StatusNotFound {
		t.Errorf("unknown method: %d", status)
	}
}

func TestToolsCarryHints(t *testing.T) {
	f := newFixture(t, 0)
	tools, err := f.connect(f.agentToken()).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		a := tool.Annotations
		if a == nil || (!a.ReadOnlyHint && a.DestructiveHint == nil) || strings.HasPrefix(tool.Name, "mediamanager") {
			t.Errorf("%s: %+v", tool.Name, a)
		}
		wants := tool.Name == "execute_removal" || tool.Name == "control_download"
		if destructive := a.DestructiveHint != nil && *a.DestructiveHint; destructive != wants {
			t.Errorf("%s is destructive: %v", tool.Name, destructive)
		}
	}
}

func TestOneRequestIsOneCall(t *testing.T) {
	f := newFixture(t, 0)
	token := f.agentToken()
	message := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_overview","arguments":{}}}`
	for body, want := range map[string]int{message: http.StatusOK, " \n[" + message + "," + message + "]": http.StatusBadRequest, "[]": http.StatusBadRequest} {
		status, answer := f.request("POST", "/mcp", token, body, func(r *http.Request) {
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Accept", "application/json, text/event-stream")
		})
		if status != want {
			t.Errorf("%.20s: %d %.200s", body, status, answer)
		}
	}
	s := &server{busy: map[string]int{}}
	var leave []func()
	for range atOnce {
		l, ok := s.enter("a")
		if !ok {
			t.Fatal("refused too early")
		}
		leave = append(leave, l)
	}
	if _, ok := s.enter("a"); ok {
		t.Error("no limit for calls at the same time")
	}
	if _, ok := s.enter("b"); !ok {
		t.Error("one token blocks another")
	}
	leave[0]()
	if _, ok := s.enter("a"); !ok {
		t.Error("still refused")
	}
}
