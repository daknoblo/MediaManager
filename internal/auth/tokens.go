package auth

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/audit"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/store"
)

// TokenPrefix marks tokens of MediaManager, so that tools looking for leaked secrets
// recognize them.
const TokenPrefix = "mm_"

const (
	tokensMost = 20 // per account
	tokenTouch = time.Minute
)

// ErrTokenLocked reports a known token whose owner may not sign in.
var ErrTokenLocked = errors.New("auth: the account behind the token is not active")

// ErrTooMany reports that an account has as many tokens as allowed.
var ErrTooMany = store.ErrListFull

// TokenRoles returns the roles somebody can give an own token. The permissions of the
// owner are the limit in any case, so this only keeps names of other roles from people
// who do not manage them.
func (a *Accounts) TokenRoles(ctx context.Context, actor domain.Actor) ([]domain.Role, error) {
	if actor.Type != domain.ActorUser || !actor.Approved() {
		return nil, ErrForbidden
	}
	roles, err := a.store.Roles(ctx)
	if err != nil {
		return nil, err
	}
	user, err := a.store.UserByID(ctx, actor.UserID)
	if err != nil {
		return nil, err
	}
	out := []domain.Role{}
	for _, r := range roles {
		if r.Builtin == domain.BuiltinAgent || actor.Can(domain.Users) || (user.Role != nil && user.Role.ID == r.ID) {
			out = append(out, r)
		}
	}
	return out, nil
}

// CreateToken gives a program access and returns the token. It cannot be read again.
func (a *Accounts) CreateToken(ctx context.Context, actor domain.Actor, name string, roleID int64, personal bool) (string, error) {
	roles, err := a.TokenRoles(ctx, actor)
	if err != nil {
		return "", err
	}
	if name, err = cleanName(name, 50); err != nil || name == "" {
		return "", ErrInvalidInput
	}
	var role *domain.Role
	for i := range roles {
		if roles[i].ID == roleID {
			role = &roles[i]
		}
	}
	if role == nil {
		return "", ErrInvalidInput
	}
	secret, err := newToken()
	if err != nil {
		return "", err
	}
	secret = TokenPrefix + secret
	id, err := a.store.AddToken(ctx, hashToken(secret), domain.Token{Name: name, UserID: actor.UserID, Role: *role, Personal: personal}, tokensMost)
	if err != nil {
		return "", err
	}
	detail := name + " [" + role.Name + "]"
	if personal {
		detail += " (personal data)"
	}
	a.recordToken(ctx, actor, "token.create", id, detail)
	return secret, nil
}

func (a *Accounts) recordToken(ctx context.Context, actor domain.Actor, action string, id int64, detail string) {
	a.audit.Record(ctx, actor, audit.Event{Action: action, ObjectType: "token", ObjectID: strconv.FormatInt(id, 10), Detail: detail})
}

// Tokens returns the own tokens.
func (a *Accounts) Tokens(ctx context.Context, actor domain.Actor) ([]domain.Token, error) {
	if actor.Type != domain.ActorUser || !actor.Approved() {
		return nil, ErrForbidden
	}
	return a.store.Tokens(ctx, actor.UserID)
}

// AllTokens returns the tokens of everybody for those who manage accounts.
func (a *Accounts) AllTokens(ctx context.Context, actor domain.Actor) ([]domain.Token, error) {
	if actor.Type != domain.ActorUser || !actor.Can(domain.Users) {
		return nil, ErrForbidden
	}
	return a.store.Tokens(ctx, 0)
}

// RevokeToken ends the access of a program at once: an own token, or any for those
// who manage the account it belongs to.
func (a *Accounts) RevokeToken(ctx context.Context, actor domain.Actor, id int64) error {
	if actor.Type != domain.ActorUser || !actor.Approved() {
		return ErrForbidden
	}
	t, err := a.store.Token(ctx, id)
	if err != nil {
		return err
	}
	if t.UserID != actor.UserID {
		if !actor.Can(domain.Users) {
			return domain.ErrNotFound
		}
		owner, err := a.store.UserByID(ctx, t.UserID)
		if err != nil {
			return err
		}
		if err := mayManageUser(actor, owner); err != nil {
			return err
		}
	}
	if err := a.store.DeleteToken(ctx, id); err != nil {
		return err
	}
	a.recordToken(ctx, actor, "token.revoke", id, t.Name)
	return nil
}

// Program returns who a request with a token acts for. With ErrTokenLocked, the actor
// is known but may do nothing.
func (a *Accounts) Program(ctx context.Context, secret string) (domain.Actor, error) {
	if !strings.HasPrefix(secret, TokenPrefix) || len(secret) > 100 {
		return domain.Actor{}, ErrInvalidToken
	}
	t, err := a.store.TokenByHash(ctx, hashToken(secret))
	if errors.Is(err, domain.ErrNotFound) {
		return domain.Actor{}, ErrInvalidToken
	}
	if err != nil {
		return domain.Actor{}, err
	}
	user, err := a.store.UserByID(ctx, t.UserID)
	if err != nil {
		return domain.Actor{}, err
	}
	actor := domain.AgentActor(user, t)
	if !user.Active() {
		return actor, ErrTokenLocked
	}
	if now := a.now(); now.Sub(t.LastUsed) >= tokenTouch {
		_ = a.store.TouchToken(ctx, t.ID, now)
	}
	return actor, nil
}
