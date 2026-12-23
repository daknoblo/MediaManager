-- Personal lists. Every row belongs to one account and disappears with it.
CREATE TABLE user_titles (
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    title_id   INTEGER NOT NULL REFERENCES titles(id) ON DELETE RESTRICT,
    status     TEXT NOT NULL CHECK(status IN ('planned', 'watching', 'watched', 'dropped')),
    source     TEXT NOT NULL DEFAULT 'manual',
    updated_at TEXT NOT NULL,
    PRIMARY KEY(user_id, title_id)
);
CREATE INDEX idx_user_titles_title ON user_titles(title_id);

-- Streaming services TMDB knows, per region. Services that disappear become
-- inactive. group_key joins variants of one service and never changes once
-- assigned, because personal choices refer to it.
CREATE TABLE providers (
    region         TEXT NOT NULL,
    tmdb_id        INTEGER NOT NULL,
    name           TEXT NOT NULL,
    logo           TEXT NOT NULL DEFAULT '',
    priority       INTEGER NOT NULL DEFAULT 0,
    movies         INTEGER NOT NULL DEFAULT 0,
    series         INTEGER NOT NULL DEFAULT 0,
    group_key      TEXT NOT NULL,
    group_override TEXT NOT NULL DEFAULT '',
    active         INTEGER NOT NULL DEFAULT 1,
    seen_at        TEXT NOT NULL,
    PRIMARY KEY(region, tmdb_id)
);

CREATE TABLE user_providers (
    user_id        INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider_group TEXT NOT NULL,
    subscribed     INTEGER NOT NULL DEFAULT 0,
    wanted         INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY(user_id, provider_group)
);
