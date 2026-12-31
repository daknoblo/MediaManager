-- A wish can come true before anybody has decided about it. SQLite cannot change the list of
-- states in place, so the table is built anew. Nothing refers to it.
CREATE TABLE wishes_new (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    title_id   INTEGER NOT NULL REFERENCES titles(id) ON DELETE RESTRICT,
    season     INTEGER NOT NULL DEFAULT 0,
    note       TEXT NOT NULL DEFAULT '',
    state      TEXT NOT NULL CHECK(state IN ('open', 'approved', 'rejected', 'withdrawn', 'fulfilled')),
    answer     TEXT NOT NULL DEFAULT '',
    decided_by INTEGER REFERENCES users(id) ON DELETE SET NULL,
    decided_at TEXT,
    seen       INTEGER NOT NULL DEFAULT 1, -- the person knows the decision
    created_at TEXT NOT NULL
);
INSERT INTO wishes_new(id, user_id, title_id, season, note, state, answer, decided_by, decided_at, seen, created_at)
    SELECT id, user_id, title_id, season, note, state, answer, decided_by, decided_at, seen, created_at FROM wishes;
-- Numbers of deleted wishes are not used again.
DELETE FROM sqlite_sequence WHERE name = 'wishes_new';
INSERT INTO sqlite_sequence(name, seq) SELECT 'wishes_new', seq FROM sqlite_sequence WHERE name = 'wishes';
DROP TABLE wishes;
ALTER TABLE wishes_new RENAME TO wishes;
CREATE UNIQUE INDEX idx_wishes_active ON wishes(user_id, title_id, season) WHERE state IN ('open', 'approved');
CREATE INDEX idx_wishes_title ON wishes(title_id);
CREATE INDEX idx_wishes_state ON wishes(state);
