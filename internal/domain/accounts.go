package domain

import (
	"errors"
	"time"
)

// Reasons an account change is refused.
var (
	// ErrNotFound means the account or token does not exist.
	ErrNotFound = errors.New("not found")
	// ErrDuplicate means the email address or name is already taken.
	ErrDuplicate = errors.New("already exists")
	// ErrLastAdmin protects against removing the last active administrator.
	ErrLastAdmin = errors.New("at least one active administrator must remain")
)

// UserChange describes the administrative fields of an account.
type UserChange struct {
	Name     string
	Role     Role
	Modules  []Permission // of users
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
