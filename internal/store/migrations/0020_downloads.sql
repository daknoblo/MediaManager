-- Searching for releases and handing them over to SABnzbd.
ALTER TABLE titles ADD COLUMN tvdb_id INTEGER NOT NULL DEFAULT 0;

-- Season 0 and episode 0 mean all of a title. Season 0 with an episode is a special.
CREATE TABLE searches (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    title_id    INTEGER NOT NULL REFERENCES titles(id) ON DELETE RESTRICT,
    season      INTEGER NOT NULL DEFAULT 0,
    episode     INTEGER NOT NULL DEFAULT 0,
    purpose     TEXT NOT NULL CHECK(purpose IN ('missing', 'smaller', 'better')),
    file_id     INTEGER NOT NULL DEFAULT 0, -- the file a better one is wanted for
    origin      TEXT NOT NULL CHECK(origin IN ('person', 'agent', 'wish')),
    user_id     INTEGER REFERENCES users(id) ON DELETE SET NULL,
    agent       TEXT NOT NULL DEFAULT '',
    concealed   INTEGER NOT NULL DEFAULT 0, -- concerns files only administrators may see
    state       TEXT NOT NULL CHECK(state IN ('queued', 'running', 'waiting', 'done', 'failed', 'cancelled')),
    problem     TEXT NOT NULL DEFAULT '',
    names       TEXT NOT NULL DEFAULT '[]', -- of the title, to recognize it in names of releases
    report      TEXT NOT NULL DEFAULT '[]',
    created_at  TEXT NOT NULL,
    finished_at TEXT
);
CREATE INDEX idx_searches_title ON searches(title_id);

-- What indexers offered. The link leads to the file through Prowlarr and is secret.
CREATE TABLE releases (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    search_id  INTEGER NOT NULL REFERENCES searches(id) ON DELETE CASCADE,
    identity   TEXT NOT NULL, -- hash of indexer and GUID
    name       TEXT NOT NULL,
    indexer_id INTEGER NOT NULL,
    indexer    TEXT NOT NULL,
    size       INTEGER NOT NULL,
    grabs      INTEGER NOT NULL DEFAULT 0,
    by_id      INTEGER NOT NULL DEFAULT 0, -- the indexer knows which title it is
    published  TEXT,
    link       TEXT NOT NULL,
    UNIQUE(search_id, identity)
);

-- One line per confirmed release. The state is stored before anything happens
-- outside, so that an interrupted hand-over is never simply repeated:
-- waiting -> submitting -> queued | unclear, and unclear until SABnzbd was asked.
CREATE TABLE downloads (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    title_id     INTEGER NOT NULL REFERENCES titles(id) ON DELETE RESTRICT,
    season       INTEGER NOT NULL DEFAULT 0,
    episode      INTEGER NOT NULL DEFAULT 0,
    purpose      TEXT NOT NULL,
    file_id      INTEGER NOT NULL DEFAULT 0,
    identity     TEXT NOT NULL,
    release      TEXT NOT NULL,
    indexer_id   INTEGER NOT NULL,
    indexer      TEXT NOT NULL,
    size         INTEGER NOT NULL,
    link         TEXT NOT NULL,
    origin       TEXT NOT NULL,
    user_id      INTEGER REFERENCES users(id) ON DELETE SET NULL,
    agent        TEXT NOT NULL DEFAULT '',
    concealed    INTEGER NOT NULL DEFAULT 0,
    state        TEXT NOT NULL CHECK(state IN ('waiting', 'submitting', 'unclear', 'queued', 'downloading', 'processing', 'done', 'failed', 'gone', 'cancelled')),
    problem      TEXT NOT NULL DEFAULT '',
    message      TEXT NOT NULL DEFAULT '', -- what SABnzbd says about a failure
    checks       INTEGER NOT NULL DEFAULT 0,
    job          TEXT NOT NULL DEFAULT '',
    known_jobs   TEXT NOT NULL DEFAULT '[]', -- of the same name before the hand-over
    category     TEXT NOT NULL DEFAULT '',
    percent      INTEGER NOT NULL DEFAULT 0,
    storage      TEXT NOT NULL DEFAULT '',
    created_at   TEXT NOT NULL,
    submitted_at TEXT,
    finished_at  TEXT,
    updated_at   TEXT NOT NULL
);
CREATE UNIQUE INDEX idx_downloads_job ON downloads(job) WHERE job <> '';
CREATE UNIQUE INDEX idx_downloads_active ON downloads(identity)
    WHERE state IN ('waiting', 'submitting', 'unclear', 'queued', 'downloading', 'processing');
CREATE INDEX idx_downloads_title ON downloads(title_id);
CREATE INDEX idx_downloads_state ON downloads(state);

-- NZB files between loading and hand-over.
CREATE TABLE download_files (
    download_id INTEGER PRIMARY KEY REFERENCES downloads(id) ON DELETE CASCADE,
    data        BLOB NOT NULL
);

-- What somebody was shown before deleting. Only that can be deleted, once.
CREATE TABLE removals (
    id         TEXT PRIMARY KEY,
    actor      TEXT NOT NULL,
    items      TEXT NOT NULL,
    created_at TEXT NOT NULL,
    used_at    TEXT
);
