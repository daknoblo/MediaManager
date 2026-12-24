-- Looking for smaller and better releases of what is there, a few titles a day. A row says
-- when a movie or season was asked for the last time and what was worth telling. There are no
-- links: whoever wants one of them searches again and chooses.
CREATE TABLE surveys (
    kind      TEXT NOT NULL,
    tmdb_id   INTEGER NOT NULL,
    season    INTEGER NOT NULL DEFAULT 0, -- 0 for movies
    asked_at  TEXT NOT NULL,              -- stored before anybody is asked, so nothing is forgotten
    done_at   TEXT,                       -- when there was an answer
    names     TEXT NOT NULL DEFAULT '[]',
    hits      TEXT NOT NULL DEFAULT '[]',
    dismissed TEXT NOT NULL DEFAULT '[]', -- releases somebody does not want to hear about
    PRIMARY KEY(kind, tmdb_id, season)
);
CREATE INDEX idx_surveys_asked ON surveys(asked_at);
