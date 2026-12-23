package tasks

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/maintenance"
	"github.com/daknoblo/MediaManager/internal/store"
)

type process struct {
	*Queue
	st   *store.Store
	stop func()
}

// start behaves like a new process on the same database.
func start(t *testing.T, path string, register func(*Queue)) process {
	t.Helper()
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	q := New(st, maintenance.New(), nil)
	register(q)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); q.Run(ctx) }()
	stopped := false
	stop := func() {
		if !stopped {
			stopped = true
			cancel()
			<-done
			_ = st.Close()
		}
	}
	t.Cleanup(stop)
	return process{q, st, stop}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timeout: %s", what)
}

func (p process) state(t *testing.T) domain.Task {
	t.Helper()
	recent, err := p.Recent(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(recent) == 0 {
		return domain.Task{}
	}
	return recent[0]
}

func TestTaskInterruptedByShutdownContinuesAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	var steps atomic.Int64
	entered := make(chan struct{})
	first := start(t, path, func(q *Queue) {
		q.Handle("work", Handler{Lane: "a", MaxAttempts: 1, Run: func(ctx context.Context, task domain.Task) error {
			steps.Add(1)
			close(entered)
			<-ctx.Done()
			return ctx.Err()
		}})
	})
	if added, err := first.Enqueue(t.Context(), Request{Type: "work", Payload: map[string]int{"n": 7}}); err != nil || !added {
		t.Fatal(added, err)
	}
	<-entered
	first.stop()

	second := start(t, path, func(q *Queue) {
		q.Handle("work", Handler{Lane: "a", MaxAttempts: 1, Run: func(_ context.Context, task domain.Task) error {
			if string(task.Payload) != `{"n":7}` || task.Attempts != 1 {
				t.Errorf("task changed: %s, attempt %d", task.Payload, task.Attempts)
			}
			steps.Add(1)
			return nil
		}})
	})
	eventually(t, "task repeated", func() bool { return second.state(t).State == domain.TaskDone })
	if steps.Load() != 2 {
		t.Fatalf("%d runs", steps.Load())
	}
}

func TestCancelledTasksStopAndStayStopped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	entered := make(chan struct{}, 9)
	register := func(q *Queue) {
		q.Handle("work", Handler{Lane: "a", MaxAttempts: 3, Run: func(ctx context.Context, _ domain.Task) error {
			entered <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		}})
	}
	p := start(t, path, register)
	ctx := t.Context()
	for _, key := range []string{"first", "second"} {
		if _, err := p.Enqueue(ctx, Request{Type: "work", Key: key}); err != nil {
			t.Fatal(err)
		}
	}
	<-entered
	for _, key := range []string{"second", "first"} { // waiting, then running
		if any, err := p.Cancel(ctx, key); err != nil || !any {
			t.Fatalf("%s: %v, %v", key, any, err)
		}
	}
	if any, err := p.Cancel(ctx, "unknown"); err != nil || any {
		t.Fatalf("%v, %v", any, err)
	}
	eventually(t, "both cancelled", func() bool {
		recent, err := p.Recent(ctx, 5)
		return err == nil && len(recent) == 2 && recent[0].State == domain.TaskCancelled && recent[1].State == domain.TaskCancelled
	})
	p.stop()
	again := start(t, path, register)
	time.Sleep(50 * time.Millisecond)
	if len(entered) != 0 || again.state(t).State != domain.TaskCancelled {
		t.Fatal("a cancelled task runs again after a restart")
	}
}

func TestCrashIsHandledByType(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	// A crash leaves tasks marked as running.
	for _, typ := range []string{"repeatable", "delicate"} {
		if _, err := st.StartTask(t.Context(), domain.Task{Type: typ, Lane: typ, Payload: []byte(`{}`)}); err != nil {
			t.Fatal(err)
		}
	}
	_ = st.Close()
	var delicate atomic.Int64
	p := start(t, path, func(q *Queue) {
		q.Handle("repeatable", Handler{Lane: "repeatable", MaxAttempts: 1, Run: func(context.Context, domain.Task) error { return nil }})
		q.Handle("delicate", Handler{Lane: "delicate", Recovery: Review, Run: func(context.Context, domain.Task) error { delicate.Add(1); return nil }})
	})
	states := func() map[string]domain.TaskState {
		recent, err := p.Recent(t.Context(), 10)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]domain.TaskState{}
		for _, task := range recent {
			out[task.Type] = task.State
		}
		return out
	}
	eventually(t, "recovery", func() bool { return states()["repeatable"] == domain.TaskDone })
	if got := states()["delicate"]; got != domain.TaskNeedsConfirmation || delicate.Load() != 0 {
		t.Fatalf("delicate task: %s, %d runs", got, delicate.Load())
	}
}

