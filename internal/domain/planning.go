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

// Member reports whether the actor is a person with an approved account. Only
// they have personal lists.
func (a Actor) Member() bool {
	return a.Type == ActorUser && a.UserID > 0 && a.user != nil && a.user.Active()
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
