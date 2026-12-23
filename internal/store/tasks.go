package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
)

const taskColumns = `id, type, lane, payload, state, priority, attempts, max_attempts, run_after, dedupe_key, error, created_by, created_at, started_at, finished_at`

func scanTask(row rowScanner) (domain.Task, error) {
	var t domain.Task
	var payload, after, created string
	var started, finished sql.NullString
	err := row.Scan(&t.ID, &t.Type, &t.Lane, &payload, &t.State, &t.Priority, &t.Attempts, &t.MaxAttempts, &after, &t.Key, &t.Error, &t.CreatedBy, &created, &started, &finished)
	t.Payload = []byte(payload)
	t.RunAfter, _ = time.Parse(expiryLayout, after)
	t.CreatedAt, _ = time.Parse(expiryLayout, created)
	t.StartedAt, t.FinishedAt = parseStamp(started), parseStamp(finished)
	return t, err
}

// EnqueueTask stores a task to be run. It reports false if an equal task with
// the same key is already waiting.
func (s *Store) EnqueueTask(ctx context.Context, t domain.Task) (bool, error) {
	return enqueueTask(ctx, s.db, t)
}

func enqueueTask(ctx context.Context, q querier, t domain.Task) (bool, error) {
	payload := string(t.Payload)
	if payload == "" {
		payload = "{}"
	}
	now := time.Now()
	if t.RunAfter.IsZero() {
		t.RunAfter = now
	}
	res, err := q.ExecContext(ctx, `
        INSERT INTO tasks(type, lane, payload, state, priority, max_attempts, run_after, dedupe_key, created_by, created_at)
        VALUES(?, ?, ?, 'queued', ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		t.Type, t.Lane, payload, t.Priority, max(1, t.MaxAttempts), stamp(t.RunAfter), t.Key, t.CreatedBy, stamp(now))
	if err != nil {
		return false, fmt.Errorf("store: queue task: %w", err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// StartTask records work that a worker with its own queue is doing right now.
func (s *Store) StartTask(ctx context.Context, t domain.Task) (int64, error) {
	now := stamp(time.Now())
	res, err := s.db.ExecContext(ctx, `
        INSERT INTO tasks(type, lane, payload, state, attempts, max_attempts, run_after, created_by, created_at, started_at)
        VALUES(?, ?, ?, 'running', 1, 1, ?, ?, ?, ?)`, t.Type, t.Lane, string(t.Payload), now, t.CreatedBy, now, now)
	if err != nil {
		return 0, fmt.Errorf("store: record task: %w", err)
	}
	return res.LastInsertId()
}

// ClaimTask marks the next due task of one of the lanes as running and returns
// it, or nil if nothing is due.
func (s *Store) ClaimTask(ctx context.Context, now time.Time, lanes []string) (*domain.Task, error) {
	if len(lanes) == 0 {
		return nil, nil
	}
	args := []any{stamp(now), stamp(now)}
	for _, lane := range lanes {
		args = append(args, lane)
	}
	t, err := scanTask(s.db.QueryRowContext(ctx, `
        UPDATE tasks SET state = 'running', attempts = attempts + 1, started_at = ?, error = '' WHERE id = (
            SELECT id FROM tasks WHERE state = 'queued' AND run_after <= ? AND lane IN (?`+strings.Repeat(",?", len(lanes)-1)+`)
            ORDER BY priority DESC, run_after, id LIMIT 1)
        RETURNING `+taskColumns, args...))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: claim task: %w", err)
	}
	return &t, nil
}

// CancelTasks drops waiting tasks with a key. It returns how many there were and
// the IDs of those that are running.
func (s *Store) CancelTasks(ctx context.Context, key string) (waiting int, running []int64, err error) {
	err = s.tx(ctx, func(q querier) error {
		res, err := q.ExecContext(ctx, `UPDATE tasks SET state = 'cancelled', finished_at = ? WHERE dedupe_key = ? AND state = 'queued'`, stamp(time.Now()), key)
		if err != nil {
			return fmt.Errorf("store: cancel tasks: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		waiting = int(n)
		rows, err := q.QueryContext(ctx, `SELECT id FROM tasks WHERE dedupe_key = ? AND state = 'running'`, key)
		if err != nil {
			return fmt.Errorf("store: find tasks: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return fmt.Errorf("store: find tasks: %w", err)
			}
			running = append(running, id)
		}
		return rows.Err()
	})
	return waiting, running, err
}

// HurryTasks makes waiting tasks with a key due now.
func (s *Store) HurryTasks(ctx context.Context, key string) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET run_after = ?1 WHERE dedupe_key = ?2 AND state = 'queued' AND run_after > ?1`, stamp(time.Now()), key); err != nil {
		return fmt.Errorf("store: hurry tasks: %w", err)
	}
	return nil
}

// NextTaskAt returns when the next waiting task becomes due. Tasks that are due already
// wait for something else and must not hide it.
func (s *Store) NextTaskAt(ctx context.Context, now time.Time) (time.Time, error) {
	var at sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT MIN(run_after) FROM tasks WHERE state = 'queued' AND run_after > ?`, stamp(now)).Scan(&at); err != nil {
		return time.Time{}, fmt.Errorf("store: next task: %w", err)
	}
	return parseStamp(at), nil
}

// FinishTask records the outcome of a running task.
func (s *Store) FinishTask(ctx context.Context, id int64, state domain.TaskState, message string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE tasks SET state = ?, error = ?, finished_at = ? WHERE id = ? AND state = 'running'`,
		state, message, stamp(time.Now()), id)
	if err != nil {
		return fmt.Errorf("store: finish task: %w", err)
	}
	return nil
}

