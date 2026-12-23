package web

import (
	"context"

	"github.com/daknoblo/MediaManager/internal/domain"
)

// Viewer is the signed-in account a page is rendered for. Handlers enforce
// every permission; the templates only hide what the account cannot use.
type Viewer struct {
	User domain.User
	// Emergency marks a session opened with a login link.
	Emergency bool
	// SignOutURL ends a Cloudflare Access session.
	SignOutURL string
	// Waiting counts accounts that need approval, for user managers.
	Waiting int
	// Wishes counts what is new about wishes: requests to decide about and
	// decisions about own ones.
	Wishes int
}

type viewerKey struct{}

// WithViewer attaches the signed-in account to a render context.
func WithViewer(ctx context.Context, v Viewer) context.Context {
	return context.WithValue(ctx, viewerKey{}, v)
}

// ViewerFrom returns the signed-in account of a request context.
func ViewerFrom(ctx context.Context) Viewer {
	v, _ := ctx.Value(viewerKey{}).(Viewer)
	return v
}

func viewer(ctx context.Context) Viewer { return ViewerFrom(ctx) }

// Can reports whether the viewer holds p. Without a viewer nothing is offered.
func Can(ctx context.Context, p domain.Permission) bool {
	return viewer(ctx).User.Can(p)
}

// PermissionKey is the translation key of a permission.
func PermissionKey(p domain.Permission) string { return "perm." + string(p) }

// PermissionPlanned marks permissions whose features do not exist yet.
func PermissionPlanned(p domain.Permission) bool {
	switch p {
	case domain.Delete:
		return true
	default:
		return false
	}
}

// RoleName translates the built-in role names.
func RoleName(t interface{ T(string, ...any) string }, r *domain.Role) string {
	if r == nil {
		return t.T("users.noRole")
	}
	if r.Builtin != "" {
		return t.T("role." + r.Builtin)
	}
	return r.Name
}
