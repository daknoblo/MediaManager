package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/audit"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/store/storetest"
)

// client is the address httptest requests come from.
const client = "192.0.2.1"

type fixture struct {
	*Accounts
	st    *store.Store
	admin domain.Actor
	clock time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	st, err := store.Open(storetest.At(t, t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	f := &fixture{Accounts: NewAccounts(st, audit.New(st, nil)), st: st, clock: time.Now()}
	f.now = func() time.Time { return f.clock }
	if err := f.EnsureAdmin(t.Context(), "admin@example.com"); err != nil {
		t.Fatal(err)
	}
	f.admin = domain.UserActor(f.user(t, "admin@example.com"))
	return f
}

func (f *fixture) user(t *testing.T, email string) domain.User {
	t.Helper()
	u, err := f.st.UserByEmail(t.Context(), email)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// member adds a user with modules and returns it as an actor.
func (f *fixture) member(t *testing.T, email string, modules ...domain.Permission) domain.Actor {
	t.Helper()
	return f.add(t, email, domain.UserChange{Role: domain.RoleUser, Modules: modules})
}

func (f *fixture) add(t *testing.T, email string, v domain.UserChange) domain.Actor {
	t.Helper()
	if err := f.AddUser(t.Context(), f.admin, email, v); err != nil {
		t.Fatal(err)
	}
	return domain.UserActor(f.user(t, email))
}

func TestUnknownPersonWaitsWithoutAnyRight(t *testing.T) {
	f := newFixture(t)
	for range 2 {
		u, err := f.SignIn(t.Context(), Identity{Email: "new@example.com"})
		if err != nil {
			t.Fatal(err)
		}
		if !u.Waiting() || u.Active() {
			t.Fatalf("new account is active: %+v", u)
		}
		for _, p := range domain.Permissions {
			if u.Can(p) {
				t.Errorf("waiting account may %s", p)
			}
		}
	}
	if n, err := f.Waiting(t.Context()); err != nil || n != 1 {
		t.Fatalf("%d waiting accounts, %v", n, err)
	}
}

func TestLastAdministratorCannotBeRemoved(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	first := f.user(t, "admin@example.com")
	attempts := map[string]func(id int64) error{
		"demote": func(id int64) error {
			return f.UpdateUser(ctx, f.admin, id, domain.UserChange{Role: domain.RoleUser, Modules: domain.Modules})
		},
		"disable": func(id int64) error {
			return f.UpdateUser(ctx, f.admin, id, domain.UserChange{Role: domain.RoleAdmin, Disabled: true})
		},
		"delete":          func(id int64) error { return f.DeleteUser(ctx, f.admin, id) },
		"command line":    func(int64) error { return f.SetRole(ctx, "admin@example.com", domain.RoleUser, nil) },
		"command line -r": func(int64) error { return f.SetRole(ctx, "admin@example.com", domain.RoleNone, nil) },
	}
	for name, try := range attempts {
		if err := try(first.ID); !errors.Is(err, domain.ErrLastAdmin) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A disabled administrator does not count as a second one.
	f.add(t, "second@example.com", domain.UserChange{Role: domain.RoleAdmin})
	second := f.user(t, "second@example.com")
	if err := attempts["disable"](second.ID); err != nil {
		t.Fatal(err)
	}
	if err := attempts["demote"](first.ID); !errors.Is(err, domain.ErrLastAdmin) {
		t.Fatalf("demoted while the other administrator is disabled: %v", err)
	}
	if err := f.SetRole(ctx, "second@example.com", domain.RoleAdmin, nil); err != nil {
		t.Fatal(err)
	}
	if err := attempts["demote"](first.ID); err != nil {
		t.Fatalf("demote with a second active administrator: %v", err)
	}
	if err := f.EnsureAdmin(ctx, "Admin@example.com"); err != nil {
		t.Fatal(err)
	}
	if u := f.user(t, "admin@example.com"); !u.Administrator() {
		t.Fatal("the start did not restore the configured administrator")
	}
}

func TestModuleRules(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	can := func(email string) (out []domain.Permission) {
		t.Helper()
		u := f.user(t, email)
		for _, p := range append(slices.Clone(domain.Permissions), "", "invented") {
			if u.Can(p) {
				out = append(out, p)
			}
		}
		return out
	}
	for name, tc := range map[string]struct{ in, want []domain.Permission }{
		"none":          {},
		"wish":          {[]domain.Permission{domain.Wish}, []domain.Permission{domain.Wish}},
		"sort":          {[]domain.Permission{domain.Sort}, []domain.Permission{domain.LibraryView, domain.Sort}},
		"delete, twice": {[]domain.Permission{domain.Delete, domain.Delete}, []domain.Permission{domain.LibraryView, domain.Delete}},
		"everything":    {domain.Modules, domain.Modules},
	} {
		email := strings.ReplaceAll(name, ", ", "-") + "@example.com"
		f.member(t, email, tc.in...)
		if got := can(email); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
	id := f.user(t, "wish@example.com").ID
	for name, v := range map[string]domain.UserChange{
		"settings":     {Role: domain.RoleUser, Modules: []domain.Permission{domain.Settings}},
		"accounts":     {Role: domain.RoleUser, Modules: []domain.Permission{domain.Wish, domain.Users}},
		"invented":     {Role: domain.RoleUser, Modules: []domain.Permission{"root"}},
		"unknown role": {Role: "owner"},
		"no role":      {},
	} {
		if err := f.UpdateUser(ctx, f.admin, id, v); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := can("wish@example.com"); !slices.Equal(got, []domain.Permission{domain.Wish}) {
		t.Errorf("a refused change left %v", got)
	}
	// Modules do not come back when an administrator becomes a user.
	for _, v := range []domain.UserChange{{Role: domain.RoleAdmin, Modules: domain.Modules}, {Role: domain.RoleUser}} {
		if err := f.UpdateUser(ctx, f.admin, id, v); err != nil {
			t.Fatal(err)
		}
	}
	if got := can("wish@example.com"); len(got) != 0 {
		t.Errorf("after being an administrator: %v", got)
	}
}

func TestOnlyAdministratorsManageAccounts(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	user := f.member(t, "user@example.com", domain.Modules...)
	waiting := f.add(t, "waiting@example.com", domain.UserChange{})
	token, err := f.CreateToken(ctx, f.admin, "program", domain.Modules, true)
	if err != nil {
		t.Fatal(err)
	}
	program, err := f.Program(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	admin := domain.UserChange{Role: domain.RoleAdmin}
	for name, who := range map[string]domain.Actor{"user": user, "waiting": waiting, "program of an administrator": program, "nobody": {}} {
		_, list := f.Users(ctx, who)
		_, tokens := f.AllTokens(ctx, who)
		_, create := f.CreateToken(ctx, who, "another", nil, false)
		for what, err := range map[string]error{
			"list": list, "tokens": tokens, "add": f.AddUser(ctx, who, "x@example.com", admin), "delete": f.DeleteUser(ctx, who, user.UserID),
			"promote": f.UpdateUser(ctx, who, user.UserID, admin), "demote": f.UpdateUser(ctx, who, f.admin.UserID, domain.UserChange{Role: domain.RoleUser}),
		} {
			if !errors.Is(err, ErrForbidden) {
				t.Errorf("%s, %s: %v", name, what, err)
			}
		}
		if (create == nil) != (name == "user") {
			t.Errorf("%s creates a token: %v", name, create)
		}
		if err := f.ChangeToken(ctx, who, program.TokenID(), domain.Modules); err == nil {
			t.Errorf("%s changes a token", name)
		}
	}
}

func TestOperatorsSetModules(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	const email = "user@example.com"
	for _, step := range []struct {
		role, list string
		want       []domain.Permission
	}{
		{"User", "", nil},
		{"user", "sort, wish", []domain.Permission{domain.LibraryView, domain.Sort, domain.Wish}},
		{"user", "", []domain.Permission{domain.LibraryView, domain.Sort, domain.Wish}}, // unchanged
		{"user", "none", nil},
		{"admin", "", nil},
		{"none", "", nil},
	} {
		role, err := ParseRole(step.role)
		if err != nil {
			t.Fatal(err)
		}
		var modules []domain.Permission
		if step.list != "" {
			if modules, err = ParseModules(step.list); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.SetRole(ctx, email, role, modules); err != nil {
			t.Fatal(err)
		}
		if u := f.user(t, email); u.Role != role || !slices.Equal(u.Modules, step.want) {
			t.Errorf("%+v: %s %v", step, u.Role, u.Modules)
		}
	}
	if _, err := ParseRole("Curator"); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("an old role: %v", err)
	}
	if _, err := ParseModules("wish,users"); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("accounts as a module: %v", err)
	}
}

func TestLoginLinkWorksOnceAndExpires(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	link := func() string {
		t.Helper()
		token, err := f.CreateLoginLink(ctx, "admin@example.com")
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	redeem := func(token string) (string, bool) {
		t.Helper()
		session, err := f.RedeemLoginLink(ctx, token, client)
		if err != nil && !errors.Is(err, domain.ErrNotFound) {
			t.Fatal(err)
		}
		return session, err == nil
	}

	replaced, token := link(), link()
	if _, ok := redeem(replaced); ok {
		t.Error("an earlier link still works")
	}
	session, ok := redeem(token)
	if !ok {
		t.Fatal("a fresh link was refused")
	}
	if _, ok := redeem(token); ok {
		t.Error("a link worked twice")
	}
	late := link()
	f.clock = f.clock.Add(LoginLinkTTL)
	if _, ok := redeem(late); ok {
		t.Error("an expired link worked")
	}

	if u, err := f.SessionUser(ctx, session, client); err != nil || u.Email != "admin@example.com" {
		t.Fatalf("session: %+v, %v", u, err)
	}
	if _, err := f.SessionUser(ctx, token, client); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("the link token opened a session: %v", err)
	}
	f.clock = f.clock.Add(SessionTTL)
	if _, err := f.SessionUser(ctx, session, client); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("expired session: %v", err)
	}

	if _, err := f.CreateLoginLink(ctx, "nobody@example.com"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("link for an unknown account: %v", err)
	}
	f.add(t, "guest@example.com", domain.UserChange{})
	if _, err := f.CreateLoginLink(ctx, "guest@example.com"); !errors.Is(err, ErrForbidden) {
		t.Errorf("link for a waiting account: %v", err)
	}
}

func TestLosingAccessEndsSessionsAndLinks(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	guest := f.member(t, "guest@example.com")
	user := domain.UserChange{Role: domain.RoleUser}
	open := func() (session, link string) {
		t.Helper()
		token, err := f.CreateLoginLink(ctx, "guest@example.com")
		if err == nil {
			session, err = f.RedeemLoginLink(ctx, token, client)
		}
		if err == nil {
			link, err = f.CreateLoginLink(ctx, "guest@example.com")
		}
		if err != nil {
			t.Fatal(err)
		}
		return session, link
	}
	for name, lock := range map[string]func() error{
		"disabled": func() error {
			return f.UpdateUser(ctx, f.admin, guest.UserID, domain.UserChange{Role: domain.RoleUser, Disabled: true})
		},
		"waiting": func() error { return f.SetRole(ctx, "guest@example.com", domain.RoleNone, nil) },
	} {
		session, link := open()
		if err := lock(); err != nil {
			t.Fatal(err)
		}
		// Restoring the account must not revive what was issued before.
		if err := f.UpdateUser(ctx, f.admin, guest.UserID, user); err != nil {
			t.Fatal(err)
		}
		if _, err := f.SessionUser(ctx, session, client); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("%s: session survived: %v", name, err)
		}
		if _, err := f.RedeemLoginLink(ctx, link, client); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("%s: link survived: %v", name, err)
		}
	}
}

type denyAll struct{}

func (denyAll) Authenticate(*http.Request) (Identity, error) { return Identity{}, ErrNoCredentials }

func TestEmergencySessionsOnlyWorkOnTheDirectPort(t *testing.T) {
	f := newFixture(t)
	token, err := f.CreateLoginLink(context.Background(), "admin@example.com")
	if err != nil {
		t.Fatal(err)
	}
	session, err := f.RedeemLoginLink(context.Background(), token, client)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		host, header, remote string
		configured           bool
		want                 error
	}{
		"direct":                {host: "127.0.0.1:8103", configured: true},
		"without configuration": {host: "127.0.0.1:8103"},
		"through Cloudflare":    {host: "127.0.0.1:8103", header: "Cf-Connecting-Ip", configured: true, want: ErrNoCredentials},
		"another container":     {host: "mediamanager:8080", remote: "192.0.2.77:4000", configured: true, want: ErrNoCredentials},
		"rebound host":          {host: "rebind.example.com", configured: true, want: ErrHost},
	} {
		t.Run(name, func(t *testing.T) {
			gate := &Gate{Accounts: f.Accounts, Hosts: NewHosts(nil, false), Mode: ModeAccess}
			if tc.configured {
				gate.Authenticator = denyAll{}
			}
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.Host = tc.host
			if tc.remote != "" {
				r.RemoteAddr = tc.remote
			}
			r.AddCookie(&http.Cookie{Name: SessionCookie, Value: session})
			if tc.header != "" {
				r.Header.Set(tc.header, "192.0.2.1")
			}
			s, err := gate.Identify(r)
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if err == nil && (!s.Emergency || s.User.Email != "admin@example.com") {
				t.Fatalf("unexpected session %+v", s)
			}
		})
	}
}
