package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/audit"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/store"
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
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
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

func (f *fixture) role(t *testing.T, name string) *int64 {
	t.Helper()
	r, err := f.roleByName(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	return &r.ID
}

func (f *fixture) addRole(t *testing.T, name string, perms ...domain.Permission) *int64 {
	t.Helper()
	if err := f.CreateRole(t.Context(), f.admin, name, perms); err != nil {
		t.Fatal(err)
	}
	return f.role(t, name)
}

// member adds an account with a role and returns it as an actor.
func (f *fixture) member(t *testing.T, email string, role *int64) domain.Actor {
	t.Helper()
	if err := f.AddUser(t.Context(), f.admin, email, "", role); err != nil {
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
	userRole, adminRole := f.role(t, "User"), f.role(t, "Admin")
	attempts := map[string]func(id int64) error{
		"demote":      func(id int64) error { return f.UpdateUser(ctx, f.admin, id, domain.UserChange{RoleID: userRole}) },
		"remove role": func(id int64) error { return f.UpdateUser(ctx, f.admin, id, domain.UserChange{}) },
		"disable": func(id int64) error {
			return f.UpdateUser(ctx, f.admin, id, domain.UserChange{RoleID: adminRole, Disabled: true})
		},
		"delete":          func(id int64) error { return f.DeleteUser(ctx, f.admin, id) },
		"command line":    func(int64) error { return f.SetRole(ctx, "admin@example.com", "User") },
		"command line -r": func(int64) error { return f.SetRole(ctx, "admin@example.com", "none") },
	}
	for name, try := range attempts {
		if err := try(first.ID); !errors.Is(err, domain.ErrLastAdmin) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A disabled administrator does not count as a second one.
	f.member(t, "second@example.com", adminRole)
	second := f.user(t, "second@example.com")
	if err := attempts["disable"](second.ID); err != nil {
		t.Fatal(err)
	}
	if err := attempts["demote"](first.ID); !errors.Is(err, domain.ErrLastAdmin) {
		t.Fatalf("demoted while the other administrator is disabled: %v", err)
	}
	if err := f.SetRole(ctx, "second@example.com", "admin"); err != nil {
		t.Fatal(err)
	}
	if err := attempts["demote"](first.ID); err != nil {
		t.Fatalf("demote with a second active administrator: %v", err)
	}
	if err := f.EnsureAdmin(ctx, "Admin@example.com"); err != nil {
		t.Fatal(err)
	}
	if u := f.user(t, "admin@example.com"); u.Role == nil || u.Role.Builtin != domain.BuiltinAdmin {
		t.Fatal("the start did not restore the configured administrator")
	}
}

func TestRoleRules(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	id := f.addRole(t, "Sorter", domain.Sort)
	roles, err := f.Roles(ctx, f.admin)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range roles {
		if r.Name == "Sorter" && !r.Has(domain.LibraryView) {
			t.Error("sorting does not include viewing the library")
		}
		if r.Has("") || r.Has("invented") {
			t.Errorf("role %s grants an undeclared permission", r.Name)
		}
	}
	worker := f.member(t, "worker@example.com", id)
	for name, tc := range map[string]struct {
		got  error
		want error
	}{
		"change administrator role": {f.UpdateRole(ctx, f.admin, *f.role(t, "Admin"), "Admin", nil), domain.ErrBuiltinRole},
		"rename built-in role":      {f.UpdateRole(ctx, f.admin, *f.role(t, "User"), "Guest", nil), domain.ErrBuiltinRole},
		"delete built-in role":      {f.DeleteRole(ctx, f.admin, *f.role(t, "User")), domain.ErrBuiltinRole},
		"delete assigned role":      {f.DeleteRole(ctx, f.admin, *id), domain.ErrRoleInUse},
		"duplicate name":            {f.CreateRole(ctx, f.admin, "sorter", nil), domain.ErrDuplicate},
		"reserved name":             {f.CreateRole(ctx, f.admin, "None", nil), ErrInvalidInput},
		"unknown permission":        {f.CreateRole(ctx, f.admin, "Odd", []domain.Permission{"root"}), ErrInvalidInput},
		"change built-in rights":    {f.UpdateRole(ctx, f.admin, *f.role(t, "User"), "User", []domain.Permission{domain.Wish}), nil},
		"without permission":        {f.CreateRole(ctx, worker, "Mine", nil), ErrForbidden},
	} {
		if !errors.Is(tc.got, tc.want) {
			t.Errorf("%s: %v, want %v", name, tc.got, tc.want)
		}
	}
	if err := f.DeleteUser(ctx, f.admin, worker.UserID); err != nil {
		t.Fatal(err)
	}
	if err := f.DeleteRole(ctx, f.admin, *id); err != nil {
		t.Fatalf("delete unused role: %v", err)
	}
}

func TestAccountManagersCannotExceedTheirOwnRights(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	managerRole := f.addRole(t, "Manager", domain.Users, domain.LibraryView)
	settingsRole := f.addRole(t, "Operator", domain.Settings)
	viewerRole := f.addRole(t, "Viewer", domain.LibraryView)
	manager := f.member(t, "manager@example.com", managerRole)
	guest := f.member(t, "guest@example.com", nil)
	operator := f.member(t, "operator@example.com", settingsRole)

	for name, err := range map[string]error{
		"make self administrator":  f.UpdateUser(ctx, manager, manager.UserID, domain.UserChange{RoleID: f.role(t, "Admin")}),
		"create administrator":     f.AddUser(ctx, manager, "x@example.com", "", f.role(t, "Admin")),
		"extend own role":          f.UpdateRole(ctx, manager, *managerRole, "Manager", []domain.Permission{domain.Users, domain.Settings}),
		"create stronger role":     f.CreateRole(ctx, manager, "Strong", []domain.Permission{domain.Settings}),
		"weaken stronger role":     f.UpdateRole(ctx, manager, *settingsRole, "Operator", nil),
		"disable stronger account": f.UpdateUser(ctx, manager, operator.UserID, domain.UserChange{RoleID: settingsRole, Disabled: true}),
		"delete administrator":     f.DeleteUser(ctx, manager, f.admin.UserID),
		"delete stronger role":     f.DeleteRole(ctx, manager, *f.addRole(t, "Unused", domain.Settings)),
	} {
		if !errors.Is(err, ErrEscalation) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Even a role with every permission is not the administrator role.
	deputy := f.member(t, "deputy@example.com", f.addRole(t, "Deputy", domain.Permissions...))
	for name, err := range map[string]error{
		"deputy becomes administrator":  f.UpdateUser(ctx, deputy, deputy.UserID, domain.UserChange{RoleID: f.role(t, "Admin")}),
		"deputy deletes administrator":  f.DeleteUser(ctx, deputy, f.admin.UserID),
		"deputy disables administrator": f.UpdateUser(ctx, deputy, f.admin.UserID, domain.UserChange{RoleID: f.role(t, "Admin"), Disabled: true}),
	} {
		if !errors.Is(err, ErrEscalation) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := f.UpdateUser(ctx, manager, guest.UserID, domain.UserChange{RoleID: viewerRole}); err != nil {
		t.Fatalf("approve with an own permission: %v", err)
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
	f.member(t, "guest@example.com", nil)
	if _, err := f.CreateLoginLink(ctx, "guest@example.com"); !errors.Is(err, ErrForbidden) {
		t.Errorf("link for a waiting account: %v", err)
	}
}

func TestLosingAccessEndsSessionsAndLinks(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	role := f.role(t, "User")
	guest := f.member(t, "guest@example.com", role)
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
	for name, change := range map[string]domain.UserChange{"disabled": {RoleID: role, Disabled: true}, "without role": {}} {
		session, link := open()
		if err := f.UpdateUser(ctx, f.admin, guest.UserID, change); err != nil {
			t.Fatal(err)
		}
		// Restoring the account must not revive what was issued before.
		if err := f.UpdateUser(ctx, f.admin, guest.UserID, domain.UserChange{RoleID: role}); err != nil {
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
		"direct":                {host: "127.0.0.1:8090", configured: true},
		"without configuration": {host: "127.0.0.1:8090"},
		"through Cloudflare":    {host: "127.0.0.1:8090", header: "Cf-Connecting-Ip", configured: true, want: ErrNoCredentials},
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
