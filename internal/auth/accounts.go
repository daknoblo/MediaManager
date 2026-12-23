package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/daknoblo/MediaManager/internal/audit"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/store"
)

const (
	// LoginLinkTTL is how long an emergency link stays usable.
	LoginLinkTTL = 10 * time.Minute
	// SessionTTL bounds an emergency session.
	SessionTTL = 8 * time.Hour

	touchInterval = 5 * time.Minute
)

var (
	// ErrForbidden means the actor lacks the permission.
	ErrForbidden = errors.New("auth: not permitted")
	// ErrEscalation means the change concerns rights the actor does not hold.
	ErrEscalation = errors.New("auth: only own permissions can be managed")
	// ErrInvalidInput means a name, address or permission is unusable.
	ErrInvalidInput = errors.New("auth: invalid input")
)

// Accounts manages users, roles and the emergency sign-in.
type Accounts struct {
	store *store.Store
	audit *audit.Log
	now   func() time.Time
}

// NewAccounts builds the account service.
func NewAccounts(st *store.Store, log *audit.Log) *Accounts {
	return &Accounts{store: st, audit: log, now: time.Now}
}

func (a *Accounts) roleByName(ctx context.Context, name string) (domain.Role, error) {
	roles, err := a.store.Roles(ctx)
	if err != nil {
		return domain.Role{}, err
	}
	for _, r := range roles {
		if strings.EqualFold(r.Name, name) {
			return r, nil
		}
	}
	return domain.Role{}, fmt.Errorf("role %q: %w", name, domain.ErrNotFound)
}

func (a *Accounts) adminRole(ctx context.Context) (int64, error) {
	roles, err := a.store.Roles(ctx)
	if err != nil {
		return 0, err
	}
	for _, r := range roles {
		if r.Builtin == domain.BuiltinAdmin {
			return r.ID, nil
		}
	}
	return 0, errors.New("auth: administrator role is missing")
}

// EnsureAdmin creates the account for email as an active administrator, or
// restores it. It runs at every start with MM_ADMIN_EMAIL.
func (a *Accounts) EnsureAdmin(ctx context.Context, email string) error {
	roleID, err := a.adminRole(ctx)
	if err != nil {
		return err
	}
	return a.ensure(ctx, domain.SystemActor(), email, &roleID)
}

// EnsureDevUser prepares the development account with the chosen role.
func (a *Accounts) EnsureDevUser(ctx context.Context, email, roleName string) error {
	var roleID *int64
	if !strings.EqualFold(roleName, "none") {
		role, err := a.roleByName(ctx, roleName)
		if err != nil {
			return err
		}
		roleID = &role.ID
	}
	return a.ensure(ctx, domain.SystemActor(), email, roleID)
}

// ensure makes the account for email active with the role, creating it first
// when necessary.
func (a *Accounts) ensure(ctx context.Context, actor domain.Actor, email string, roleID *int64) error {
	email, err := NormalizeEmail(email)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	user, err := a.store.UserByEmail(ctx, email)
	if errors.Is(err, domain.ErrNotFound) {
		id, err := a.store.CreateUser(ctx, email, "", roleID)
		if err != nil {
			return err
		}
		a.record(ctx, actor, "user.create", id, email+" → "+a.roleName(ctx, roleID))
		return nil
	}
	if err != nil {
		return err
	}
	if !user.Disabled && sameRole(user.Role, roleID) {
		return nil
	}
	if err := a.store.UpdateUser(ctx, user.ID, domain.UserChange{Name: user.Name, RoleID: roleID}); err != nil {
		return err
	}
	a.record(ctx, actor, "user.update", user.ID, email+" → "+a.roleName(ctx, roleID))
	return nil
}

func sameRole(role *domain.Role, id *int64) bool {
	if role == nil || id == nil {
		return role == nil && id == nil
	}
	return role.ID == *id
}

