-- Titles TMDB does not know, such as a rare documentary. A person has named them. Outside of
-- the database they have negative numbers, so that nothing takes them for titles of TMDB.
CREATE TABLE own_titles (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    kind       TEXT NOT NULL CHECK(kind IN ('movie', 'series')),
    docs       INTEGER NOT NULL DEFAULT 0, -- a documentary
    name       TEXT NOT NULL CHECK(name <> ''),
    year       INTEGER NOT NULL DEFAULT 0,
    title_id   INTEGER REFERENCES titles(id) ON DELETE SET NULL, -- what it turned out to be
    concealed  INTEGER NOT NULL DEFAULT 0, -- named for something only administrators may know about
    created_at TEXT NOT NULL
);
CREATE INDEX idx_own_titles_title ON own_titles(title_id) WHERE title_id IS NOT NULL;

-- Directories of such titles, or single files that lie with others. What appears there later
-- belongs to them. Kept by path, so that it outlives what is known about the files. Without a
-- title, a person has said that a single file does not belong to the others.
CREATE TABLE own_places (
    place  TEXT PRIMARY KEY, -- as mm_place writes it
    own_id INTEGER REFERENCES own_titles(id) ON DELETE CASCADE,
    doubt  INTEGER NOT NULL DEFAULT 0 -- the right place of a file, but nobody has confirmed what it is
);
CREATE INDEX idx_own_places_title ON own_places(own_id);

-- A file has a title of TMDB or one of these, never both.
ALTER TABLE files ADD COLUMN own_id INTEGER REFERENCES own_titles(id) ON DELETE SET NULL;
CREATE INDEX idx_files_own ON files(own_id) WHERE own_id IS NOT NULL;
