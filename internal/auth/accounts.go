package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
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
	// ErrInvalidInput means a name, address, role or module is unusable.
	ErrInvalidInput = errors.New("auth: invalid input")
)

// Accounts manages users, their modules and the emergency sign-in.
type Accounts struct {
	store *store.Store
	audit *audit.Log
	now   func() time.Time
}

// NewAccounts builds the account service.
func NewAccounts(st *store.Store, log *audit.Log) *Accounts {
	return &Accounts{store: st, audit: log, now: time.Now}
}

// ParseRole reads a role as operators write it; "none" is an account that waits.
func ParseRole(name string) (domain.Role, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "admin":
		return domain.RoleAdmin, nil
	case "user":
		return domain.RoleUser, nil
	case "none":
		return domain.RoleNone, nil
	default:
		return domain.RoleNone, fmt.Errorf("%w: unknown role %q, use admin, user or none", ErrInvalidInput, name)
	}
}

// ParseModules reads a list as operators write it, such as "sort,wish"; "none" is an empty
// one.
func ParseModules(list string) ([]domain.Permission, error) {
	var in []domain.Permission
	if strings.EqualFold(strings.TrimSpace(list), "none") {
		return []domain.Permission{}, nil
	}
	for v := range strings.FieldsFuncSeq(list, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		in = append(in, domain.Permission(strings.ToLower(v)))
	}
	out, err := domain.NormalizeModules(in)
	if err != nil {
		return nil, fmt.Errorf("%w: %v; there are %s", ErrInvalidInput, err, join(domain.Modules, ", "))
	}
	return out, nil
}

func join(list []domain.Permission, separator string) string {
	parts := make([]string, len(list))
	for i, p := range list {
		parts[i] = string(p)
	}
	return strings.Join(parts, separator)
}

// standing describes role and modules for the audit log.
func standing(role domain.Role, modules []domain.Permission) string {
	switch role {
	case domain.RoleAdmin:
		return "admin"
	case domain.RoleUser:
		return "user [" + join(modules, " ") + "]"
	default:
		return "waiting"
	}
}

// EnsureAdmin creates the account for email as an active administrator, or
// restores it. It runs at every start with MM_ADMIN_EMAIL.
func (a *Accounts) EnsureAdmin(ctx context.Context, email string) error {
	return a.ensure(ctx, domain.SystemActor(), email, domain.RoleAdmin, nil)
}

// EnsureDevUser prepares the development account with the chosen role and modules.
func (a *Accounts) EnsureDevUser(ctx context.Context, email, role, modules string) error {
	parsed, err := ParseRole(role)
	if err != nil {
		return err
	}
	list, err := ParseModules(modules)
	if err != nil {
		return err
	}
	return a.ensure(ctx, domain.SystemActor(), email, parsed, list)
}

// ensure makes the account for email active with the role, creating it first
// when necessary. Without modules (nil), a user keeps those it has.
func (a *Accounts) ensure(ctx context.Context, actor domain.Actor, email string, role domain.Role, modules []domain.Permission) error {
	email, err := NormalizeEmail(email)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	user, err := a.store.UserByEmail(ctx, email)
	missing := errors.Is(err, domain.ErrNotFound)
	if err != nil && !missing {
		return err
	}
	if role != domain.RoleUser {
		modules = nil
	} else if modules == nil {
		modules = user.Modules
	}
	change := domain.UserChange{Name: user.Name, Role: role, Modules: modules}
	if missing {
		id, err := a.store.CreateUser(ctx, email, change)
		if err != nil {
			return err
		}
		a.record(ctx, actor, "user.create", id, email+" → "+standing(role, modules))
		return nil
	}
	if !user.Disabled && user.Role == role && slices.Equal(user.Modules, modules) {
		return nil
	}
	if err := a.store.UpdateUser(ctx, user.ID, change); err != nil {
		return err
	}
	a.record(ctx, actor, "user.update", user.ID, email+" → "+standing(role, modules))
	return nil
}

func (a *Accounts) record(ctx context.Context, actor domain.Actor, action string, id int64, detail string) {
	a.audit.Record(ctx, actor, audit.Event{Action: action, ObjectType: "user", ObjectID: fmt.Sprint(id), Detail: detail})
}

// SignIn returns the account of a verified identity. Unknown people get an
// account that waits, which may do nothing until an administrator
// approves it.
func (a *Accounts) SignIn(ctx context.Context, id Identity) (domain.User, error) {
	user, err := a.store.UserByEmail(ctx, id.Email)
	if errors.Is(err, domain.ErrNotFound) {
		newID, createErr := a.store.CreateUser(ctx, id.Email, domain.UserChange{})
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

// Users lists every account.
func (a *Accounts) Users(ctx context.Context, actor domain.Actor) ([]domain.User, error) {
	if err := require(actor); err != nil {
		return nil, err
	}
	return a.store.Users(ctx)
}

// checked validates what an administrator entered. Administrators need no modules.
func checked(v domain.UserChange) (domain.UserChange, error) {
	var err error
	if v.Name, err = cleanName(v.Name, 100); err != nil {
		return v, err
	}
	switch v.Role {
	case domain.RoleUser:
		if v.Modules, err = domain.NormalizeModules(v.Modules); err != nil {
			return v, ErrInvalidInput
		}
	case domain.RoleAdmin, domain.RoleNone:
		v.Modules = nil
	default:
		return v, ErrInvalidInput
	}
	return v, nil
}

func cleanName(name string, max int) (string, error) {
	name = strings.TrimSpace(name)
	if len([]rune(name)) > max || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return "", ErrInvalidInput
	}
	return name, nil
}

// AddUser creates an account ahead of its first sign-in.
func (a *Accounts) AddUser(ctx context.Context, actor domain.Actor, email string, v domain.UserChange) error {
	if err := require(actor); err != nil {
		return err
	}
	email, err := NormalizeEmail(email)
	if err != nil {
		return ErrInvalidInput
	}
	if v, err = checked(v); err != nil {
		return err
	}
	id, err := a.store.CreateUser(ctx, email, v)
	if err != nil {
		return err
	}
	a.record(ctx, actor, "user.create", id, email+" → "+standing(v.Role, v.Modules))
	return nil
}

// UpdateUser changes name, role, modules and whether the account is disabled. It takes
// effect with the next request of that person.
func (a *Accounts) UpdateUser(ctx context.Context, actor domain.Actor, id int64, v domain.UserChange) error {
	if err := require(actor); err != nil {
		return err
	}
	v, err := checked(v)
	if err != nil {
		return err
	}
	user, err := a.store.UserByID(ctx, id)
	if err != nil {
		return err
	}
	// A form without a role must not take the access away by accident.
	if v.Role == domain.RoleNone && !user.Waiting() {
		return ErrInvalidInput
	}
	if err := a.store.UpdateUser(ctx, id, v); err != nil {
		return err
	}
	detail := user.Email + " → " + standing(v.Role, v.Modules)
	if v.Disabled {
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
	if err := a.store.DeleteUser(ctx, id); err != nil {
		return err
	}
	a.record(ctx, actor, "user.delete", id, user.Email)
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
// necessary. The account is enabled again. Without modules (nil), a user keeps those it has.
func (a *Accounts) SetRole(ctx context.Context, email string, role domain.Role, modules []domain.Permission) error {
	return a.ensure(ctx, domain.OperatorActor(), email, role, modules)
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
		return "", fmt.Errorf("%w: the account is waiting or disabled; use set-role first", ErrForbidden)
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
