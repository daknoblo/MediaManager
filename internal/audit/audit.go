// Package audit records who changed what. Entries never contain secrets or
// viewing history.
package audit

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/store"
)

// Outcomes of an audited operation.
const (
	OK       = "ok"
	Rejected = "rejected"
	Failed   = "failed"
)

// Event describes one operation.
type Event struct {
	Action     string
	ObjectType string
	ObjectID   string
	Outcome    string
	Detail     string
}

// Log writes and reads the audit trail.
type Log struct {
	store *store.Store
	log   *slog.Logger
	now   func() time.Time

	mu     sync.Mutex
	recent map[string]map[Event]time.Time // per actor
}

// Rejections and routine operations need no special right, so within
// repeatWindow each is recorded once and only distinctPerActor different ones
// per actor. Nobody can push meaningful entries out of the log with them.
const (
	repeatWindow     = 10 * time.Minute
	distinctPerActor = 20
)

// routine lists successful operations open to every approved account.
var routine = map[string]bool{"profile.update": true, "suggestions.generate": true, "auth.logout": true}

func (l *Log) suppressed(actor domain.Actor, e Event) bool {
	if e.Outcome != Rejected && !routine[e.Action] {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for who, events := range l.recent {
		for event, at := range events {
			if now.Sub(at) >= repeatWindow {
				delete(events, event)
			}
		}
		if len(events) == 0 {
			delete(l.recent, who)
		}
	}
	who := actor.Type + " " + actor.Label
	events := l.recent[who]
	if _, found := events[e]; found || len(events) >= distinctPerActor {
		return true
	}
	if events == nil {
		if l.recent == nil {
			l.recent = map[string]map[Event]time.Time{}
		}
		events = map[Event]time.Time{}
		l.recent[who] = events
	}
	events[e] = now
	return false
}

// New builds an audit log on top of the store.
func New(st *store.Store, log *slog.Logger) *Log {
	if log == nil {
		log = slog.Default()
	}
	return &Log{store: st, log: log, now: time.Now}
}

// Record appends an event. A failed write is logged; it never undoes the
// operation that already happened.
func (l *Log) Record(ctx context.Context, actor domain.Actor, e Event) {
	if l == nil {
		return
	}
	if e.Outcome == "" {
		e.Outcome = OK
	}
	if l.suppressed(actor, e) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	err := l.store.AppendAudit(ctx, store.AuditEntry{
		At: l.now(), ActorType: actor.Type, ActorID: actor.Label,
		Action: e.Action, ObjectType: e.ObjectType, ObjectID: e.ObjectID, Outcome: e.Outcome, Detail: e.Detail,
	})
	if err != nil {
		l.log.Error("audit entry could not be written", "action", e.Action, "err", err)
	}
}

// Entries returns up to limit entries older than the one with ID before, newest
// first; before 0 starts at the newest.
func (l *Log) Entries(ctx context.Context, before int64, limit int) ([]store.AuditEntry, error) {
	return l.store.AuditEntries(ctx, before, limit)
}
