-- Gaps nobody wants to hear about. They count for everybody and are never searched for.
CREATE TABLE hidden_gaps (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    kind       TEXT NOT NULL CHECK(kind IN ('movie', 'series', 'collection')),
    tmdb_id    INTEGER NOT NULL CHECK(tmdb_id > 0),
    season     INTEGER NOT NULL DEFAULT -1, -- -1: all of it, also what is yet to come
    episode    INTEGER NOT NULL DEFAULT -1, -- -1: all of the season, also what is yet to come
    part_id    INTEGER NOT NULL DEFAULT 0,  -- number of the season or episode at TMDB, because the others can change
    name       TEXT NOT NULL,
    part_name  TEXT NOT NULL DEFAULT '',
    part_date  TEXT NOT NULL DEFAULT '',
    reason     TEXT NOT NULL DEFAULT '',
    user_id    INTEGER REFERENCES users(id) ON DELETE SET NULL,
    created_at TEXT NOT NULL,
    UNIQUE(kind, tmdb_id, season, episode, part_id)
);

-- When a movie or season with gaps was looked for without anybody asking. What was found is
-- an ordinary search.
CREATE TABLE gap_searches (
    kind      TEXT NOT NULL,
    tmdb_id   INTEGER NOT NULL,
    season    INTEGER NOT NULL DEFAULT 0, -- 0 for movies and specials
    asked_at  TEXT,                       -- stored before anybody is asked, so nothing is forgotten
    done_at   TEXT,                       -- when there was an answer
    tries     INTEGER NOT NULL DEFAULT 0, -- without anything new, one after the other
    asks      INTEGER NOT NULL DEFAULT 0, -- all questions so far, to go through the episodes
    ahead     INTEGER NOT NULL DEFAULT 0, -- how many questions up to this one were not for older gaps
    dismissed TEXT NOT NULL DEFAULT '[]', -- releases somebody does not want
    PRIMARY KEY(kind, tmdb_id, season)
);

-- Searches can have a new origin. SQLite cannot change the list in place, so the table is
-- built anew together with the one that refers to it.
CREATE TABLE searches_new (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    title_id    INTEGER NOT NULL REFERENCES titles(id) ON DELETE RESTRICT,
    season      INTEGER NOT NULL DEFAULT 0,
    episode     INTEGER NOT NULL DEFAULT 0,
    purpose     TEXT NOT NULL CHECK(purpose IN ('missing', 'smaller', 'better')),
    file_id     INTEGER NOT NULL DEFAULT 0, -- the file a better one is wanted for
    origin      TEXT NOT NULL CHECK(origin IN ('person', 'agent', 'wish', 'gap')),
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
    published  TEXT,
    link       TEXT NOT NULL,
    UNIQUE(search_id, identity)
);
INSERT INTO searches_new(id, title_id, season, episode, purpose, file_id, origin, user_id, agent, concealed, state, problem, names, report, created_at, finished_at)
    SELECT id, title_id, season, episode, purpose, file_id, origin, user_id, agent, concealed, state, problem, names, report, created_at, finished_at FROM searches;
INSERT INTO releases_new(id, search_id, identity, name, indexer_id, indexer, size, grabs, by_id, published, link)
    SELECT id, search_id, identity, name, indexer_id, indexer, size, grabs, by_id, published, link FROM releases;
-- Numbers of deleted searches and releases are not used again.
DELETE FROM sqlite_sequence WHERE name IN ('searches_new', 'releases_new');
INSERT INTO sqlite_sequence(name, seq) SELECT name || '_new', seq FROM sqlite_sequence WHERE name IN ('searches', 'releases');
DROP TABLE releases;
DROP TABLE searches;
ALTER TABLE searches_new RENAME TO searches;
ALTER TABLE releases_new RENAME TO releases;
CREATE INDEX idx_searches_title ON searches(title_id);
