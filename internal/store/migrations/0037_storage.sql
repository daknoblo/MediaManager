-- How large a library was on a day. Only what was read completely is measured, so a missing day
-- is a gap and no zero. Kept by path, so that it outlives what is known about the folder.
CREATE TABLE size_points (
    place    TEXT NOT NULL,              -- path of the media folder below the root
    day      TEXT NOT NULL,              -- of the time zone of the application
    bytes    INTEGER NOT NULL CHECK(bytes >= 0),
    files    INTEGER NOT NULL CHECK(files >= 0),
    imported INTEGER NOT NULL DEFAULT 0, -- measured by enhancer
    drive    TEXT NOT NULL DEFAULT '',   -- the same for folders that share their free space
    free     INTEGER,                    -- empty if the drive does not say so reliably
    capacity INTEGER,
    PRIMARY KEY(place, day)
) WITHOUT ROWID;

-- Space that was gained with enhancer, as somebody has confirmed there.
CREATE TABLE imported_savings (
    key       TEXT PRIMARY KEY,          -- hash of the event, so that nothing counts twice
    place     TEXT NOT NULL,
    bytes     INTEGER NOT NULL,          -- negative if the new file is larger
    at        TEXT NOT NULL,
    concealed INTEGER NOT NULL DEFAULT 0 -- the folder was hidden when it was removed
);
