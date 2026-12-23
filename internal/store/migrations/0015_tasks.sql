-- Background work that survives a restart. A task that was running when the
-- process ended is picked up again at the next start.
CREATE TABLE tasks (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    type         TEXT NOT NULL,
    lane         TEXT NOT NULL,
    payload      TEXT NOT NULL DEFAULT '{}',
    state        TEXT NOT NULL CHECK(state IN ('queued', 'running', 'done', 'failed', 'cancelled', 'needs_confirmation')),
    priority     INTEGER NOT NULL DEFAULT 0,
    attempts     INTEGER NOT NULL DEFAULT 0,
    max_attempts INTEGER NOT NULL DEFAULT 1,
    run_after    TEXT NOT NULL,
    dedupe_key   TEXT NOT NULL DEFAULT '',
    error        TEXT NOT NULL DEFAULT '',
    created_by   TEXT NOT NULL DEFAULT '',
    created_at   TEXT NOT NULL,
    started_at   TEXT,
    finished_at  TEXT
);
CREATE UNIQUE INDEX idx_tasks_waiting ON tasks(dedupe_key)
    WHERE dedupe_key <> '' AND state IN ('queued', 'needs_confirmation');
CREATE INDEX idx_tasks_state ON tasks(state, run_after);

CREATE TABLE schedules (
    key        TEXT PRIMARY KEY,
    interval_s INTEGER NOT NULL,
    next_run   TEXT NOT NULL,
    last_run   TEXT
);
