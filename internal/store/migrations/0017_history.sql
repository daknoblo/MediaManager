-- What people have watched. Every row belongs to one account and disappears with
-- it; deleting the history removes all of these except ratings, dismissals and
-- the link to a media server.

CREATE TABLE imports (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    source     TEXT NOT NULL,
    state      TEXT NOT NULL CHECK(state IN ('matching', 'ready', 'done')),
    language   TEXT NOT NULL DEFAULT '',
    added      INTEGER NOT NULL DEFAULT 0,
    known      INTEGER NOT NULL DEFAULT 0, -- lines an earlier import already had
    skipped    INTEGER NOT NULL DEFAULT 0,
    invalid    INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    applied_at TEXT
);
CREATE UNIQUE INDEX idx_imports_open ON imports(user_id) WHERE state <> 'done';

-- One title as a file calls it, and what it is. The next import uses the answer
-- again, whether it was found or chosen.
CREATE TABLE import_titles (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    source     TEXT NOT NULL,
    key        TEXT NOT NULL,           -- normalized name
    cluster    TEXT NOT NULL,           -- names that probably belong together
    name       TEXT NOT NULL,
    series     INTEGER NOT NULL DEFAULT 0, -- the file says so
    state      TEXT NOT NULL CHECK(state IN ('new', 'matched', 'review', 'ignored')),
    title_id   INTEGER REFERENCES titles(id) ON DELETE RESTRICT,
    confidence REAL NOT NULL DEFAULT 0,
    decided    INTEGER NOT NULL DEFAULT 0, -- by the person
    episodes   INTEGER NOT NULL DEFAULT 0, -- its episodes still have to be found
    candidates TEXT NOT NULL DEFAULT '[]',
    UNIQUE(user_id, source, key)
);
CREATE INDEX idx_import_titles_title ON import_titles(title_id);
CREATE INDEX idx_import_titles_state ON import_titles(user_id, state);

CREATE TABLE import_rows (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id         INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    import_id       INTEGER NOT NULL REFERENCES imports(id) ON DELETE CASCADE,
    import_title_id INTEGER NOT NULL REFERENCES import_titles(id) ON DELETE CASCADE,
    raw_title       TEXT NOT NULL,
    watched_on      TEXT NOT NULL,
    season          INTEGER NOT NULL DEFAULT 0,
    episode         TEXT NOT NULL DEFAULT '',
    number          INTEGER NOT NULL DEFAULT 0,
    dedupe_key      TEXT NOT NULL,
    found_season    INTEGER, -- NULL while unknown
    found_number    INTEGER,
    UNIQUE(user_id, dedupe_key)
);
CREATE INDEX idx_import_rows_import ON import_rows(import_id);
CREATE INDEX idx_import_rows_title ON import_rows(import_title_id);

-- season and number are 0 for movies; NULL means that only the series is known.
CREATE TABLE watch_events (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    title_id   INTEGER NOT NULL REFERENCES titles(id) ON DELETE RESTRICT,
    season     INTEGER,
    number     INTEGER,
    watched_on TEXT NOT NULL DEFAULT '',
    source     TEXT NOT NULL,
    row_id     INTEGER REFERENCES import_rows(id) ON DELETE CASCADE,
    UNIQUE(user_id, source, title_id, season, number, watched_on)
);
CREATE INDEX idx_watch_events_title ON watch_events(title_id);
CREATE INDEX idx_watch_events_row ON watch_events(row_id);

-- Which account of a media server belongs to a person, chosen by administrators.
CREATE TABLE media_server_users (
    user_id       INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    source_id     TEXT NOT NULL,
    external_id   TEXT NOT NULL,
    external_name TEXT NOT NULL,
    synced_at     TEXT,
    PRIMARY KEY(user_id, source_id)
);

CREATE TABLE user_settings (
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    key     TEXT NOT NULL,
    value   TEXT NOT NULL,
    PRIMARY KEY(user_id, key)
);

CREATE TABLE user_ratings (
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    title_id   INTEGER NOT NULL REFERENCES titles(id) ON DELETE RESTRICT,
    rating     INTEGER NOT NULL CHECK(rating IN (-1, 1, 2)),
    updated_at TEXT NOT NULL,
    PRIMARY KEY(user_id, title_id)
);
CREATE INDEX idx_user_ratings_title ON user_ratings(title_id);

-- Suggestions carry their own copy of the metadata, so that the shared title
-- model does not tell what was suggested to whom.
CREATE TABLE user_suggestions (
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    origin  TEXT NOT NULL CHECK(origin IN ('rules', 'ai')),
    kind    TEXT NOT NULL,
    tmdb_id INTEGER NOT NULL,
    score   REAL NOT NULL,
    data    TEXT NOT NULL,
    PRIMARY KEY(user_id, origin, kind, tmdb_id)
);

CREATE TABLE user_dismissed (
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    kind       TEXT NOT NULL,
    tmdb_id    INTEGER NOT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY(user_id, kind, tmdb_id)
);
