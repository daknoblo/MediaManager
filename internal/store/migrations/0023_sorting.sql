-- Sorting finished downloads into the library, and every change of a media file.

-- What a folder is for in words, for people and for a language model. Paths are below
-- the root and need not be media folders themselves.
CREATE TABLE folder_notes (
    path       TEXT PRIMARY KEY,
    note       TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

-- What somebody was shown and then confirmed. The steps are the journal: each is stored
-- before anything happens to a file, so that after a crash it is known what was going on.
CREATE TABLE file_plans (
    id           TEXT PRIMARY KEY,
    kind         TEXT NOT NULL CHECK(kind IN ('sort', 'versions', 'download')),
    ref          TEXT NOT NULL DEFAULT '', -- item of the intake or job of SABnzbd
    actor_type   TEXT NOT NULL,
    user_id      INTEGER NOT NULL DEFAULT 0,
    token_id     INTEGER NOT NULL DEFAULT 0,
    actor        TEXT NOT NULL,            -- name for display
    concealed    INTEGER NOT NULL DEFAULT 0,
    state        TEXT NOT NULL CHECK(state IN ('open', 'confirmed', 'done', 'partly', 'failed')),
    problem      TEXT NOT NULL DEFAULT '', -- why it waits
    created_at   TEXT NOT NULL,
    confirmed_at TEXT,
    finished_at  TEXT
);
CREATE INDEX idx_file_plans_state ON file_plans(state, created_at);
CREATE INDEX idx_file_plans_ref ON file_plans(kind, ref);

CREATE TABLE file_steps (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    plan_id     TEXT NOT NULL REFERENCES file_plans(id) ON DELETE CASCADE,
    seq         INTEGER NOT NULL,
    kind        TEXT NOT NULL CHECK(kind IN ('move', 'delete', 'tidy')),
    source      TEXT NOT NULL,
    target      TEXT NOT NULL DEFAULT '',
    size        INTEGER NOT NULL DEFAULT 0,
    mtime_ns    INTEGER NOT NULL DEFAULT 0,
    print       TEXT NOT NULL DEFAULT '',   -- hash of some places of the content
    survivors   TEXT NOT NULL DEFAULT '[]', -- one of them has to be there when it is deleted
    needs       INTEGER NOT NULL DEFAULT -1, -- step that has to be done before
    rule        TEXT NOT NULL DEFAULT '',   -- why it may be deleted without a person
    note        TEXT NOT NULL DEFAULT '{}',
    state       TEXT NOT NULL CHECK(state IN ('planned', 'working', 'done', 'failed', 'unclear')),
    phase       TEXT NOT NULL DEFAULT '',
    aside       TEXT NOT NULL DEFAULT '',   -- where the source waits for its end
    partial     TEXT NOT NULL DEFAULT '',   -- where a copy grows
    checksum    TEXT NOT NULL DEFAULT '',
    problem     TEXT NOT NULL DEFAULT '',
    started_at  TEXT,
    finished_at TEXT,
    UNIQUE(plan_id, seq)
);
CREATE INDEX idx_file_steps_finished ON file_steps(finished_at) WHERE finished_at IS NOT NULL;

-- Entries of the download folders.
CREATE TABLE intake_items (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    folder_id    INTEGER NOT NULL REFERENCES folders(id) ON DELETE CASCADE,
    name         TEXT NOT NULL,
    directory    INTEGER NOT NULL,
    state        TEXT NOT NULL CHECK(state IN ('waiting', 'review', 'certain', 'working', 'done', 'kept', 'gone')),
    reason       TEXT NOT NULL DEFAULT '',
    listing      TEXT NOT NULL DEFAULT '[]', -- files with size and time
    signature    TEXT NOT NULL DEFAULT '',
    stable_since TEXT NOT NULL,
    proposal     TEXT NOT NULL DEFAULT '{}',
    choice       TEXT NOT NULL DEFAULT '{}', -- what a person decided about the title and place
    download_id  INTEGER NOT NULL DEFAULT 0,
    first_seen   TEXT NOT NULL,
    updated_at   TEXT NOT NULL,
    UNIQUE(folder_id, name)
);
CREATE INDEX idx_intake_state ON intake_items(state);

-- What MediaManager would have done with a file, to compare it with where the file ends
-- up when another program sorts it.
CREATE TABLE sort_decisions (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    folder_id  INTEGER NOT NULL,
    item       TEXT NOT NULL,
    source     TEXT NOT NULL,
    size       INTEGER NOT NULL,
    mtime_ns   INTEGER NOT NULL,
    action     TEXT NOT NULL CHECK(action IN ('move', 'delete', 'keep')),
    target     TEXT NOT NULL DEFAULT '',
    certain    INTEGER NOT NULL DEFAULT 0, -- it would have happened without a person
    confidence INTEGER NOT NULL DEFAULT 0,
    reason     TEXT NOT NULL DEFAULT '',
    decided_by TEXT NOT NULL DEFAULT '',   -- name of the person, empty for MediaManager
    title      TEXT NOT NULL DEFAULT '{}',
    concealed  INTEGER NOT NULL DEFAULT 0,
    decided_at TEXT NOT NULL,
    left_at    TEXT, -- since when the file is not where it was
    outcome    TEXT NOT NULL DEFAULT '',
    found      TEXT NOT NULL DEFAULT '',
    checked_at TEXT,
    UNIQUE(source, size, mtime_ns)
);
CREATE INDEX idx_sort_decisions_outcome ON sort_decisions(outcome);

-- From this version on MediaManager can change files. Nobody has agreed to that yet, so
-- it only shows what it would do until an administrator decides otherwise. Whoever let
-- MediaManager load before keeps that.
UPDATE settings SET value = json_set(value,
        '$.loadInPreview', json(CASE WHEN COALESCE(json_extract(value, '$.whatIf'), 0) THEN 'false' ELSE 'true' END),
        '$.whatIf', json('true')),
    revision = revision + 1
    WHERE key = 'safety' AND json_valid(value);
