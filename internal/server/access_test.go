package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/daknoblo/MediaManager/internal/audit"
	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/logbuf"
	"github.com/daknoblo/MediaManager/internal/store"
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
	u, err := s.store.UserByEmail(t.Context(), testAdmin)
	if err != nil {
		t.Fatal(err)
	}
	return &accessFixture{Server: s, handler: s.Handler(), admin: domain.UserActor(u)}
}

func (f *accessFixture) roleID(t *testing.T, name string) *int64 {
	t.Helper()
	roles, err := f.store.Roles(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range roles {
		if r.Name == name {
			return &r.ID
		}
	}
	t.Fatalf("role %s is missing", name)
	return nil
}

func (f *accessFixture) account(t *testing.T, email string, role *int64) domain.User {
	t.Helper()
	if err := f.access.Gate.Accounts.AddUser(t.Context(), f.admin, email, "", role); err != nil {
		t.Fatal(err)
	}
	u, err := f.store.UserByEmail(t.Context(), email)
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

func (f *accessFixture) audited(t *testing.T) []store.AuditEntry {
	t.Helper()
	entries, err := f.access.Audit.Recent(t.Context(), 100)
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func splitPattern(rt route) (method, path string) {
	method, path, _ = strings.Cut(rt.pattern, " ")
	path = strings.NewReplacer("{$}", "", "{id}", "1", "{job}", "scan").Replace(path)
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
		case rt.access != accessMember && !slices.Contains(domain.Permissions, rt.access):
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
	disabled := f.account(t, "disabled@example.com", f.roleID(t, "User"))
	if err := accounts.UpdateUser(t.Context(), f.admin, disabled.ID, store.UserChange{RoleID: f.roleID(t, "Admin"), Disabled: true}); err != nil {
		t.Fatal(err)
	}
	subjects = append(subjects, subject{disabled.Email, func(domain.Permission) bool { return false }})
	f.account(t, "user@example.com", f.roleID(t, "User"))
	subjects = append(subjects, subject{"user@example.com", func(p domain.Permission) bool { return p == accessMember }})
	for _, held := range domain.Permissions {
		name := "only " + string(held)
		if err := accounts.CreateRole(t.Context(), f.admin, name, []domain.Permission{held}); err != nil {
			t.Fatal(err)
		}
		email := string(held) + "@example.com"
		f.account(t, email, f.roleID(t, name))
		implied, err := domain.NormalizePermissions([]domain.Permission{held})
		if err != nil {
			t.Fatal(err)
		}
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

func TestUserRoleOpensPlanningOnly(t *testing.T) {
	f := newAccessFixture(t)
	f.account(t, "user@example.com", f.roleID(t, "User"))
	if w := f.send("GET", "/", "user@example.com", nil); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/suggestions" {
		t.Errorf("start page: %d %s", w.Code, w.Header().Get("Location"))
	}
	for _, path := range []string{"/suggestions", "/collection", "/about", "/profile"} {
		w := f.send("GET", path, "user@example.com", nil)
		if w.Code != http.StatusOK {
			t.Errorf("%s: %d", path, w.Code)
		}
		for _, link := range []string{`href="/settings"`, `href="/users"`, `href="/logs"`, `href="/stats"`} {
			if strings.Contains(w.Body.String(), link) {
				t.Errorf("%s offers %s", path, link)
			}
		}
	}
	for _, path := range []string{"/settings", "/users", "/audit", "/export/settings", "/stats"} {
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
	users, err := f.store.Users(t.Context())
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
		path:             {"role": {strconv.FormatInt(*f.roleID(t, "User"), 10)}},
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
	if _, err := f.store.UserByEmail(t.Context(), "new@example.com"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the account was created: %v", err)
	}
}

func TestAuditRecordsWhoDidWhat(t *testing.T) {
	f := newAccessFixture(t)
	f.account(t, "user@example.com", f.roleID(t, "User"))
	const secret = "test-key-that-must-not-be-logged"
	f.send("POST", "/users", testAdmin, url.Values{"email": {"new@example.com"}, "role": {""}})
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
	created, err := f.store.UserByEmail(t.Context(), "new@example.com")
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
