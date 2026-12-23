-- The title model: one row per movie, series, season and episode. The gap search,
-- the calendar and personal lists all refer to it.
CREATE TABLE collections (
    tmdb_id      INTEGER PRIMARY KEY CHECK(tmdb_id > 0),
    name         TEXT NOT NULL DEFAULT '',
    poster       TEXT NOT NULL DEFAULT '',
    language     TEXT NOT NULL DEFAULT '',
    fetched_at   TEXT,
    expires_at   TEXT,
    attempted_at TEXT,
    used_at      TEXT
);

-- Rows without fetched_at are placeholders: identity and what a list said.
CREATE TABLE titles (
    id                INTEGER PRIMARY KEY,
    kind              TEXT NOT NULL CHECK(kind IN ('movie', 'series')),
    tmdb_id           INTEGER NOT NULL CHECK(tmdb_id > 0),
    imdb_id           TEXT NOT NULL DEFAULT '',
    name              TEXT NOT NULL DEFAULT '',
    name_original     TEXT NOT NULL DEFAULT '',
    year              INTEGER NOT NULL DEFAULT 0,
    release_date      TEXT NOT NULL DEFAULT '',
    last_air_date     TEXT NOT NULL DEFAULT '',
    status            TEXT NOT NULL DEFAULT '',
    in_production     INTEGER NOT NULL DEFAULT 0,
    poster            TEXT NOT NULL DEFAULT '',
    overview          TEXT NOT NULL DEFAULT '',
    runtime           INTEGER NOT NULL DEFAULT 0,
    rating            REAL NOT NULL DEFAULT 0,
    votes             INTEGER NOT NULL DEFAULT 0,
    genres            TEXT NOT NULL DEFAULT '[]',
    original_language TEXT NOT NULL DEFAULT '',
    country           TEXT NOT NULL DEFAULT '',
    collection_id     INTEGER REFERENCES collections(tmdb_id) ON DELETE SET NULL,
    next_episode      TEXT,
    monitored         INTEGER NOT NULL DEFAULT 0,
    monitored_at      TEXT,
    language          TEXT NOT NULL DEFAULT '',
    region            TEXT NOT NULL DEFAULT '',
    fetched_at        TEXT,
    expires_at        TEXT,
    attempted_at      TEXT,
    used_at           TEXT, -- by the shared inventory
    viewed_at         TEXT, -- by individual people
    UNIQUE(kind, tmdb_id)
);
CREATE INDEX idx_titles_expires ON titles(expires_at) WHERE expires_at IS NOT NULL;
CREATE INDEX idx_titles_monitored ON titles(monitored) WHERE monitored = 1;
CREATE INDEX idx_titles_collection ON titles(collection_id);

CREATE TABLE collection_parts (
    collection_id INTEGER NOT NULL REFERENCES collections(tmdb_id) ON DELETE CASCADE,
    title_id      INTEGER NOT NULL REFERENCES titles(id) ON DELETE CASCADE,
    position      INTEGER NOT NULL,
    PRIMARY KEY(collection_id, title_id)
);
CREATE INDEX idx_collection_parts_title ON collection_parts(title_id);

CREATE TABLE seasons (
    id            INTEGER PRIMARY KEY,
    title_id      INTEGER NOT NULL REFERENCES titles(id) ON DELETE CASCADE,
    number        INTEGER NOT NULL,
    tmdb_id       INTEGER NOT NULL DEFAULT 0,
    name          TEXT NOT NULL DEFAULT '',
    air_date      TEXT NOT NULL DEFAULT '',
    poster        TEXT NOT NULL DEFAULT '',
    episode_count INTEGER NOT NULL DEFAULT 0,
    position      INTEGER NOT NULL DEFAULT 0,
    language      TEXT NOT NULL DEFAULT '',
    fetched_at    TEXT,
    expires_at    TEXT,
    attempted_at  TEXT,
    UNIQUE(title_id, number)
);
CREATE INDEX idx_seasons_expires ON seasons(expires_at) WHERE expires_at IS NOT NULL;

CREATE TABLE episodes (
    id        INTEGER PRIMARY KEY,
    season_id INTEGER NOT NULL REFERENCES seasons(id) ON DELETE CASCADE,
    number    INTEGER NOT NULL,
    tmdb_id   INTEGER NOT NULL DEFAULT 0,
    name      TEXT NOT NULL DEFAULT '',
    air_date  TEXT NOT NULL DEFAULT '',
    runtime   INTEGER NOT NULL DEFAULT 0,
    rating    REAL NOT NULL DEFAULT 0,
    position  INTEGER NOT NULL,
    UNIQUE(season_id, number)
);
CREATE INDEX idx_episodes_air_date ON episodes(air_date);

-- When and where a movie is released, and who offers a title. Both hold only the
-- configured region (titles.region).
CREATE TABLE title_releases (
    title_id INTEGER NOT NULL REFERENCES titles(id) ON DELETE CASCADE,
    kind     TEXT NOT NULL,
    date     TEXT NOT NULL,
    PRIMARY KEY(title_id, kind)
);
CREATE TABLE title_providers (
    title_id    INTEGER NOT NULL REFERENCES titles(id) ON DELETE CASCADE,
    provider_id INTEGER NOT NULL,
    offer       TEXT NOT NULL,
    PRIMARY KEY(title_id, provider_id, offer)
);

-- The virtual collection becomes a mark on the title.
INSERT INTO titles(kind, tmdb_id, name, year, poster, monitored, monitored_at)
    SELECT lower(media_type), tmdb_id, title, year, poster, 1, added_at FROM virtual_entries;
DROP TABLE virtual_entries;

-- Cached lists and searches get their own lifetime. Existing entries count as
-- expired and are replaced when they are needed again.
ALTER TABLE tmdb_cache ADD COLUMN expires_at TEXT;
