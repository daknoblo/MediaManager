-- Media folders below the root and the video files in them. Paths are relative.
CREATE TABLE folders (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    path         TEXT NOT NULL UNIQUE,
    role         TEXT NOT NULL CHECK(role IN ('download', 'movies', 'series', 'docs', 'other')),
    admin_only   INTEGER NOT NULL DEFAULT 0,
    created_at   TEXT NOT NULL,
    scanned_at   TEXT, -- last time everything could be read
    attempted_at TEXT,
    problem      TEXT NOT NULL DEFAULT ''
);

-- A file that is gone stays for a while: if it comes back or was only moved,
-- nothing has to be examined again.
CREATE TABLE files (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    folder_id     INTEGER NOT NULL REFERENCES folders(id) ON DELETE CASCADE,
    path          TEXT NOT NULL,
    size          INTEGER NOT NULL,
    mtime_ns      INTEGER NOT NULL,
    state         TEXT NOT NULL DEFAULT 'present' CHECK(state IN ('present', 'unconfirmed', 'gone')),
    first_seen    TEXT NOT NULL,
    last_seen     TEXT NOT NULL,
    parsed        TEXT NOT NULL DEFAULT '{}',
    parser        INTEGER NOT NULL DEFAULT 0, -- version that read the name
    match         TEXT NOT NULL DEFAULT 'new' CHECK(match IN ('new', 'found', 'manual', 'review', 'ignored', 'none')),
    reason        TEXT NOT NULL DEFAULT '',
    title_id      INTEGER REFERENCES titles(id) ON DELETE SET NULL,
    season        INTEGER NOT NULL DEFAULT 0,
    episodes      TEXT NOT NULL DEFAULT '[]',
    probe         TEXT NOT NULL DEFAULT '' CHECK(probe IN ('', 'ok', 'failed', 'retry')),
    probe_error   TEXT NOT NULL DEFAULT '',
    probe_version INTEGER NOT NULL DEFAULT 0,
    technical     TEXT NOT NULL DEFAULT '{}',
    UNIQUE(folder_id, path)
);
CREATE INDEX idx_files_title ON files(title_id) WHERE title_id IS NOT NULL;
CREATE INDEX idx_files_content ON files(size, mtime_ns);

-- What the owner prefers and how often folders are read.
CREATE TABLE inventory_settings (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);

-- Answers of a language model about variants, by what it was asked.
CREATE TABLE quality_advice (
    signature  TEXT PRIMARY KEY,
    state      TEXT NOT NULL CHECK(state IN ('asked', 'done', 'failed')),
    file_id    INTEGER NOT NULL DEFAULT 0, -- 0 if the model has no preference
    reason     TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);
