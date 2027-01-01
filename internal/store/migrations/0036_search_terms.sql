-- What somebody wants a title to be searched for by, instead of its name. Titles TMDB does not
-- know have negative numbers here as well.
CREATE TABLE search_terms (
    kind      TEXT NOT NULL CHECK(kind IN ('movie', 'series')),
    tmdb_id   INTEGER NOT NULL CHECK(tmdb_id <> 0),
    term      TEXT NOT NULL CHECK(term <> ''),
    concealed INTEGER NOT NULL DEFAULT 0, -- chosen for something only administrators may know about, beside the one for everybody
    user_id   INTEGER REFERENCES users(id) ON DELETE SET NULL,
    set_at    TEXT NOT NULL,
    PRIMARY KEY(kind, tmdb_id, concealed)
);

-- So that the scheduled check asks for the term and the name in turn.
ALTER TABLE surveys ADD COLUMN asks INTEGER NOT NULL DEFAULT 0;

-- Searches and downloads can also be about a title TMDB does not know. SQLite cannot relax a
-- column in place, so both tables are built anew together with those that refer to them.
CREATE TABLE searches_new (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    title_id    INTEGER REFERENCES titles(id) ON DELETE RESTRICT,
    own_id      INTEGER REFERENCES own_titles(id) ON DELETE RESTRICT,
    season      INTEGER NOT NULL DEFAULT 0,
    episode     INTEGER NOT NULL DEFAULT 0,
    purpose     TEXT NOT NULL CHECK(purpose IN ('missing', 'smaller', 'better')),
    file_id     INTEGER NOT NULL DEFAULT 0, -- the file a better one is wanted for
    origin      TEXT NOT NULL CHECK(origin IN ('person', 'agent', 'wish', 'gap')),
    user_id     INTEGER REFERENCES users(id) ON DELETE SET NULL,
    agent       TEXT NOT NULL DEFAULT '',
    concealed   INTEGER NOT NULL DEFAULT 0, -- concerns files only administrators may see
    term        TEXT NOT NULL DEFAULT '',   -- asked for this time instead of the name
    state       TEXT NOT NULL CHECK(state IN ('queued', 'running', 'waiting', 'done', 'failed', 'cancelled')),
    problem     TEXT NOT NULL DEFAULT '',
    names       TEXT NOT NULL DEFAULT '[]', -- of the title, to recognize it in names of releases
    asked       TEXT NOT NULL DEFAULT '[]', -- what was asked for by name
    report      TEXT NOT NULL DEFAULT '[]',
    created_at  TEXT NOT NULL,
    finished_at TEXT,
    unsure      INTEGER NOT NULL DEFAULT 0, -- for a title TMDB did not know, which was connected with one of TMDB since
    CHECK((title_id IS NULL) <> (own_id IS NULL))
);
CREATE TABLE releases_new (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    search_id  INTEGER NOT NULL REFERENCES searches_new(id) ON DELETE CASCADE,
    identity   TEXT NOT NULL, -- hash of indexer and GUID
    name       TEXT NOT NULL,
    indexer_id INTEGER NOT NULL,
    indexer    TEXT NOT NULL,
    size       INTEGER NOT NULL,
    grabs      INTEGER NOT NULL DEFAULT 0,
    by_id      INTEGER NOT NULL DEFAULT 0, -- the indexer knows which title it is
    by_term    INTEGER NOT NULL DEFAULT 0, -- it only came up because of a term somebody has chosen
    published  TEXT,
    link       TEXT NOT NULL,
    UNIQUE(search_id, identity)
);
CREATE TABLE downloads_new (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    title_id        INTEGER REFERENCES titles(id) ON DELETE RESTRICT,
    own_id          INTEGER REFERENCES own_titles(id) ON DELETE RESTRICT,
    season          INTEGER NOT NULL DEFAULT 0,
    episode         INTEGER NOT NULL DEFAULT 0,
    purpose         TEXT NOT NULL,
    file_id         INTEGER NOT NULL DEFAULT 0,
    identity        TEXT NOT NULL,
    release         TEXT NOT NULL,
    indexer_id      INTEGER NOT NULL,
    indexer         TEXT NOT NULL,
    size            INTEGER NOT NULL,
    link            TEXT NOT NULL,
    origin          TEXT NOT NULL,
    user_id         INTEGER REFERENCES users(id) ON DELETE SET NULL,
    agent           TEXT NOT NULL DEFAULT '',
    concealed       INTEGER NOT NULL DEFAULT 0,
    state           TEXT NOT NULL CHECK(state IN ('waiting', 'submitting', 'unclear', 'queued', 'downloading', 'processing', 'done', 'failed', 'gone', 'cancelled')),
    problem         TEXT NOT NULL DEFAULT '',
    message         TEXT NOT NULL DEFAULT '', -- what SABnzbd says about a failure
    checks          INTEGER NOT NULL DEFAULT 0,
    job             TEXT NOT NULL DEFAULT '',
    known_jobs      TEXT NOT NULL DEFAULT '[]', -- of the same name before the hand-over
    category        TEXT NOT NULL DEFAULT '',
    percent         INTEGER NOT NULL DEFAULT 0,
    storage         TEXT NOT NULL DEFAULT '',
    created_at      TEXT NOT NULL,
    submitted_at    TEXT,
    finished_at     TEXT,
    updated_at      TEXT NOT NULL,
    confirmed_type  TEXT NOT NULL DEFAULT '',
    confirmed_user  INTEGER NOT NULL DEFAULT 0,
    confirmed_token INTEGER NOT NULL DEFAULT 0,
    unsure          INTEGER NOT NULL DEFAULT 0, -- loaded for a title TMDB did not know, which was connected with one of TMDB since
    CHECK((title_id IS NULL) <> (own_id IS NULL))
);
CREATE TABLE download_files_new (
    download_id INTEGER PRIMARY KEY REFERENCES downloads_new(id) ON DELETE CASCADE,
    data        BLOB NOT NULL
);

