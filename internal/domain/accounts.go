package domain

import (
	"errors"
	"time"
)

// Reasons an account or role change is refused.
var (
	// ErrNotFound means the account, role or token does not exist.
	ErrNotFound = errors.New("not found")
	// ErrDuplicate means the email address or role name is already taken.
	ErrDuplicate = errors.New("already exists")
	// ErrLastAdmin protects against removing the last active administrator.
	ErrLastAdmin = errors.New("at least one active administrator must remain")
	// ErrRoleInUse means accounts or tokens still use the role.
	ErrRoleInUse = errors.New("the role is still assigned to accounts")
	// ErrBuiltinRole means the role cannot be changed that way.
	ErrBuiltinRole = errors.New("built-in roles cannot be changed this way")
)

// UserChange describes the administrative fields of an account.
type UserChange struct {
	Name     string
	RoleID   *int64
	Disabled bool
}

// AuditEntry is one line of the audit log.
type AuditEntry struct {
	ID         int64
	At         time.Time
	ActorType  string
	ActorID    string
	Action     string
	ObjectType string
	ObjectID   string
	Outcome    string
	Detail     string
}
