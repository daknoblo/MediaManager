-- Where a file of the library came from. Its old names can speak of another year than the new
-- ones, and then it is never a version of anything. It is kept by path and not with the file,
-- so that it outlives a folder that is removed and added again.
CREATE TABLE file_origins (
    path   TEXT PRIMARY KEY, -- as mm_place writes it
    size   INTEGER NOT NULL, -- another file of this name has nothing to do with it
    places TEXT NOT NULL     -- all earlier paths, the first one first
);
INSERT INTO file_origins(path, size, places)
    SELECT mm_place(found), size, json_array(source) FROM sort_decisions WHERE found <> '' AND mm_place(found) <> mm_place(source) ORDER BY id
    ON CONFLICT(path) DO UPDATE SET size = excluded.size, places = excluded.places;
INSERT INTO file_origins(path, size, places)
    SELECT mm_place(target), size, json_array(source) FROM file_steps WHERE kind = 'move' AND state = 'done' ORDER BY id
    ON CONFLICT(path) DO UPDATE SET size = excluded.size, places = excluded.places;
-- A file that replaced another one was moved twice.
UPDATE file_origins AS o SET places = (SELECT json_insert(p.places, '$[#]', json_extract(o.places, '$[0]')) FROM file_origins p WHERE p.path = mm_place(json_extract(o.places, '$[0]')))
    WHERE EXISTS (SELECT 1 FROM file_origins p WHERE p.path = mm_place(json_extract(o.places, '$[0]')) AND p.path <> o.path);

-- What was done with the files of one title.
CREATE INDEX idx_file_steps_title ON file_steps(json_extract(note, '$.tmdbId')) WHERE json_valid(note);