func (a *Accounts) roleName(ctx context.Context, id *int64) string {
	if id == nil {
		return "no role"
	}
	roles, err := a.store.Roles(ctx)
	if err == nil {
		for _, r := range roles {
			if r.ID == *id {
				return r.Name
			}
		}
	}
	return fmt.Sprintf("#%d", *id)
}

func (a *Accounts) record(ctx context.Context, actor domain.Actor, action string, id int64, detail string) {
	object := "user"
	if strings.HasPrefix(action, "role.") {
		object = "role"
	}
	a.audit.Record(ctx, actor, audit.Event{Action: action, ObjectType: object, ObjectID: fmt.Sprint(id), Detail: detail})
}

// SignIn returns the account of a verified identity. Unknown people get an
// account without a role, which may do nothing until an administrator
// approves it.
func (a *Accounts) SignIn(ctx context.Context, id Identity) (domain.User, error) {
	user, err := a.store.UserByEmail(ctx, id.Email)
	if errors.Is(err, domain.ErrNotFound) {
		newID, createErr := a.store.CreateUser(ctx, id.Email, "", nil)
		if createErr != nil && !errors.Is(createErr, domain.ErrDuplicate) {
			return domain.User{}, createErr
		}
		if createErr == nil {
			a.record(ctx, domain.SystemActor(), "user.register", newID, id.Email)
		}
		user, err = a.store.UserByEmail(ctx, id.Email)
	}
	if err != nil {
		return domain.User{}, err
	}
	a.touch(ctx, &user)
	return user, nil
}

func (a *Accounts) touch(ctx context.Context, user *domain.User) {
	now := a.now()
	if user.LastSeen != nil && now.Sub(*user.LastSeen) < touchInterval {
		return
	}
	if a.store.TouchUser(ctx, user.ID, now) == nil {
		user.LastSeen = &now
	}
}

func require(actor domain.Actor) error {
	if !actor.Can(domain.Users) {
		return ErrForbidden
	}
	return nil
}

// mayManage keeps account managers from touching rights beyond their own;
// otherwise the permission to manage users would silently be full access.
func mayManage(actor domain.Actor, perms []domain.Permission) error {
	for _, p := range perms {
		if !actor.Can(p) {
			return ErrEscalation
		}
	}
	return nil
}

func (a *Accounts) mayAssign(ctx context.Context, actor domain.Actor, roleID *int64) error {
	if roleID == nil {
		return nil
	}
	roles, err := a.store.Roles(ctx)
	if err != nil {
		return err
	}
	for _, r := range roles {
		if r.ID == *roleID {
			return mayManageRole(actor, r)
		}
	}
	return domain.ErrNotFound
}

func mayManageUser(actor domain.Actor, u domain.User) error {
	if u.Role == nil {
		return nil
	}
	return mayManageRole(actor, *u.Role)
}

func mayManageRole(actor domain.Actor, r domain.Role) error {
	if r.Builtin == domain.BuiltinAdmin && !actor.Administrator() {
		return ErrEscalation
	}
	return mayManage(actor, r.Permissions)
}

// Users lists every account.
func (a *Accounts) Users(ctx context.Context, actor domain.Actor) ([]domain.User, error) {
	if err := require(actor); err != nil {
		return nil, err
	}
	return a.store.Users(ctx)
}

// Roles lists every role.
func (a *Accounts) Roles(ctx context.Context, actor domain.Actor) ([]domain.Role, error) {
	if err := require(actor); err != nil {
		return nil, err
	}
	return a.store.Roles(ctx)
}

func cleanName(name string, max int) (string, error) {
	name = strings.TrimSpace(name)
	if len([]rune(name)) > max || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return "", ErrInvalidInput
	}
	return name, nil
}

