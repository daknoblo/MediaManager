// Package tasks runs background work that has to survive a restart. Tasks are
// stored before they run; a task that was running when the process ended is
// repeated or put before a person, depending on its type.
package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/maintenance"
	"github.com/daknoblo/MediaManager/internal/store"
)

// Recovery says what happens to a task that was interrupted by a crash.
type Recovery int

const (
	// Repeat runs the task again. It must be safe to run twice.
	Repeat Recovery = iota
	// Review leaves the decision to a person.
	Review
)

const (
	historyKept  = 200
	idleCheck    = time.Minute
	retryBase    = 30 * time.Second
	retryMax     = time.Hour
	stopPatience = 5 * time.Second
)

// Handler runs all tasks of one type.
type Handler struct {
	Lane        string // tasks of one lane share its number of workers
	Recovery    Recovery
	MaxAttempts int // attempts before a task counts as failed, at least 1
	// Private tasks exist because of what a single person does. Neither the list
	// of tasks nor the log mentions them.
	Private bool
	Run     func(ctx context.Context, t domain.Task) error
}

// Timetable plans a recurring task. Every is read before each run, so changed
// settings apply without a restart; zero or less switches the task off. At
// overrides Every with a calendar rule.
type Timetable struct {
	Type  string
	Every func() time.Duration
	At    func(now time.Time) time.Time
}

type permanentError struct{ error }

func (e permanentError) Unwrap() error { return e.error }

// Permanent marks an error that another attempt cannot fix.
func Permanent(err error) error { return permanentError{err} }

type laterError struct {
	error
	wait time.Duration
}

func (e laterError) Unwrap() error { return e.error }

// Later marks an error that says nothing about the task itself, such as another
// service being down. The task is repeated after wait, however often that takes.
func Later(err error, wait time.Duration) error { return laterError{err, wait} }

// Waits reports whether an error was made by Later.
func Waits(err error) bool {
	var later laterError
	return errors.As(err, &later)
}

// Queue stores and runs tasks.
type Queue struct {
	store *store.Store
	gate  *maintenance.Gate
	log   *slog.Logger
	now   func() time.Time

	mu         sync.Mutex
	handlers   map[string]Handler
	workers    map[string]int
	timetables map[string]Timetable
	busy       map[string]int
	stops      map[int64]context.CancelCauseFunc // of running tasks
	doomed     map[int64]bool                    // cancelled before they really started
	wake       chan struct{}
	running    sync.WaitGroup
}

// New builds a queue. Register handlers and timetables before Run.
func New(st *store.Store, gate *maintenance.Gate, log *slog.Logger) *Queue {
	if log == nil {
		log = slog.Default()
	}
	return &Queue{store: st, gate: gate, log: log, now: time.Now,
		handlers: map[string]Handler{}, workers: map[string]int{}, timetables: map[string]Timetable{},
		busy: map[string]int{}, stops: map[int64]context.CancelCauseFunc{}, doomed: map[int64]bool{}, wake: make(chan struct{}, 1)}
}

// Handle registers the handler of a task type.
func (q *Queue) Handle(typ string, h Handler) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.handlers[typ] = h
	if q.workers[h.Lane] == 0 {
		q.workers[h.Lane] = 1
	}
}

// Workers sets how many tasks of a lane run at once. The default is one.
func (q *Queue) Workers(lane string, n int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.workers[lane] = max(1, n)
}

// Plan registers a recurring task under a key.
func (q *Queue) Plan(key string, t Timetable) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.timetables[key] = t
}

// Request asks for one task.
type Request struct {
	Type      string
	Payload   any
	Key       string // defaults to the type
	Priority  int
	CreatedBy string
}

// Task turns a request into a storable task.
func (q *Queue) Task(r Request) (domain.Task, error) {
	q.mu.Lock()
	h, ok := q.handlers[r.Type]
	q.mu.Unlock()
	if !ok {
		return domain.Task{}, fmt.Errorf("unknown task type %q", r.Type)
	}
	t := domain.Task{Type: r.Type, Lane: h.Lane, Key: r.Key, Priority: r.Priority, MaxAttempts: max(1, h.MaxAttempts), CreatedBy: r.CreatedBy, Payload: []byte("{}")}
	if t.Key == "" {
		t.Key = r.Type
	}
	if t.CreatedBy == "" {
		t.CreatedBy = domain.ActorSystem
	}
	if r.Payload != nil {
		var err error
		if t.Payload, err = json.Marshal(r.Payload); err != nil {
			return t, err
		}
	}
	return t, nil
}

// Enqueue stores a task and reports whether it is new.
func (q *Queue) Enqueue(ctx context.Context, r Request) (bool, error) {
	t, err := q.Task(r)
	if err != nil {
		return false, err
	}
	added, err := q.store.EnqueueTask(ctx, t)
	q.Wake()
	return added, err
}

