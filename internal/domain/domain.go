// Package domain holds the types shared by the services and the HTTP layer. It
// depends on nothing else in the module.
package domain

import (
	"fmt"
	"slices"
	"time"
)

// Permission is one entry of the fixed list of what accounts may do.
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

// Modules are the permissions that can be switched on for users and tokens. The others
// belong to administrators.
var Modules = []Permission{LibraryView, Sort, Download, Delete, Wish, WishApprove}

// NormalizeModules drops duplicates, rejects everything that is no module and adds the
// modules others build on. The result follows the order of Modules.
func NormalizeModules(in []Permission) ([]Permission, error) {
	set := map[Permission]bool{}
	for _, p := range in {
		if !slices.Contains(Modules, p) {
			return nil, fmt.Errorf("unknown module %q", p)
		}
		set[p] = true
	}
	if slices.ContainsFunc(in, NeedsLibrary) {
		set[LibraryView] = true
	}
	out := []Permission{}
	for _, p := range Modules {
		if set[p] {
			out = append(out, p)
		}
	}
	return out, nil
}

// NeedsLibrary reports whether a module only works together with LibraryView.
func NeedsLibrary(p Permission) bool { return p == Sort || p == Download || p == Delete }

// Role is what an account is. Without one it waits for approval.
type Role string

const (
	RoleNone  Role = ""
	RoleAdmin Role = "admin" // may do everything
	RoleUser  Role = "user"  // planning, and what its modules open
)

// User is an account. An account without a role is waiting for approval and
// may do nothing at all.
type User struct {
	ID        int64
	Email     string
	Name      string
	Role      Role
	Modules   []Permission // of users; administrators need none
	Locale    string
	Disabled  bool
	CreatedAt time.Time
	LastSeen  *time.Time
}

// Waiting reports whether an administrator has not approved the account yet.
func (u User) Waiting() bool { return u.Role != RoleAdmin && u.Role != RoleUser }

// Active reports whether the account may use the application at all.
func (u User) Active() bool { return !u.Disabled && !u.Waiting() }

// Administrator reports whether the account may do everything.
func (u User) Administrator() bool { return u.Active() && u.Role == RoleAdmin }

// Can reports whether the account holds p. Unknown permissions are never granted, not even
// to administrators, so that a missing declaration stays locked.
func (u User) Can(p Permission) bool {
	return u.Administrator() && slices.Contains(Permissions, p) || u.Active() && has(u.Modules, p)
}

func has(modules []Permission, p Permission) bool {
	return slices.Contains(Modules, p) && slices.Contains(modules, p)
}

// Actor types recorded in the audit log.
const (
	ActorUser    = "user"
	ActorCLI     = "cli"
	ActorSystem  = "system"
	ActorService = "service"
	ActorAgent   = "agent"
	ActorAnyone  = "anyone"
)

// Token gives a program access. It acts for its owner, but only with modules that both the
// owner and the token have.
type Token struct {
	ID      int64
	Name    string
	UserID  int64
	Modules []Permission
	// Personal also opens history, lists and suggestions of the owner.
	Personal  bool
	CreatedAt time.Time
	LastUsed  time.Time
}

// Actor is whoever performs an operation. Services check its permissions.
type Actor struct {
	Type   string
	UserID int64
	Label  string
	user   *User
	token  *Token
}

// UserActor acts with the permissions of u.
func UserActor(u User) Actor {
	return Actor{Type: ActorUser, UserID: u.ID, Label: u.Email, user: &u}
}

// AgentActor is a program that uses a token of u.
func AgentActor(u User, t Token) Actor {
	return Actor{Type: ActorAgent, UserID: u.ID, Label: t.Name + " (" + u.Email + ")", user: &u, token: &t}
}

// Agent returns the name of the token, or an empty string for everybody else.
func (a Actor) Agent() string {
	if a.Type != ActorAgent || a.token == nil {
		return ""
	}
	return a.token.Name
}

// TokenID returns the number of the token, or 0 for everybody else.
func (a Actor) TokenID() int64 {
	if a.Type != ActorAgent || a.token == nil {
		return 0
	}
	return a.token.ID
}

// Key identifies the actor across requests.
func (a Actor) Key() string {
	if a.Type == ActorAgent && a.token != nil {
		return fmt.Sprintf("%s:%d", ActorAgent, a.token.ID)
	}
	return fmt.Sprintf("%s:%d", a.Type, a.UserID)
}

// OperatorActor is someone with shell access to the server.
func OperatorActor() Actor { return Actor{Type: ActorCLI, Label: "cli"} }

// SystemActor is the application itself.
func SystemActor() Actor { return Actor{Type: ActorSystem, Label: "system"} }

// AnyoneActor sees the library the way everybody with that permission does, without
// what is hidden, and may do nothing.
func AnyoneActor() Actor { return Actor{Type: ActorAnyone, Label: ActorAnyone} }

// Administrator reports whether the actor may manage administrators and see what is
// hidden from everybody else. A program never may, whoever its token belongs to.
func (a Actor) Administrator() bool {
	switch a.Type {
	case ActorCLI, ActorSystem:
		return true
	case ActorUser:
		return a.user != nil && a.user.Administrator()
	default:
		return false
	}
}

// Can reports whether the actor holds p. Operators and the system hold all.
func (a Actor) Can(p Permission) bool {
	switch a.Type {
	case ActorCLI, ActorSystem:
		return true
	case ActorAnyone:
		return p == LibraryView
	case ActorUser:
		return a.user != nil && a.user.Can(p)
	case ActorAgent:
		// Whoever could change settings or accounts could also lift the limits of
		// programs, so that stays with people: these are no modules.
		return a.user != nil && a.token != nil && a.user.Can(p) && has(a.token.Modules, p)
	default:
		return false
	}
}