// AddUser creates an account ahead of its first sign-in.
func (a *Accounts) AddUser(ctx context.Context, actor domain.Actor, email, name string, roleID *int64) error {
	if err := require(actor); err != nil {
		return err
	}
	email, err := NormalizeEmail(email)
	if err != nil {
		return ErrInvalidInput
	}
	if name, err = cleanName(name, 100); err != nil {
		return err
	}
	if err := a.mayAssign(ctx, actor, roleID); err != nil {
		return err
	}
	id, err := a.store.CreateUser(ctx, email, name, roleID)
	if err != nil {
		return err
	}
	a.record(ctx, actor, "user.create", id, email+" → "+a.roleName(ctx, roleID))
	return nil
}

// UpdateUser changes name, role and whether the account is disabled.
func (a *Accounts) UpdateUser(ctx context.Context, actor domain.Actor, id int64, change domain.UserChange) error {
	if err := require(actor); err != nil {
		return err
	}
	var err error
	if change.Name, err = cleanName(change.Name, 100); err != nil {
		return err
	}
	user, err := a.store.UserByID(ctx, id)
	if err != nil {
		return err
	}
	if err := errors.Join(mayManageUser(actor, user), a.mayAssign(ctx, actor, change.RoleID)); err != nil {
		return err
	}
	if err := a.store.UpdateUser(ctx, id, change); err != nil {
		return err
	}
	detail := user.Email + " → " + a.roleName(ctx, change.RoleID)
	if change.Disabled {
		detail += " (disabled)"
	}
	a.record(ctx, actor, "user.update", id, detail)
	return nil
}

// DeleteUser removes an account. A later sign-in starts over as waiting.
func (a *Accounts) DeleteUser(ctx context.Context, actor domain.Actor, id int64) error {
	if err := require(actor); err != nil {
		return err
	}
	user, err := a.store.UserByID(ctx, id)
	if err != nil {
		return err
	}
	if err := mayManageUser(actor, user); err != nil {
		return err
	}
	if err := a.store.DeleteUser(ctx, id); err != nil {
		return err
	}
	a.record(ctx, actor, "user.delete", id, user.Email)
	return nil
}

func roleInput(name string, perms []domain.Permission) (string, []domain.Permission, error) {
	name, err := cleanName(name, 50)
	if err != nil || name == "" || strings.EqualFold(name, "none") {
		return "", nil, ErrInvalidInput
	}
	perms, err = domain.NormalizePermissions(perms)
	if err != nil {
		return "", nil, ErrInvalidInput
	}
	return name, perms, nil
}

// CreateRole adds a custom role.
func (a *Accounts) CreateRole(ctx context.Context, actor domain.Actor, name string, perms []domain.Permission) error {
	if err := require(actor); err != nil {
		return err
	}
	name, perms, err := roleInput(name, perms)
	if err != nil {
		return err
	}
	if err := mayManage(actor, perms); err != nil {
		return err
	}
	id, err := a.store.CreateRole(ctx, name, perms)
	if err != nil {
		return err
	}
	a.record(ctx, actor, "role.create", id, roleDetail(name, perms))
	return nil
}

// UpdateRole renames a custom role or changes its permissions.
func (a *Accounts) UpdateRole(ctx context.Context, actor domain.Actor, id int64, name string, perms []domain.Permission) error {
	if err := require(actor); err != nil {
		return err
	}
	name, perms, err := roleInput(name, perms)
	if err != nil {
		return err
	}
	if err := errors.Join(mayManage(actor, perms), a.mayAssign(ctx, actor, &id)); err != nil {
		return err
	}
	if err := a.store.UpdateRole(ctx, id, name, perms); err != nil {
		return err
	}
	a.record(ctx, actor, "role.update", id, roleDetail(name, perms))
	return nil
}

func roleDetail(name string, perms []domain.Permission) string {
	parts := make([]string, len(perms))
	for i, p := range perms {
		parts[i] = string(p)
	}
	return name + " [" + strings.Join(parts, " ") + "]"
}

