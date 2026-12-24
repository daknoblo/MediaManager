-- Where a file of the library came from. Its old names can speak of another year than the new
-- ones, and then it is never a version of anything. It is kept by path and not with the file,
-- so that it outlives a folder that is removed and added again.
CREATE TABLE file_origins (
    path     TEXT NOT NULL,    -- as mm_place writes it
    size     INTEGER NOT NULL, -- another file of this name has nothing to do with it
    mtime_ns INTEGER NOT NULL, -- with the size it tells which file it was, if its folder gets another path
    places   TEXT NOT NULL,    -- all earlier paths, the first one first
    PRIMARY KEY(path, size)
);
CREATE INDEX idx_file_origins_size ON file_origins(size);
CREATE INDEX idx_sort_decisions_content ON sort_decisions(size, mtime_ns);
-- If two files of the same size were at one place, the names of both are kept.
INSERT INTO file_origins(path, size, mtime_ns, places)
    SELECT mm_place(target), size, mtime_ns, json_array(source) FROM file_steps WHERE kind = 'move' AND state = 'done' ORDER BY id
    ON CONFLICT(path, size) DO UPDATE SET mtime_ns = excluded.mtime_ns, places = json_insert(places, '$[#]', json_extract(excluded.places, '$[0]'));
INSERT INTO file_origins(path, size, mtime_ns, places)
    SELECT mm_place(found), size, mtime_ns, json_array(source) FROM sort_decisions WHERE found <> '' AND mm_place(found) <> mm_place(source) ORDER BY id
    ON CONFLICT(path, size) DO UPDATE SET mtime_ns = excluded.mtime_ns, places = json_insert(places, '$[#]', json_extract(excluded.places, '$[0]'));
-- A file that replaced another one was moved twice.
UPDATE file_origins AS o SET places = (SELECT json_insert(p.places, '$[#]', json_extract(o.places, '$[0]')) FROM file_origins p WHERE p.size = o.size AND p.path = mm_place(json_extract(o.places, '$[0]')))
    WHERE json_array_length(o.places) = 1 AND EXISTS (SELECT 1 FROM file_origins p WHERE p.size = o.size AND p.path = mm_place(json_extract(o.places, '$[0]')) AND p.path <> o.path);

-- What was done with the files of one title.
CREATE INDEX idx_file_steps_title ON file_steps(json_extract(note, '$.tmdbId')) WHERE json_valid(note);
