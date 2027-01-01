package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/daknoblo/MediaManager/internal/audit"
	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/logbuf"
	"github.com/daknoblo/MediaManager/internal/media"
)

// headerIdentity signs a request in as the address in X-Test-User.
type headerIdentity struct{}

func (headerIdentity) Authenticate(r *http.Request) (auth.Identity, error) {
	switch email := r.Header.Get("X-Test-User"); email {
	case "":
		return auth.Identity{}, auth.ErrNoCredentials
	case "invalid":
		return auth.Identity{}, auth.ErrInvalidToken
	case "service":
		return auth.Identity{}, &auth.ServiceTokenError{ClientID: "client.access"}
	default:
		return auth.Identity{Email: email}, nil
	}
}

type accessFixture struct {
	*Server
	handler http.Handler
	admin   domain.Actor
}

func newAccessFixture(t *testing.T) *accessFixture {
	t.Helper()
	s := featureServer(t)
	s.logs = logbuf.New(10)
	s.WithAccess(testAccess(t, s, headerIdentity{}))
	u, err := testStore(s).UserByEmail(t.Context(), testAdmin)
	if err != nil {
		t.Fatal(err)
	}
	return &accessFixture{Server: s, handler: s.Handler(), admin: domain.UserActor(u)}
}

func (f *accessFixture) account(t *testing.T, email string, modules ...domain.Permission) domain.User {
	t.Helper()
	if err := f.access.Gate.Accounts.AddUser(t.Context(), f.admin, email, domain.UserChange{Role: domain.RoleUser, Modules: modules}); err != nil {
		t.Fatal(err)
	}
	u, err := testStore(f.Server).UserByEmail(t.Context(), email)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func (f *accessFixture) send(method, target, user string, form url.Values, change ...func(*http.Request)) *httptest.ResponseRecorder {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	r := httptest.NewRequest(method, target, body)
	r.Host = "media.example.com"
	if user != "" {
		r.Header.Set("X-Test-User", user)
	} else {
		r.Host = "127.0.0.1:8080"
	}
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for _, c := range change {
		c(r)
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	return w
}

func (f *accessFixture) audited(t *testing.T) []domain.AuditEntry {
	t.Helper()
	entries, err := f.access.Audit.Entries(t.Context(), 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func splitPattern(rt route) (method, path string) {
	method, path, _ = strings.Cut(rt.pattern, " ")
	path = strings.NewReplacer("{$}", "", "{id}", "1", "{job}", "scan", "{kind}", "movie").Replace(path)
	return method, path
}

func TestEveryRouteDeclaresItsRight(t *testing.T) {
	f := newAccessFixture(t)
	public := []string{"GET /static/", "GET /healthz", "GET /auth/link"}
	for _, rt := range f.routes() {
		method, _ := splitPattern(rt)
		switch {
		case rt.access == accessPublic:
			if !slices.Contains(public, rt.pattern) {
				t.Errorf("%s is public", rt.pattern)
			}
		case rt.access != accessMember && rt.access != accessAdmin && !slices.Contains(domain.Permissions, rt.access):
			t.Errorf("%s declares no known right: %q", rt.pattern, rt.access)
		}
		if method != http.MethodGet && rt.action == "" {
			t.Errorf("%s changes something without an audit action", rt.pattern)
		}
	}

	// The table is only complete while nothing is registered next to it.
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	registered := regexp.MustCompile(`\.Handle(Func)?\(`)
	found := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		found += len(registered.FindAll(source, -1))
	}
	if found != 1 {
		t.Errorf("%d handler registrations; routes() must be the only source", found)
	}
}

// TestRightsMatrix sends every route through the guard for every kind of
// account. The handlers are replaced, so only the decision is under test.
func TestRightsMatrix(t *testing.T) {
	f := newAccessFixture(t)
	accounts := f.access.Gate.Accounts
	type subject struct {
		email  string
		grants func(domain.Permission) bool
	}
	subjects := []subject{
		{testAdmin, func(domain.Permission) bool { return true }},
		{"unknown@example.com", func(domain.Permission) bool { return false }},
	}
	disabled := f.account(t, "disabled@example.com")
	if err := accounts.UpdateUser(t.Context(), f.admin, disabled.ID, domain.UserChange{Role: domain.RoleAdmin, Disabled: true}); err != nil {
		t.Fatal(err)
	}
	subjects = append(subjects, subject{disabled.Email, func(domain.Permission) bool { return false }})
	f.account(t, "user@example.com")
	subjects = append(subjects, subject{"user@example.com", func(p domain.Permission) bool { return p == accessMember }})
	for _, off := range domain.Modules {
		rest := slices.DeleteFunc(slices.Clone(domain.Modules), func(p domain.Permission) bool {
			return p == off || off == domain.LibraryView && domain.NeedsLibrary(p)
		})
		email := "not-" + string(off) + "@example.com"
		f.account(t, email, rest...)
		subjects = append(subjects, subject{email, func(p domain.Permission) bool {
			return p == accessMember || slices.Contains(rest, p)
		}})
	}
	for _, held := range domain.Modules {
		email := string(held) + "@example.com"
		implied := f.account(t, email, held).Modules
		subjects = append(subjects, subject{email, func(p domain.Permission) bool {
			return p == accessMember || slices.Contains(implied, p)
		}})
	}

	undeclared := route{pattern: "GET /undeclared"}
	for _, rt := range append(f.routes(), undeclared) {
		if rt.access == accessPublic {
			continue
		}
		reached := false
		rt.handler = func(w http.ResponseWriter, _ *http.Request) { reached = true }
		guarded := f.guard(rt)
		method, path := splitPattern(rt)
		for _, sub := range subjects {
			reached = false
			r := httptest.NewRequest(method, path, nil)
			r.Header.Set("X-Test-User", sub.email)
			w := httptest.NewRecorder()
			guarded.ServeHTTP(w, r)
			want := sub.grants(rt.access) && rt.access != ""
			if reached != want || (!want && w.Code != http.StatusForbidden) {
				t.Errorf("%s as %s: reached=%v status=%d, want reached=%v", rt.pattern, sub.email, reached, w.Code, want)
			}
		}
		for _, sender := range []string{"", "invalid"} {
			reached = false
			r := httptest.NewRequest(method, path, nil)
			r.Host = "127.0.0.1"
			r.Header.Set("X-Test-User", sender)
			w := httptest.NewRecorder()
			guarded.ServeHTTP(w, r)
			if reached || w.Code != http.StatusUnauthorized {
				t.Errorf("%s without sign-in (%q): reached=%v status=%d", rt.pattern, sender, reached, w.Code)
			}
		}
	}
}

// A module works from the next request on, and ends as fast.
func TestModulesApplyAtOnce(t *testing.T) {
	f := newAccessFixture(t)
	const who = "user@example.com"
	path := "/users/" + strconv.FormatInt(f.account(t, who).ID, 10)
	for _, step := range []struct {
		module, page, link string
	}{{"sort", "/intake", "/files"}, {"download", "/releases", "/improvements"}, {"wish", "/wishes", "/wishes"}} {
		for _, on := range []bool{true, false} {
			form := url.Values{"role": {"user"}}
			if on {
				form.Set("module", step.module) // the server adds the library
			}
			if w := f.send("POST", path, testAdmin, form); w.Header().Get("Location") != "/users?done=1" {
				t.Fatalf("%s: %d %s", step.module, w.Code, w.Header().Get("Location"))
			}
			if step.page != "/wishes" { // whose page also tells about own old wishes
				if w := f.send("GET", step.page, who, nil); (w.Code == http.StatusOK) != on {
					t.Errorf("%s %v: %s is %d", step.module, on, step.page, w.Code)
				}
			}
			if menu := f.send("GET", "/profile", who, nil).Body.String(); strings.Contains(menu, `href="`+step.link+`"`) != on {
				t.Errorf("%s %v: the menu is wrong", step.module, on)
			}
		}
	}
	for _, form := range []url.Values{{"role": {"user"}, "module": {"settings"}}, {"role": {"user"}, "module": {"users"}}, {"role": {"owner"}}, {}} {
		if w := f.send("POST", path, testAdmin, form); w.Header().Get("Location") != "/users?error=invalid" {
			t.Errorf("%v: %d %s", form, w.Code, w.Header().Get("Location"))
		}
	}
	for _, old := range []string{"/roles", "/roles/1", "/roles/1/delete"} {
		if w := f.send("POST", old, testAdmin, url.Values{"name": {"x"}}); w.Code != http.StatusNotFound && w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: %d", old, w.Code)
		}
	}
}

// Somebody unwanted can be locked out without being approved for a moment.
func TestWaitingAccountsAreLockedWithoutApproval(t *testing.T) {
	f := newAccessFixture(t)
	const who = "stranger@example.com"
	f.send("GET", "/", who, nil)
	state := func() domain.User {
		t.Helper()
		u, err := testStore(f.Server).UserByEmail(t.Context(), who)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	path := "/users/" + strconv.FormatInt(state().ID, 10)
	if html := f.send("GET", "/users", testAdmin, nil).Body.String(); !strings.Contains(html, f.catalog.For("en").T("users.lock")) {
		t.Error("the page does not offer it")
	}
	f.send("POST", path, testAdmin, url.Values{"disabled": {"yes"}})
	if u := state(); !u.Disabled || !u.Waiting() {
		t.Fatalf("%+v", u)
	}
	f.send("POST", path, testAdmin, url.Values{})
	if u := state(); u.Disabled || !u.Waiting() {
		t.Fatalf("%+v", u)
	}
}

func TestUserRoleOpensPlanningOnly(t *testing.T) {
	f := newAccessFixture(t)
	f.account(t, "user@example.com")
	for _, path := range []string{"/", "/watchlist", "/calendar", "/discover", "/providers", "/library", "/suggestions", "/collection", "/about", "/profile"} {
		w := f.send("GET", path, "user@example.com", nil)
		if w.Code != http.StatusOK {
			t.Errorf("%s: %d", path, w.Code)
		}
		for _, link := range []string{`href="/settings"`, `href="/users"`, `href="/logs"`, `href="/stats"`, `href="/gaps"`, `href="/audit"`} {
			if strings.Contains(w.Body.String(), link) {
				t.Errorf("%s offers %s", path, link)
			}
		}
	}
	for _, path := range []string{"/settings", "/users", "/audit", "/export/settings", "/stats", "/stats/storage", "/stats/storage/import", "/gaps", "/files", "/files/1", "/files/review", "/versions", "/folders", "/quality"} {
		if w := f.send("GET", path, "user@example.com", nil); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}

func TestSetupPageWithoutConfiguration(t *testing.T) {
	f := newAccessFixture(t)
	f.access.Gate.Authenticator = nil
	f.access.Gate.Problems = []string{"MM_ACCESS_AUD"}
	for _, path := range []string{"/", "/settings", "/users", "/export/settings"} {
		w := f.send("GET", path, testAdmin, nil)
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "MM_ACCESS_AUD") {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	if w := f.send("POST", "/settings/reset", testAdmin, url.Values{"scope": {"factory"}}); w.Code != http.StatusServiceUnavailable {
		t.Errorf("reset without configuration: %d", w.Code)
	}
	if w := f.send("GET", "/healthz", "", nil); w.Code != http.StatusOK {
		t.Errorf("health check: %d", w.Code)
	}
}

func TestUnexpectedHostIsRefused(t *testing.T) {
	f := newAccessFixture(t)
	w := f.send("POST", "/settings/reset", "", url.Values{"scope": {"factory"}}, func(r *http.Request) { r.Host = "rebind.example.com" })
	if w.Code != http.StatusMisdirectedRequest {
		t.Fatalf("status %d", w.Code)
	}
}

func TestServiceTokenGetsNoAccount(t *testing.T) {
	f := newAccessFixture(t)
	if w := f.send("GET", "/", "service", nil); w.Code != http.StatusForbidden {
		t.Fatalf("status %d", w.Code)
	}
	users, err := testStore(f.Server).Users(t.Context())
	if err != nil || len(users) != 1 {
		t.Fatalf("accounts after a service token: %d, %v", len(users), err)
	}
	if e := f.audited(t)[0]; e.Action != "auth.service_token" || e.ActorID != "client.access" || e.Outcome != audit.Rejected {
		t.Fatalf("unexpected audit entry %+v", e)
	}
}

func TestLastAdminIsProtectedInTheInterface(t *testing.T) {
	f := newAccessFixture(t)
	path := "/users/" + strconv.FormatInt(f.admin.UserID, 10)
	for target, form := range map[string]url.Values{
		path:             {"role": {"user"}},
		path + "/delete": {"confirm": {"yes"}},
	} {
		w := f.send("POST", target, testAdmin, form)
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/users?error=lastAdmin" {
			t.Errorf("%s: %d %s", target, w.Code, w.Header().Get("Location"))
		}
	}
	e := f.audited(t)[0]
	if e.Outcome != audit.Rejected || e.Detail != "lastAdmin" || e.ObjectID == "" {
		t.Errorf("unexpected audit entry %+v", e)
	}
}

func TestLoginLinkSignsInOnTheDirectPort(t *testing.T) {
	f := newAccessFixture(t)
	link := func() string {
		t.Helper()
		token, err := f.access.Gate.Accounts.CreateLoginLink(context.Background(), testAdmin)
		if err != nil {
			t.Fatal(err)
		}
		return "/auth/link?token=" + token
	}
	target := link()
	if w := f.send("GET", target, "", nil, func(r *http.Request) { r.Header.Set("Cf-Ray", "x") }); w.Code != http.StatusForbidden {
		t.Fatalf("through Cloudflare: %d", w.Code)
	}
	if w := f.send("GET", target, "", nil, func(r *http.Request) { r.Host = "rebind.example.com" }); w.Code != http.StatusMisdirectedRequest {
		t.Fatalf("rebound host: %d", w.Code)
	}
	w := f.send("GET", target, "", nil)
	cookies := w.Result().Cookies()
	if w.Code != http.StatusSeeOther || len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteLaxMode {
		t.Fatalf("redeem: %d %v", w.Code, cookies)
	}
	withCookie := func(r *http.Request) { r.AddCookie(cookies[0]) }
	if w := f.send("GET", "/users", "", nil, withCookie); w.Code != http.StatusOK {
		t.Fatalf("users page with the session: %d", w.Code)
	}
	if w := f.send("GET", target, "", nil); w.Code != http.StatusForbidden || len(w.Result().Cookies()) != 0 {
		t.Fatalf("second use: %d", w.Code)
	}
	if w := f.send("POST", "/auth/logout", "", url.Values{}, withCookie); w.Code != http.StatusSeeOther {
		t.Fatalf("sign out: %d", w.Code)
	}
	if w := f.send("GET", "/users", "", nil, withCookie); w.Code != http.StatusUnauthorized {
		t.Fatalf("after signing out: %d", w.Code)
	}
}

func TestCrossSiteFormsAreRefused(t *testing.T) {
	f := newAccessFixture(t)
	w := f.send("POST", "/users", testAdmin, url.Values{"email": {"new@example.com"}}, func(r *http.Request) {
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		r.Header.Set("Origin", "https://attacker.example.com")
	})
	if w.Code != http.StatusForbidden {
		t.Fatalf("status %d", w.Code)
	}
	if _, err := testStore(f.Server).UserByEmail(t.Context(), "new@example.com"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("the account was created: %v", err)
	}
}

func TestAuditRecordsWhoDidWhat(t *testing.T) {
	f := newAccessFixture(t)
	f.account(t, "user@example.com")
	const secret = "test-key-that-must-not-be-logged"
	f.send("POST", "/users", testAdmin, url.Values{"email": {"new@example.com"}, "role": {"user"}})
	f.send("POST", "/settings", testAdmin, url.Values{"tab": {"metadata"}, "tmdb_api_key": {secret}, "scan_rate": {"1"}},
		func(r *http.Request) { r.Header.Set("HX-Request", "true") })
	f.send("POST", "/settings", testAdmin, url.Values{"tab": {"metadata"}, "scan_rate": {"fast"}})
	f.send("GET", "/export/settings", testAdmin, nil)
	f.send("GET", "/export/settings", "user@example.com", nil)
	f.send("POST", "/collection/remove", "user@example.com", url.Values{"kind": {"MOVIE"}, "id": {"42"}})

	type line struct{ actor, action, object, outcome string }
	var got []line
	for _, e := range f.audited(t) {
		if strings.Contains(e.Detail+e.ObjectID, secret) {
			t.Error("the audit log contains a secret")
		}
		got = append(got, line{e.ActorID, e.Action, e.ObjectType + " " + e.ObjectID, e.Outcome})
	}
	created, err := testStore(f.Server).UserByEmail(t.Context(), "new@example.com")
	if err != nil {
		t.Fatal(err)
	}
	want := []line{ // newest first
		{"user@example.com", "collection.remove", "movie 42", audit.Rejected},
		{"user@example.com", "export.settings", " ", audit.Rejected},
		{testAdmin, "export.settings", " ", audit.OK},
		{testAdmin, "settings.save", "section metadata", audit.Rejected},
		{testAdmin, "settings.save", "section metadata", audit.OK},
		{testAdmin, "user.create", "user " + strconv.FormatInt(created.ID, 10), audit.OK},
	}
	if len(got) < len(want) || !slices.Equal(got[:len(want)], want) {
		t.Fatalf("got  %v\nwant %v", got, want)
	}
}

func TestStartingScansDoesNotRevealConnections(t *testing.T) {
	f := newAccessFixture(t)
	if err := f.cfg.AddSource(config.Source{ID: "living-room", Type: media.Jellyfin, Name: "Living room", Enabled: true,
		Jellyfin: config.JellyfinSettings{URL: "https://jellyfin.example.com", APIKey: "fake"}}); err != nil {
		t.Fatal(err)
	}
	f.account(t, "scanner@example.com", domain.Sort)
	for source, want := range map[string]int{"living-room": http.StatusSeeOther, "unknown": http.StatusConflict} {
		w := f.send("POST", "/sources/"+source+"/scan", "scanner@example.com", url.Values{})
		if w.Code != want || strings.Contains(w.Body.String(), "jellyfin.example.com") {
			t.Errorf("%s: status %d, want %d without connection details", source, w.Code, want)
		}
	}
	if w := f.send("POST", "/sources/living-room/scan", testAdmin, url.Values{}); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "jellyfin.example.com") {
		t.Errorf("administrator: status %d", w.Code)
	}
}

func TestStrangersCannotFloodTheLog(t *testing.T) {
	f := newAccessFixture(t)
	logs := logbuf.New(300)
	f.log = slog.New(logbuf.NewHandler(slog.NewTextHandler(io.Discard, nil), logs))
	huge := strings.Repeat("a", 60<<10) + ".example.com"
	for range 50 {
		if w := f.send("GET", "/", "", nil, func(r *http.Request) { r.Host = huge }); w.Code != http.StatusMisdirectedRequest {
			t.Fatalf("status %d", w.Code)
		}
		f.send("GET", "/", "invalid", nil)
	}
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	for range 50 {
		f.send("GET", "/auth/link?token=x", "", nil, func(r *http.Request) { *r = *r.WithContext(gone) })
	}
	size := 0
	for _, e := range logs.Entries() {
		size += len(e.Message)
	}
	if n := len(logs.Entries()); n != 2 || size > 2000 {
		t.Fatalf("%d entries with %d bytes from refused requests", n, size)
	}
}

func TestAuditLogCannotBeFlushedByMembers(t *testing.T) {
	f := newAccessFixture(t)
	f.account(t, "user@example.com")
	before := len(f.audited(t))
	for i := range 60 {
		f.send("POST", "/profile", "user@example.com", url.Values{"locale": {[]string{"de", "en", "de"}[i%3]}})
		f.send("POST", "/collection/remove", "user@example.com", url.Values{"kind": {"movie"}, "id": {strconv.Itoa(i)}})
	}
	// One profile change, five refusals and the note that more were left out.
	if added := len(f.audited(t)) - before; added != 7 {
		t.Fatalf("one member added %d entries", added)
	}
	f.send("POST", "/settings/reset", "user@example.com", url.Values{"scope": {"factory"}})
	if e := f.audited(t)[0]; e.Action != "data.reset" || e.Outcome != audit.Rejected {
		t.Fatalf("a refused reset is hidden behind other refusals: %+v", e)
	}

	for i := range auditPageSize {
		f.access.Audit.Record(t.Context(), domain.SystemActor(), audit.Event{Action: "filler", ObjectID: strconv.Itoa(i)})
	}
	first := f.send("GET", "/audit", testAdmin, nil).Body.String()
	older := regexp.MustCompile(`/audit\?before=\d+`).FindString(first)
	if older == "" || strings.Contains(first, "user@example.com") {
		t.Fatal("older entries are not on a second page")
	}
	if second := f.send("GET", older, testAdmin, nil).Body.String(); !strings.Contains(second, "user@example.com") {
		t.Fatal("older entries cannot be reached")
	}
}

func TestMembersCannotSpendSharedRequestBudgets(t *testing.T) {
	f := newAccessFixture(t)
	f.account(t, "user@example.com")
	settings := f.cfg.Get()
	settings.Scan.TMDBRateLimitRPS = 50
	if err := f.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int64
	old := http.DefaultTransport
	http.DefaultTransport = suggestionCacheTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"results":[]}`)), Request: r}, nil
	})
	defer func() { http.DefaultTransport = old }()

	f.send("GET", "/collection?q=title", "user@example.com", nil)
	if n := calls.Load(); n != 0 {
		t.Fatalf("a search without the right to add titles caused %d requests", n)
	}
	f.suggest.Generate()
	waitSuggestionRefresh(t, f.suggest)
	first := f.suggest.LastAttempt()
	for _, step := range []struct {
		user  string
		fresh bool
	}{{"user@example.com", false}, {testAdmin, true}} {
		f.send("POST", "/suggestions/generate", step.user, url.Values{})
		waitSuggestionRefresh(t, f.suggest)
		if renewed := !f.suggest.LastAttempt().Equal(first); renewed != step.fresh {
			t.Errorf("%s renewed recent suggestions: %v", step.user, renewed)
		}
	}
}