// Hurry makes waiting tasks with a key due now.
func (q *Queue) Hurry(ctx context.Context, key string) error {
	err := q.store.HurryTasks(ctx, key)
	q.Wake()
	return err
}

// Wake makes the queue look for due tasks now.
func (q *Queue) Wake() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// Active reports whether a task of this type is running or due.
func (q *Queue) Active(ctx context.Context, typ string) bool {
	active, err := q.store.TaskActive(ctx, typ)
	if err != nil {
		q.log.Error("task state unavailable", "type", typ, "err", err)
	}
	return active
}

// Running returns the tasks that are carried out right now, private ones included: callers
// have to filter them.
func (q *Queue) Running(ctx context.Context) ([]domain.Task, error) { return q.store.RunningTasks(ctx) }

// Recent returns the newest tasks for display.
func (q *Queue) Recent(ctx context.Context, limit int) ([]domain.Task, error) {
	q.mu.Lock()
	var hidden []string
	for typ, h := range q.handlers {
		if h.Private {
			hidden = append(hidden, typ)
		}
	}
	q.mu.Unlock()
	return q.store.RecentTasks(ctx, limit, hidden)
}

// logFor returns the log for messages about the progress of a task.
func (q *Queue) logFor(h Handler) *slog.Logger {
	if h.Private {
		return slog.New(slog.DiscardHandler)
	}
	return q.log
}

// Run recovers interrupted tasks and then works until ctx is cancelled. Tasks
// that are cut off by the shutdown go back to the queue.
func (q *Queue) Run(ctx context.Context) {
	if err := q.recover(ctx); err != nil {
		q.log.Error("interrupted tasks could not be recovered", "err", err)
	}
	timer := time.NewTimer(0)
	defer timer.Stop()
	defer q.running.Wait()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-q.wake:
		}
		next := idleCheck
		if release, err := q.gate.Enter(); err != nil {
			next = time.Second // a reset is running
		} else {
			next = min(next, q.plan(ctx))
			next = min(next, q.dispatch(ctx))
			release()
		}
		timer.Stop()
		timer.Reset(max(next, 10*time.Millisecond))
	}
}

// recover decides about the tasks that were running when the process ended.
func (q *Queue) recover(ctx context.Context) error {
	tasks, err := q.store.RunningTasks(ctx)
	if err != nil {
		return err
	}
	for _, t := range tasks {
		h, known := q.handlers[t.Type]
		switch {
		case !known:
			// Workers with their own queue recover their tasks themselves.
			continue
		case h.Recovery == Review:
			err = q.store.FinishTask(ctx, t.ID, domain.TaskNeedsConfirmation, "interrupted")
		case t.Attempts > t.MaxAttempts+2:
			// A task that keeps taking the process down must not do so forever.
			err = q.store.FinishTask(ctx, t.ID, domain.TaskFailed, "interrupted repeatedly")
		default:
			err = q.store.RequeueTask(ctx, t.ID, q.now(), "interrupted", false)
		}
		if err != nil {
			return err
		}
		q.logFor(h).Info("interrupted task recovered", "type", t.Type)
	}
	return nil
}

// plan queues recurring tasks that are due and returns the time until the next.
func (q *Queue) plan(ctx context.Context) time.Duration {
	q.mu.Lock()
	keys := make([]string, 0, len(q.timetables))
	for key := range q.timetables {
		keys = append(keys, key)
	}
	q.mu.Unlock()
	slices.Sort(keys)
	next := idleCheck
	for _, key := range keys {
		q.mu.Lock()
		t := q.timetables[key]
		q.mu.Unlock()
		wait, err := q.planOne(ctx, key, t)
		if err != nil {
			q.log.Error("schedule unavailable", "key", key, "err", err)
			continue
		}
		next = min(next, wait)
	}
	return next
}

func (q *Queue) planOne(ctx context.Context, key string, t Timetable) (time.Duration, error) {
	now := q.now()
	var every time.Duration
	if t.Every != nil {
		if every = t.Every(); every <= 0 {
			return idleCheck, nil
		}
	}
	following := func() time.Time {
		if t.At != nil {
			return t.At(now)
		}
		return now.Add(every)
	}
	saved, err := q.store.Schedule(ctx, key)
	if err != nil {
		return 0, err
	}
	if saved == nil {
		// Intervals start with a run, calendar rules wait for their time.
		saved = &domain.Schedule{Key: key, Interval: every, Next: now}
		if t.At != nil {
			saved.Next = t.At(now)
		}
		if err := q.store.SaveSchedule(ctx, *saved); err != nil {
			return 0, err
		}
	}
	if saved.Interval != every {
		// A shorter interval applies at once instead of after the old one.
		saved.Interval = every
		if at := following(); at.Before(saved.Next) {
			saved.Next = at
		}
		if err := q.store.SaveSchedule(ctx, *saved); err != nil {
			return 0, err
		}
	}
	if saved.Next.After(now) {
		return saved.Next.Sub(now), nil
	}
	if _, err := q.Enqueue(ctx, Request{Type: t.Type}); err != nil {
		return 0, err
	}
	saved.Last, saved.Next = now, following()
	return time.Until(saved.Next), q.store.SaveSchedule(ctx, *saved)
}

