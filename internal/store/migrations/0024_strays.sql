-- Files under a name MediaManager gives only for a moment, found by a scan. Normally there
-- are none. They appear if a directory was renamed, or an older database restored, while a
-- file was on its way.
CREATE TABLE file_strays (
    path      TEXT PRIMARY KEY,
    folder_id INTEGER NOT NULL REFERENCES folders(id) ON DELETE CASCADE,
    size      INTEGER NOT NULL
);
