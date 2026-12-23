package scheduler

import (
	"context"
	"encoding/json"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
)

// taskScan is the type under which comparisons appear among the stored tasks.
// The scheduler keeps its own queue, because requests of different kinds are
// merged into one comparison; the stored tasks make that queue survive a
// restart.
const taskScan = "scan"

const (
	keyFull      = "scan:full"
	keyRecompute = "scan:recompute"
	keySource    = "scan:source:"
)

type scanRequest struct {
	Full    bool     `json:"full,omitempty"`
	Sources []string `json:"sources,omitempty"`
}

func (r scanRequest) keys() []string {
	keys := []string{keyRecompute} // every comparison also covers a recomputation
	if r.Full {
		return append(keys, keyFull)
	}
	for _, id := range r.Sources {
		keys = append(keys, keySource+id)
	}
	return keys
}

// remember stores a request until a comparison covers it.
func (s *Scheduler) remember(key string, r scanRequest) {
	if s.store == nil {
		return
	}
	payload, _ := json.Marshal(r)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := s.store.EnqueueTask(ctx, domain.Task{Type: taskScan, Lane: taskScan, Key: key, Payload: payload, CreatedBy: domain.ActorSystem}); err != nil {
		s.log.Error("scan request could not be stored", "err", err)
	}
}

// begin records the comparison that starts now in place of the requests it
// covers.
func (s *Scheduler) begin(ctx context.Context, r scanRequest, requested []string) int64 {
	payload, _ := json.Marshal(r)
	id, err := s.store.StartTask(ctx, domain.Task{Type: taskScan, Lane: taskScan, Payload: payload, CreatedBy: domain.ActorSystem})
	if err != nil {
		s.log.Error("scan could not be recorded", "err", err)
		return 0
	}
	s.forget(ctx, scanRequest{Full: r.Full, Sources: requested})
	return id
}

// forget drops stored requests that are covered or cannot be served.
func (s *Scheduler) forget(ctx context.Context, r scanRequest) {
	if s.store == nil {
		return
	}
	if err := s.store.DropWaitingTasks(ctx, taskScan, r.keys()); err != nil {
		s.log.Error("covered scan requests could not be removed", "err", err)
	}
}

// end records the outcome. A comparison cut off by the shutdown stays marked as
// running, so that resume repeats it.
func (s *Scheduler) end(ctx context.Context, id int64, state domain.TaskState, message string) {
	if id == 0 || ctx.Err() != nil {
		return
	}
	if err := s.store.FinishTask(ctx, id, state, message); err != nil {
		s.log.Error("scan outcome could not be recorded", "err", err)
	}
}

// resume picks up requests and comparisons the last process did not finish.
// Results are published at once or not at all, so repeating is safe.
func (s *Scheduler) resume(ctx context.Context) {
	if s.store == nil {
		return
	}
	release, err := s.cfg.Gate().Enter()
	if err != nil {
		s.log.Info("interrupted scans not resumed during maintenance")
		return
	}
	defer release()
	open, err := s.store.OpenTasks(ctx, taskScan)
	if err != nil {
		s.log.Error("interrupted scans unavailable", "err", err)
		return
	}
	if err := s.store.FinishInterruptedRuns(ctx); err != nil {
		s.log.Error("interrupted scans could not be closed", "err", err)
	}
	for _, t := range open {
		var r scanRequest
		if err := json.Unmarshal(t.Payload, &r); err != nil {
			s.log.Warn("unreadable scan request ignored", "err", err)
		}
		if t.State == domain.TaskRunning {
			s.log.Info("repeating interrupted scan")
			if err := s.store.FinishTask(ctx, t.ID, domain.TaskCancelled, "interrupted"); err != nil {
				s.log.Error("interrupted scan could not be closed", "err", err)
			}
		}
		switch {
		case r.Full:
			s.Trigger()
		case len(r.Sources) > 0:
			for _, id := range r.Sources {
				if err := s.TriggerSource(id); err != nil {
					s.log.Info("interrupted scan not repeated", "sourceId", id, "reason", err)
				}
			}
		default:
			s.Recompute()
		}
	}
}

// savedDeadline returns the deadline the last process planned for a source.
func (s *Scheduler) savedDeadline(id string, minutes int) (time.Time, bool) {
	if s.store == nil {
		return time.Time{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	saved, err := s.store.Schedule(ctx, keySource+id)
	if err != nil {
		s.log.Error("scan schedule unavailable", "err", err)
		return time.Time{}, false
	}
	if saved == nil || saved.Interval != time.Duration(minutes)*time.Minute {
		return time.Time{}, false
	}
	return saved.Next, true
}

// saveDeadline stores the next scan of a source; without one it forgets it.
func (s *Scheduler) saveDeadline(id string, entry *sourceSchedule) {
	if s.store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var err error
	if entry == nil {
		err = s.store.DeleteSchedule(ctx, keySource+id)
	} else {
		err = s.store.SaveSchedule(ctx, domain.Schedule{Key: keySource + id, Interval: time.Duration(entry.minutes) * time.Minute, Next: entry.deadline})
	}
	if err != nil {
		s.log.Error("scan schedule could not be stored", "err", err)
	}
}
