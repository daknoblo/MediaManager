-- What a plan that deletes whole titles is about: the titles, what stays and why, and what has to
-- be typed to confirm it.
CREATE TABLE title_removals (
    plan_id TEXT PRIMARY KEY REFERENCES file_plans(id) ON DELETE CASCADE,
    data    TEXT NOT NULL
);

-- Titles somebody wants to keep: they are never suggested for deletion, to nobody.
CREATE TABLE kept_titles (
    kind       TEXT NOT NULL CHECK(kind IN ('movie', 'series')),
    tmdb_id    INTEGER NOT NULL, -- negative for titles TMDB does not know
    user_id    INTEGER REFERENCES users(id) ON DELETE SET NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY(kind, tmdb_id)
);

-- Nothing in such a library is ever suggested for deletion.
ALTER TABLE folders ADD COLUMN spared INTEGER NOT NULL DEFAULT 0;

-- A plan can be about whole titles. The column is replaced and not the table, whose steps would
-- go with it.
DROP INDEX idx_file_plans_ref;
ALTER TABLE file_plans RENAME COLUMN kind TO former_kind;
ALTER TABLE file_plans ADD COLUMN kind TEXT NOT NULL DEFAULT 'sort' CHECK(kind IN ('sort', 'versions', 'download', 'titles'));
UPDATE file_plans SET kind = former_kind;
ALTER TABLE file_plans DROP COLUMN former_kind;
CREATE INDEX idx_file_plans_ref ON file_plans(kind, ref);