// DeleteRole removes a custom role nobody uses.
func (a *Accounts) DeleteRole(ctx context.Context, actor domain.Actor, id int64) error {
	if err := require(actor); err != nil {
		return err
	}
	if err := a.mayAssign(ctx, actor, &id); err != nil {
		return err
	}
	name := a.roleName(ctx, &id)
	if err := a.store.DeleteRole(ctx, id); err != nil {
		return err
	}
	a.record(ctx, actor, "role.delete", id, name)
	return nil
}

// SetLocale stores the personal interface language; "" follows the default.
func (a *Accounts) SetLocale(ctx context.Context, userID int64, locale string) error {
	switch locale {
	case "", "en", "de":
		return a.store.SetUserLocale(ctx, userID, locale)
	default:
		return ErrInvalidInput
	}
}

// Waiting counts accounts that need approval.
func (a *Accounts) Waiting(ctx context.Context) (int, error) { return a.store.WaitingUsers(ctx) }

// SetRole is the operator's way to give an account a role, creating it when
// necessary. "none" removes the role. The account is enabled again.
func (a *Accounts) SetRole(ctx context.Context, email, roleName string) error {
	var roleID *int64
	if !strings.EqualFold(roleName, "none") {
		role, err := a.roleByName(ctx, roleName)
		if err != nil {
			return err
		}
		roleID = &role.ID
	}
	return a.ensure(ctx, domain.OperatorActor(), email, roleID)
}

// List returns all accounts for the operator.
func (a *Accounts) List(ctx context.Context) ([]domain.User, error) { return a.store.Users(ctx) }

// CreateLoginLink returns a one-time token for an existing account.
func (a *Accounts) CreateLoginLink(ctx context.Context, email string) (string, error) {
	email, err := NormalizeEmail(email)
	if err != nil {
		return "", ErrInvalidInput
	}
	user, err := a.store.UserByEmail(ctx, email)
	if err != nil {
		return "", err
	}
	if !user.Active() {
		return "", fmt.Errorf("%w: the account has no role or is disabled; use set-role first", ErrForbidden)
	}
	token, err := newToken()
	if err != nil {
		return "", err
	}
	if err := a.store.CreateLoginLink(ctx, hashToken(token), user.ID, a.now().Add(LoginLinkTTL)); err != nil {
		return "", err
	}
	a.record(ctx, domain.OperatorActor(), "auth.login_link.create", user.ID, email)
	return token, nil
}

// RedeemLoginLink consumes a link and returns a new session token.
// The session only works from the same client address.
func (a *Accounts) RedeemLoginLink(ctx context.Context, token, client string) (string, error) {
	userID, err := a.store.ConsumeLoginLink(ctx, hashToken(token), a.now())
	if err != nil {
		return "", err
	}
	user, err := a.store.UserByID(ctx, userID)
	if err != nil {
		return "", err
	}
	session, err := newToken()
	if err != nil {
		return "", err
	}
	if err := a.store.CreateSession(ctx, hashToken(session), userID, client, a.now().Add(SessionTTL), a.now()); err != nil {
		return "", err
	}
	a.audit.Record(ctx, domain.UserActor(user), audit.Event{Action: "auth.login_link.use", ObjectType: "user", ObjectID: fmt.Sprint(userID)})
	return session, nil
}

// SessionUser returns the account of a session token presented by client.
func (a *Accounts) SessionUser(ctx context.Context, token, client string) (domain.User, error) {
	user, err := a.store.SessionUser(ctx, hashToken(token), client, a.now())
	if err != nil {
		return user, err
	}
	a.touch(ctx, &user)
	return user, nil
}

// EndSession signs an emergency session out.
func (a *Accounts) EndSession(ctx context.Context, token string) error {
	return a.store.DeleteSession(ctx, hashToken(token))
}

func newToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("auth: generate token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// Tokens have 256 random bits, so a plain hash is enough to store them.
func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
