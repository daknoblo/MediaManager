-- Titles people would like the library to get. Season 0 means all of it.
CREATE TABLE wishes (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    title_id   INTEGER NOT NULL REFERENCES titles(id) ON DELETE RESTRICT,
    season     INTEGER NOT NULL DEFAULT 0,
    note       TEXT NOT NULL DEFAULT '',
    state      TEXT NOT NULL CHECK(state IN ('open', 'approved', 'rejected', 'withdrawn')),
    answer     TEXT NOT NULL DEFAULT '',
    decided_by INTEGER REFERENCES users(id) ON DELETE SET NULL,
    decided_at TEXT,
    seen       INTEGER NOT NULL DEFAULT 1, -- the person knows the decision
    created_at TEXT NOT NULL
);
CREATE UNIQUE INDEX idx_wishes_active ON wishes(user_id, title_id, season) WHERE state IN ('open', 'approved');
CREATE INDEX idx_wishes_title ON wishes(title_id);
CREATE INDEX idx_wishes_state ON wishes(state);