func TestEqualWaitingTasksAreMerged(t *testing.T) {
	entered, release := make(chan struct{}, 9), make(chan struct{})
	var runs atomic.Int64
	p := start(t, filepath.Join(t.TempDir(), "db"), func(q *Queue) {
		q.Handle("work", Handler{Lane: "a", Run: func(context.Context, domain.Task) error {
			runs.Add(1)
			entered <- struct{}{}
			<-release
			return nil
		}})
	})
	ask := func() bool {
		added, err := p.Enqueue(t.Context(), Request{Type: "work"})
		if err != nil {
			t.Fatal(err)
		}
		return added
	}
	ask()
	<-entered
	// The running task may have missed the change, so one more is due.
	if !ask() || ask() || ask() {
		t.Fatal("equal waiting tasks were not merged")
	}
	close(release)
	eventually(t, "both runs", func() bool { return runs.Load() == 2 && !p.Active(t.Context(), "work") })
}

func TestFailuresAreRepeatedWithinLimits(t *testing.T) {
	var runs atomic.Int64
	var ahead atomic.Int64
	fail := errors.New("not now")
	p := start(t, filepath.Join(t.TempDir(), "db"), func(q *Queue) {
		q.now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
		q.Handle("flaky", Handler{Lane: "a", MaxAttempts: 2, Run: func(context.Context, domain.Task) error { runs.Add(1); return fail }})
		q.Handle("broken", Handler{Lane: "a", MaxAttempts: 9, Run: func(context.Context, domain.Task) error { return Permanent(fail) }})
		q.Handle("panics", Handler{Lane: "a", MaxAttempts: 9, Run: func(context.Context, domain.Task) error { panic("boom") }})
	})
	enqueue := func(typ string) {
		if _, err := p.Enqueue(t.Context(), Request{Type: typ}); err != nil {
			t.Fatal(err)
		}
	}
	enqueue("flaky")
	eventually(t, "first attempt", func() bool { s := p.state(t); return s.State == domain.TaskQueued && s.Error == "not now" })
	wait := time.Until(p.state(t).RunAfter)
	if wait < 20*time.Second || wait > time.Minute {
		t.Fatalf("next attempt in %v", wait)
	}
	ahead.Store(int64(2 * time.Minute))
	p.Wake()
	eventually(t, "giving up", func() bool { return p.state(t).State == domain.TaskFailed })
	if runs.Load() != 2 {
		t.Fatalf("%d attempts", runs.Load())
	}
	for _, typ := range []string{"broken", "panics"} {
		enqueue(typ)
		eventually(t, typ, func() bool {
			s := p.state(t)
			return s.Type == typ && s.State == domain.TaskFailed && s.Attempts == 1
		})
	}
}

func TestScheduleSurvivesARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	var runs atomic.Int64
	every := time.Hour
	register := func(q *Queue) {
		q.Handle("tick", Handler{Lane: "a", Run: func(context.Context, domain.Task) error { runs.Add(1); return nil }})
		q.Plan("tick", Timetable{Type: "tick", Every: func() time.Duration { return every }})
	}
	first := start(t, path, register)
	eventually(t, "first run", func() bool { return runs.Load() == 1 && !first.Active(t.Context(), "tick") })
	planned, err := first.st.Schedule(t.Context(), "tick")
	if err != nil || planned == nil {
		t.Fatal(planned, err)
	}
	first.stop()

	second := start(t, path, register)
	time.Sleep(50 * time.Millisecond)
	kept, err := second.st.Schedule(t.Context(), "tick")
	if err != nil || !kept.Next.Equal(planned.Next) || runs.Load() != 1 {
		t.Fatalf("restart changed the plan from %v to %v after %d runs", planned.Next, kept.Next, runs.Load())
	}
	second.stop()

	every = time.Minute
	third := start(t, path, register)
	eventually(t, "shorter interval", func() bool {
		s, err := third.st.Schedule(t.Context(), "tick")
		return err == nil && s.Next.Before(planned.Next)
	})
}

// A task that is due but has to wait for its lane must not hide when the next one of
// another lane is due.
func TestTasksComeBackInTimeWhileAnotherLaneIsBusy(t *testing.T) {
	block := make(chan struct{})
	var runs atomic.Int64
	p := start(t, filepath.Join(t.TempDir(), "db"), func(q *Queue) {
		q.Handle("long", Handler{Lane: "a", MaxAttempts: 1, Run: func(ctx context.Context, _ domain.Task) error {
			select {
			case <-block:
			case <-ctx.Done():
			}
			return nil
		}})
		q.Handle("asks", Handler{Lane: "b", MaxAttempts: 1, Run: func(context.Context, domain.Task) error {
			if runs.Add(1) < 4 {
				return Later(errors.New("no answer"), 50*time.Millisecond)
			}
			return nil
		}})
	})
	defer close(block)
	for _, r := range []Request{{Type: "long", Key: "1"}, {Type: "long", Key: "2"}, {Type: "asks"}} {
		if _, err := p.Enqueue(t.Context(), r); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, "more attempts than allowed for failures", func() bool { return runs.Load() == 4 })
}