// dispatch starts due tasks while their lanes have room and returns the time
// until the next one.
func (q *Queue) dispatch(ctx context.Context) time.Duration {
	for {
		q.mu.Lock()
		var free []string
		for lane, n := range q.workers {
			if q.busy[lane] < n {
				free = append(free, lane)
			}
		}
		q.mu.Unlock()
		t, err := q.store.ClaimTask(ctx, q.now(), free)
		if err != nil {
			if ctx.Err() == nil {
				q.log.Error("next task unavailable", "err", err)
			}
			return idleCheck
		}
		if t == nil {
			now := q.now()
			at, err := q.store.NextTaskAt(ctx, now)
			if err != nil || at.IsZero() {
				return idleCheck // finished tasks wake the queue
			}
			return at.Sub(now)
		}
		// The task holds its own admission: a reset must wait until it is done.
		release, err := q.gate.Enter()
		if err != nil {
			_ = q.store.RequeueTask(ctx, t.ID, q.now(), "", true)
			return time.Second
		}
		q.mu.Lock()
		q.busy[t.Lane]++
		q.mu.Unlock()
		q.running.Add(1)
		go func() {
			defer q.running.Done()
			defer q.Wake()
			defer release()
			defer func() {
				q.mu.Lock()
				q.busy[t.Lane]--
				q.mu.Unlock()
			}()
			q.execute(ctx, *t)
		}()
	}
}

// errCancelled ends a task somebody has stopped.
var errCancelled = errors.New("cancelled by a person")

// Cancel stops the waiting and running tasks with a key. It reports whether there
// were any. A running task ends as soon as its handler notices.
func (q *Queue) Cancel(ctx context.Context, key string) (bool, error) {
	waiting, running, err := q.store.CancelTasks(ctx, key)
	if err != nil {
		return false, err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, id := range running {
		if stop := q.stops[id]; stop != nil {
			stop(errCancelled)
		} else {
			q.doomed[id] = true
		}
	}
	return waiting+len(running) > 0, nil
}

func (q *Queue) execute(ctx context.Context, t domain.Task) {
	running, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	q.mu.Lock()
	h, ok := q.handlers[t.Type]
	q.stops[t.ID] = stop
	if q.doomed[t.ID] {
		stop(errCancelled)
	}
	delete(q.doomed, t.ID)
	q.mu.Unlock()
	defer func() {
		q.mu.Lock()
		delete(q.stops, t.ID)
		q.mu.Unlock()
	}()
	err := errors.New("this version does not know the task")
	if ok {
		err = q.call(running, h, t)
	} else {
		err = Permanent(err)
	}
	// The outcome has to be stored even while the process is shutting down.
	done, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopPatience)
	defer cancel()
	var stored error
	var permanent permanentError
	var later laterError
	switch {
	case err == nil:
		stored = q.store.FinishTask(done, t.ID, domain.TaskDone, "")
	case ctx.Err() != nil:
		stored = q.store.RequeueTask(done, t.ID, q.now(), "", true)
	case errors.Is(context.Cause(running), errCancelled):
		stored = q.store.FinishTask(done, t.ID, domain.TaskCancelled, "")
	case errors.As(err, &later):
		q.logFor(h).Debug("task waits", "type", t.Type, "in", later.wait.Round(time.Second), "err", err)
		stored = q.store.RequeueTask(done, t.ID, q.now().Add(later.wait), err.Error(), true)
	case errors.As(err, &permanent) || t.Attempts >= t.MaxAttempts:
		q.logFor(h).Warn("task failed", "type", t.Type, "attempts", t.Attempts, "err", err)
		stored = q.store.FinishTask(done, t.ID, domain.TaskFailed, err.Error())
	default:
		wait := min(retryBase<<min(t.Attempts-1, 10), retryMax)
		wait += rand.N(wait/4 + 1)
		q.logFor(h).Info("task will be repeated", "type", t.Type, "attempt", t.Attempts, "in", wait.Round(time.Second), "err", err)
		stored = q.store.RequeueTask(done, t.ID, q.now().Add(wait), err.Error(), false)
	}
	if stored != nil {
		q.log.Error("task outcome could not be stored", "type", t.Type, "err", stored)
	}
	if err := q.store.PruneTasks(done, historyKept); err != nil {
		q.log.Warn("old tasks could not be removed", "err", err)
	}
}

func (q *Queue) call(ctx context.Context, h Handler, t domain.Task) (err error) {
	defer func() {
		if r := recover(); r != nil {
			q.log.Error("task panicked", "type", t.Type, "panic", r)
			err = Permanent(errors.New("internal error"))
		}
	}()
	return h.Run(ctx, t)
}
