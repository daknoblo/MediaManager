package domain

import (
	"errors"
	"slices"
	"time"
)

// WatchStatus is what a person decided about a title.
type WatchStatus string

const (
	StatusPlanned  WatchStatus = "planned"
	StatusWatching WatchStatus = "watching"
	StatusWatched  WatchStatus = "watched"
	StatusDropped  WatchStatus = "dropped"
)

// WatchStatuses lists every status in display order.
var WatchStatuses = []WatchStatus{StatusWatching, StatusPlanned, StatusWatched, StatusDropped}

// Valid reports whether s is one of the known statuses.
func (s WatchStatus) Valid() bool { return slices.Contains(WatchStatuses, s) }

// ErrForbidden reports an actor without the right to do something.
var ErrForbidden = errors.New("permission denied")

// Approved reports whether the actor is a person with an approved account, or a
// program that acts for one.
func (a Actor) Approved() bool {
	return (a.Type == ActorUser || (a.Type == ActorAgent && a.token != nil)) && a.UserID > 0 && a.user != nil && a.user.Active()
}

// Member reports whether the actor may use the personal lists of an approved
// account: the person, or a program that was explicitly allowed to.
func (a Actor) Member() bool {
	return a.Approved() && (a.Type == ActorUser || a.token.Personal)
}

// Provider is a streaming service or shop in one region. Variants of one
// service, such as a plan with ads, share a group.
type Provider struct {
	Region   string
	ID       int64
	Name     string
	Logo     string
	Priority int
	Movies   bool
	Series   bool
	Group    string // assigned by rule when the service first appeared
	Override string // correction by an administrator, wins over Group
	Active   bool
	SeenAt   time.Time
}

// GroupKey is the group the provider belongs to.
func (p Provider) GroupKey() string {
	if p.Override != "" {
		return p.Override
	}
	return p.Group
}

// ProviderChoice is what a person decided about a group of providers.
type ProviderChoice struct {
	Subscribed bool // pays for it
	Wanted     bool // wants to see its offer
}
