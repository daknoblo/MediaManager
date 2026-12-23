// Package audit records who changed what. Entries never contain secrets or
// viewing history.
package audit

import (
	"context"
	"log/slog"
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

// Recent returns the newest entries.
func (l *Log) Recent(ctx context.Context, limit int) ([]store.AuditEntry, error) {
	return l.store.AuditEntries(ctx, limit)
}
