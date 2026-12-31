package auth

import (
	"context"
	"errors"
	"slices"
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

// TokenModules returns the modules somebody can give an own token: those of the account.
func (a *Accounts) TokenModules(actor domain.Actor) ([]domain.Permission, error) {
	if actor.Type != domain.ActorUser || !actor.Approved() {
		return nil, ErrForbidden
	}
	out := []domain.Permission{}
	for _, p := range domain.Modules {
		if actor.Can(p) {
			out = append(out, p)
		}
	}
	return out, nil
}

func (a *Accounts) tokenInput(actor domain.Actor, modules []domain.Permission) ([]domain.Permission, error) {
	own, err := a.TokenModules(actor)
	if err != nil {
		return nil, err
	}
	if modules, err = domain.NormalizeModules(modules); err != nil {
		return nil, ErrInvalidInput
	}
	for _, p := range modules {
		if !slices.Contains(own, p) {
			return nil, ErrInvalidInput
		}
	}
	return modules, nil
}

// CreateToken gives a program access and returns the token. It cannot be read again.
func (a *Accounts) CreateToken(ctx context.Context, actor domain.Actor, name string, modules []domain.Permission, personal bool) (string, error) {
	modules, err := a.tokenInput(actor, modules)
	if err != nil {
		return "", err
	}
	if name, err = cleanName(name, 50); err != nil || name == "" {
		return "", ErrInvalidInput
	}
	secret, err := newToken()
	if err != nil {
		return "", err
	}
	secret = TokenPrefix + secret
	id, err := a.store.AddToken(ctx, hashToken(secret), domain.Token{Name: name, UserID: actor.UserID, Modules: modules, Personal: personal}, tokensMost)
	if err != nil {
		return "", err
	}
	detail := name + " [" + join(modules, " ") + "]"
	if personal {
		detail += " (personal data)"
	}
	a.recordToken(ctx, actor, "token.create", id, detail)
	return secret, nil
}

// ChangeToken sets the modules of an own token. The program keeps it.
func (a *Accounts) ChangeToken(ctx context.Context, actor domain.Actor, id int64, modules []domain.Permission) error {
	modules, err := a.tokenInput(actor, modules)
	if err != nil {
		return err
	}
	t, err := a.store.Token(ctx, id)
	if err != nil {
		return err
	}
	if t.UserID != actor.UserID {
		return domain.ErrNotFound
	}
	if err := a.store.SetTokenModules(ctx, id, modules); err != nil {
		return err
	}
	a.recordToken(ctx, actor, "token.update", id, t.Name+" ["+join(modules, " ")+"]")
	return nil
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
	if t.UserID != actor.UserID && !actor.Can(domain.Users) {
		return domain.ErrNotFound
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
