// Package audit records who changed what. Entries never contain secrets or
// viewing history.
package audit

import (
	"context"
	"log/slog"
	"slices"
	"strings"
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
	Preview  = "preview" // nothing happened, it was only shown
)

// Event describes one operation.
type Event struct {
	Action     string
	ObjectType string
	ObjectID   string
	Outcome    string
	Detail     string
	// Routine events are recorded once within a while, like reading by a program.
	Routine bool
	// Each event of a program that changes something is recorded, also when it is
	// refused, unless it repeats the same thing without end.
	Each bool
}

// Log writes and reads the audit trail.
type Log struct {
	store *store.Store
	log   *slog.Logger
	now   func() time.Time

	mu     sync.Mutex
	recent map[string]map[Event]time.Time // per actor, action and outcome
	each   map[string][]time.Time         // refusals of programs, per actor
	same   map[string]map[Event]repeats   // everything else programs change, per actor
}

type repeats struct {
	since time.Time
	n     int
}

// Within repeatWindow, identical rejections and routine operations are recorded
// once, and only the first few different rejections of one action per actor. That
// keeps anyone from pushing meaningful entries out of the log.
const (
	repeatWindow     = 10 * time.Minute
	rejectionsPerWay = 5
	rejectionsEach   = 200
	repeatsEach      = 20 // of exactly the same thing by a program
	suppressedDetail = "further refusals are not recorded for a while"
	repeatedDetail   = "repeated, not recorded again for a while"
)

// routine lists operations that can be repeated at will without changing much.
var routine = map[string]bool{
	"profile.update": true, "suggestions.generate": true, "auth.logout": true,
	"scan.start": true, "source.scan": true, "activity.start": true,
	"collection.add": true, "collection.remove": true,
	"watchlist.update": true, "providers.choose": true,
	"history.review": true, "history.settings": true, "history.export": true, "rating.update": true,
	"suggestions.dismiss": true, "ai.discover": true,
}

// admit decides whether e is recorded and may replace it with a note that
// further rejections are left out.
func (l *Log) admit(actor domain.Actor, e Event) (Event, bool) {
	if e.Outcome != Rejected && !routine[e.Action] && !e.Routine && !e.Each {
		return e, true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if e.Each && e.Outcome != Rejected && !e.Routine {
		return l.repeated(actor, e, now)
	}
	if e.Each && e.Outcome == Rejected {
		// Only a program gone wild gets that far.
		seen := slices.DeleteFunc(l.each[actor.Label], func(at time.Time) bool { return now.Sub(at) >= repeatWindow })
		if l.each == nil {
			l.each = map[string][]time.Time{}
		}
		l.each[actor.Label] = append(seen, now)
		switch n := len(seen); {
		case n < rejectionsEach:
			return e, true
		case n == rejectionsEach:
			return Event{Action: e.Action, Outcome: Rejected, Detail: suppressedDetail}, true
		default:
			l.each[actor.Label] = seen
			return e, false
		}
	}
	for way, events := range l.recent {
		for event, at := range events {
			if now.Sub(at) >= repeatWindow {
				delete(events, event)
			}
		}
		if len(events) == 0 {
			delete(l.recent, way)
		}
	}
	way := strings.Join([]string{actor.Type, actor.Label, e.Action, e.Outcome}, " ")
	events := l.recent[way]
	if _, found := events[e]; found {
		return e, false
	}
	if e.Outcome == Rejected && len(events) >= rejectionsPerWay {
		if len(events) > rejectionsPerWay {
			return e, false
		}
		e = Event{Action: e.Action, Outcome: Rejected, Detail: suppressedDetail}
	}
	if events == nil {
		if l.recent == nil {
			l.recent = map[string]map[Event]time.Time{}
		}
		events = map[Event]time.Time{}
		l.recent[way] = events
	}
	events[e] = now
	return e, true
}

// repeated records what a program does each time, but not a loop of the same thing.
func (l *Log) repeated(actor domain.Actor, e Event, now time.Time) (Event, bool) {
	events := l.same[actor.Label]
	for event, r := range events {
		if now.Sub(r.since) >= repeatWindow {
			delete(events, event)
		}
	}
	if events == nil {
		if l.same == nil {
			l.same = map[string]map[Event]repeats{}
		}
		events = map[Event]repeats{}
		l.same[actor.Label] = events
	}
	r, found := events[e]
	if !found {
		r.since = now
	}
	r.n++
	events[e] = r
	if r.n == repeatsEach+1 {
		e.Detail = repeatedDetail
	}
	return e, r.n <= repeatsEach+1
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
	e, ok := l.admit(actor, e)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	err := l.store.AppendAudit(ctx, domain.AuditEntry{
		At: l.now(), ActorType: actor.Type, ActorID: actor.Label,
		Action: e.Action, ObjectType: e.ObjectType, ObjectID: e.ObjectID, Outcome: e.Outcome, Detail: e.Detail,
	})
	if err != nil {
		l.log.Error("audit entry could not be written", "action", e.Action, "err", err)
	}
}

// Entries returns up to limit entries older than the one with ID before, newest
// first; before 0 starts at the newest.
func (l *Log) Entries(ctx context.Context, before int64, limit int) ([]domain.AuditEntry, error) {
	return l.store.AuditEntries(ctx, before, limit)
}
