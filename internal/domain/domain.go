// Package domain holds the types shared by the services and the HTTP layer. It
// depends on nothing else in the module.
package domain

import (
	"fmt"
	"slices"
	"time"
)

// Permission is one entry of the fixed list roles are composed from.
type Permission string

const (
	Wish        Permission = "wish"
	WishApprove Permission = "wish.approve"
	LibraryView Permission = "library.view"
	Download    Permission = "download"
	Sort        Permission = "sort"
	Delete      Permission = "delete"
	Settings    Permission = "settings"
	Users       Permission = "users"
)

// Permissions is the complete list in display order.
var Permissions = []Permission{LibraryView, Sort, Download, Delete, Wish, WishApprove, Settings, Users}

// NormalizePermissions drops duplicates, rejects unknown entries and adds the
// permissions others build on. The result follows the order of Permissions.
func NormalizePermissions(in []Permission) ([]Permission, error) {
	set := map[Permission]bool{}
	for _, p := range in {
		if !slices.Contains(Permissions, p) {
			return nil, fmt.Errorf("unknown permission %q", p)
		}
		set[p] = true
	}
	if set[Download] || set[Sort] || set[Delete] {
		set[LibraryView] = true
	}
	out := []Permission{}
	for _, p := range Permissions {
		if set[p] {
			out = append(out, p)
		}
	}
	return out, nil
}

// Built-in role identifiers. Built-in roles cannot be deleted or renamed, and
// the administrator role always holds every permission.
const (
	BuiltinAdmin = "admin"
	BuiltinUser  = "user"
)

// Role is a named set of permissions.
type Role struct {
	ID          int64
	Name        string
	Builtin     string
	Permissions []Permission
	Users       int
}

// Has reports whether the role grants p. Unknown permissions are never granted,
// not even to administrators, so that a missing declaration stays locked.
func (r Role) Has(p Permission) bool {
	return slices.Contains(Permissions, p) &&
		(r.Builtin == BuiltinAdmin || slices.Contains(r.Permissions, p))
}

// User is an account. An account without a role is waiting for approval and
// may do nothing at all.
type User struct {
	ID        int64
	Email     string
	Name      string
	Role      *Role
	Locale    string
	Disabled  bool
	CreatedAt time.Time
	LastSeen  *time.Time
}

// Waiting reports whether an administrator has not assigned a role yet.
func (u User) Waiting() bool { return u.Role == nil }

// Active reports whether the account may use the application at all.
func (u User) Active() bool { return !u.Disabled && u.Role != nil }

// Can reports whether the account holds p.
func (u User) Can(p Permission) bool { return u.Active() && u.Role.Has(p) }

// Actor types recorded in the audit log.
const (
	ActorUser    = "user"
	ActorCLI     = "cli"
	ActorSystem  = "system"
	ActorService = "service"
)

// Actor is whoever performs an operation. Services check its permissions.
type Actor struct {
	Type   string
	UserID int64
	Label  string
	user   *User
}

// UserActor acts with the permissions of u.
func UserActor(u User) Actor {
	return Actor{Type: ActorUser, UserID: u.ID, Label: u.Email, user: &u}
}

// OperatorActor is someone with shell access to the server.
func OperatorActor() Actor { return Actor{Type: ActorCLI, Label: "cli"} }

// SystemActor is the application itself.
func SystemActor() Actor { return Actor{Type: ActorSystem, Label: "system"} }

// Administrator reports whether the actor may manage administrators.
func (a Actor) Administrator() bool {
	switch a.Type {
	case ActorCLI, ActorSystem:
		return true
	default:
		return a.user != nil && a.user.Active() && a.user.Role.Builtin == BuiltinAdmin
	}
}

// Can reports whether the actor holds p. Operators and the system hold all.
func (a Actor) Can(p Permission) bool {
	switch a.Type {
	case ActorCLI, ActorSystem:
		return true
	case ActorUser:
		return a.user != nil && a.user.Can(p)
	default:
		return false
	}
}
