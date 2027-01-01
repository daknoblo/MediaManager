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
    key       TEXT PRIMARY KEY,          -- hash of the file that is gone, so that nothing counts twice
    place     TEXT NOT NULL,             -- where it was
    instead   TEXT NOT NULL,             -- where the new one is: the number says something about both
    bytes     INTEGER NOT NULL,          -- negative if the new file is larger
    at        TEXT NOT NULL,
    concealed INTEGER NOT NULL DEFAULT 0 -- one of the folders is not known here, or was hidden when it was removed
);

-- Set while the files of a folder are being listed. It stays if that is interrupted: some files
-- are stored by then and others are not, so that their sum is wrong.
ALTER TABLE folders ADD COLUMN unfinished INTEGER NOT NULL DEFAULT 0;
