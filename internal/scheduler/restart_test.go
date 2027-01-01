package scheduler

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/gaps"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/source"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/store/storetest"
)

// hangingAdapter answers only after the process was told to stop.
type hangingAdapter struct {
	source.Adapter
	entered chan struct{}
}

func (a hangingAdapter) Snapshot(ctx context.Context) (media.Snapshot, error) {
	close(a.entered)
	<-ctx.Done()
	return media.Snapshot{}, ctx.Err()
}

func TestScanInterruptedByRestartIsRepeated(t *testing.T) {
	cfg := intervalConfig(t) // does not scan on start
	path := filepath.Join(t.TempDir(), "db")
	run := func(prepare func(*Scheduler), work func(*Scheduler, *store.Store)) {
		t.Helper()
		st, err := store.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = st.Close() }()
		s := New(cfg, st, nil)
		s.tmdbFactory = func(config.Settings) gaps.TMDBAPI { return intervalTMDB{} }
		prepare(s)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); s.Run(ctx) }()
		work(s, st)
		cancel()
		<-done
	}

	entered := make(chan struct{})
	run(func(s *Scheduler) {
		s.sourceFactory = func(config.Source) (source.Adapter, error) { return hangingAdapter{entered: entered}, nil }
	}, func(s *Scheduler, _ *store.Store) {
		if err := s.TriggerSource("manual"); err != nil {
			t.Fatal(err)
		}
		<-entered
	})

	calls := map[string]int{}
	var deadlines []time.Time
	next := func(s *Scheduler, st *store.Store) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			if last, err := st.LatestSuccessfulRun(t.Context()); err == nil && last != nil && !s.Running() && s.SourceNextRun("a") != nil {
				deadlines = append(deadlines, *s.SourceNextRun("a"))
				return
			}
		}
		t.Fatal("no scan finished")
	}
	real := func(s *Scheduler) {
		s.sourceFactory = func(src config.Source) (source.Adapter, error) { return intervalAdapter{src: src, calls: calls}, nil }
	}
	run(real, func(s *Scheduler, st *store.Store) {
		next(s, st)
		if open, err := st.OpenTasks(t.Context(), taskScan); err != nil || len(open) != 0 {
			t.Errorf("still open: %+v, %v", open, err)
		}
		basis, err := st.DiagnosticBasis(t.Context())
		if err != nil || basis.Unfinished.ID != 0 {
			t.Errorf("the interrupted run still counts as running: %+v, %v", basis.Unfinished, err)
		}
	})
	if !reflect.DeepEqual(calls, map[string]int{"manual": 1}) {
		t.Fatalf("repeated the wrong work: %v", calls)
	}

	// Nothing is left to repeat, and planned scans keep their time.
	run(real, next)
	if !reflect.DeepEqual(calls, map[string]int{"manual": 1}) {
		t.Fatalf("a finished scan was repeated: %v", calls)
	}
	if !deadlines[0].Truncate(time.Millisecond).Equal(deadlines[1].Truncate(time.Millisecond)) {
		t.Fatalf("the restart moved the next scan from %v to %v", deadlines[0], deadlines[1])
	}
}

func TestWaitingScanRequestsSurviveARestart(t *testing.T) {
	cfg := intervalConfig(t)
	st, err := store.Open(storetest.At(t, t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	before := New(cfg, st, nil)
	before.Trigger()
	before.Trigger()
	if err := before.TriggerSource("a"); err != nil {
		t.Fatal(err)
	}
	open, err := st.OpenTasks(t.Context(), taskScan)
	if err != nil || len(open) != 2 || open[0].State != domain.TaskQueued {
		t.Fatalf("stored requests %+v, %v", open, err)
	}
	after := New(cfg, st, nil)
	after.resume(t.Context())
	if !after.Busy() || len(after.sourceRequests) != 1 {
		t.Fatal("waiting requests were lost")
	}
}