INSERT INTO searches_new(id, title_id, season, episode, purpose, file_id, origin, user_id, agent, concealed, state, problem, names, report, created_at, finished_at)
    SELECT id, title_id, season, episode, purpose, file_id, origin, user_id, agent, concealed, state, problem, names, report, created_at, finished_at FROM searches;
INSERT INTO releases_new(id, search_id, identity, name, indexer_id, indexer, size, grabs, by_id, published, link)
    SELECT id, search_id, identity, name, indexer_id, indexer, size, grabs, by_id, published, link FROM releases;
INSERT INTO downloads_new(id, title_id, season, episode, purpose, file_id, identity, release, indexer_id, indexer, size, link, origin, user_id, agent, concealed, state, problem, message, checks, job, known_jobs,
        category, percent, storage, created_at, submitted_at, finished_at, updated_at, confirmed_type, confirmed_user, confirmed_token)
    SELECT id, title_id, season, episode, purpose, file_id, identity, release, indexer_id, indexer, size, link, origin, user_id, agent, concealed, state, problem, message, checks, job, known_jobs,
        category, percent, storage, created_at, submitted_at, finished_at, updated_at, confirmed_type, confirmed_user, confirmed_token FROM downloads;
INSERT INTO download_files_new(download_id, data) SELECT download_id, data FROM download_files;

-- Numbers of what was deleted are not used again.
DELETE FROM sqlite_sequence WHERE name IN ('searches_new', 'releases_new', 'downloads_new');
INSERT INTO sqlite_sequence(name, seq) SELECT name || '_new', seq FROM sqlite_sequence WHERE name IN ('searches', 'releases', 'downloads');

DROP TABLE releases;
DROP TABLE searches;
DROP TABLE download_files;
DROP TABLE downloads;
ALTER TABLE searches_new RENAME TO searches;
ALTER TABLE releases_new RENAME TO releases;
ALTER TABLE downloads_new RENAME TO downloads;
ALTER TABLE download_files_new RENAME TO download_files;

CREATE INDEX idx_searches_title ON searches(title_id);
CREATE INDEX idx_searches_own ON searches(own_id) WHERE own_id IS NOT NULL;
CREATE UNIQUE INDEX idx_downloads_job ON downloads(job) WHERE job <> '';
CREATE INDEX idx_downloads_title ON downloads(title_id);
CREATE INDEX idx_downloads_own ON downloads(own_id) WHERE own_id IS NOT NULL;
CREATE INDEX idx_downloads_state ON downloads(state);
CREATE INDEX idx_downloads_identity ON downloads(identity);
