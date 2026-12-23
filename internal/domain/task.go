package domain

import "time"

// TaskState is the state of a background task.
type TaskState string

const (
	TaskQueued            TaskState = "queued"
	TaskRunning           TaskState = "running"
	TaskDone              TaskState = "done"
	TaskFailed            TaskState = "failed"
	TaskCancelled         TaskState = "cancelled"
	TaskNeedsConfirmation TaskState = "needs_confirmation"
)

// Task is one piece of background work.
type Task struct {
	ID          int64
	Type        string
	Lane        string
	Payload     []byte // JSON
	State       TaskState
	Priority    int
	Attempts    int
	MaxAttempts int
	RunAfter    time.Time
	Key         string // equal tasks with the same key wait only once
	Error       string
	CreatedBy   string
	CreatedAt   time.Time
	StartedAt   time.Time
	FinishedAt  time.Time
}

// Schedule says when recurring work runs next. It survives restarts.
type Schedule struct {
	Key      string
	Interval time.Duration
	Next     time.Time
	Last     time.Time
}