// RequeueTask puts a running task back. An interrupted attempt does not count.
// If an equal task is waiting already, that one is enough.
func (s *Store) RequeueTask(ctx context.Context, id int64, at time.Time, message string, interrupted bool) error {
	return s.tx(ctx, func(q querier) error {
		back := 0
		if interrupted {
			back = 1
		}
		res, err := q.ExecContext(ctx, `UPDATE OR IGNORE tasks SET state = 'queued', run_after = ?, error = ?, attempts = max(0, attempts - ?), started_at = NULL
            WHERE id = ? AND state = 'running'`, stamp(at), message, back, id)
		if err != nil {
			return fmt.Errorf("store: requeue task: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil || n > 0 {
			return err
		}
		_, err = q.ExecContext(ctx, `UPDATE tasks SET state = 'cancelled', finished_at = ? WHERE id = ? AND state = 'running'`, stamp(time.Now()), id)
		return err
	})
}

// RunningTasks returns tasks marked as running. At startup these were
// interrupted.
func (s *Store) RunningTasks(ctx context.Context) ([]domain.Task, error) {
	return s.tasks(ctx, `WHERE state = 'running' ORDER BY id`)
}

// RecentTasks returns the newest tasks except for the hidden types, unfinished
// ones first.
func (s *Store) RecentTasks(ctx context.Context, limit int, hidden []string) ([]domain.Task, error) {
	types, err := json.Marshal(append([]string{}, hidden...))
	if err != nil {
		return nil, err
	}
	return s.tasks(ctx, `WHERE type NOT IN (SELECT value FROM json_each(?)) ORDER BY CASE WHEN state IN ('running', 'needs_confirmation') THEN 0 WHEN state = 'queued' THEN 1 ELSE 2 END,
        COALESCE(finished_at, run_after) DESC, id DESC LIMIT ?`, string(types), limit)
}

func (s *Store) tasks(ctx context.Context, where string, args ...any) ([]domain.Task, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+taskColumns+` FROM tasks `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("store: read tasks: %w", err)
	}
	defer rows.Close()
	var out []domain.Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, fmt.Errorf("store: read tasks: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// TaskActive reports whether a task of this type is waiting to run now or
// running.
func (s *Store) TaskActive(ctx context.Context, typ string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE type = ? AND (state = 'running' OR (state = 'queued' AND run_after <= ?))`, typ, stamp(time.Now())).Scan(&n)
	return n > 0, err
}

// PruneTasks deletes finished tasks except the newest keep.
func (s *Store) PruneTasks(ctx context.Context, keep int) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM tasks WHERE state IN ('done', 'failed', 'cancelled') AND id NOT IN (
        SELECT id FROM tasks WHERE state IN ('done', 'failed', 'cancelled') ORDER BY finished_at DESC, id DESC LIMIT ?)`, keep)
	return err
}

// Schedule returns a stored schedule, or nil.
func (s *Store) Schedule(ctx context.Context, key string) (*domain.Schedule, error) {
	out := domain.Schedule{Key: key}
	var seconds int64
	var next, last sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT interval_s, next_run, last_run FROM schedules WHERE key = ?`, key).Scan(&seconds, &next, &last)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: read schedule: %w", err)
	}
	out.Interval, out.Next, out.Last = time.Duration(seconds)*time.Second, parseStamp(next), parseStamp(last)
	return &out, nil
}

// SaveSchedule stores when something runs next.
func (s *Store) SaveSchedule(ctx context.Context, v domain.Schedule) error {
	_, err := s.db.ExecContext(ctx, `
        INSERT INTO schedules(key, interval_s, next_run, last_run) VALUES(?, ?, ?, ?)
        ON CONFLICT(key) DO UPDATE SET interval_s = excluded.interval_s, next_run = excluded.next_run,
            last_run = COALESCE(excluded.last_run, last_run)`, v.Key, int64(v.Interval/time.Second), stamp(v.Next), stampOrNull(v.Last))
	if err != nil {
		return fmt.Errorf("store: save schedule: %w", err)
	}
	return nil
}

// DeleteSchedule forgets a schedule.
func (s *Store) DeleteSchedule(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM schedules WHERE key = ?`, key)
	return err
}

// OpenTasks returns the tasks of a type that are waiting or were running.
func (s *Store) OpenTasks(ctx context.Context, typ string) ([]domain.Task, error) {
	return s.tasks(ctx, `WHERE type = ? AND state IN ('queued', 'running') ORDER BY id`, typ)
}

// DropWaitingTasks removes waiting tasks that other work has covered.
func (s *Store) DropWaitingTasks(ctx context.Context, typ string, keys []string) error {
	for _, key := range keys {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM tasks WHERE type = ? AND dedupe_key = ? AND state = 'queued'`, typ, key); err != nil {
			return fmt.Errorf("store: drop covered tasks: %w", err)
		}
	}
	return nil
}

// FinishInterruptedRuns closes comparisons the last process left unfinished.
func (s *Store) FinishInterruptedRuns(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE scan_runs SET status = 'error', error = 'interrupted by a restart', finished_at = ? WHERE status = 'running'`,
		time.Now().UTC().Format(timeLayout))
	return err
}
