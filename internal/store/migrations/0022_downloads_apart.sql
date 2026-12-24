-- What somebody may not know about must not change the answer to a request for the same
-- release, so the two exist side by side until the first one is over. Requests that may
-- know about each other are merged where they are stored.
DROP INDEX idx_downloads_active;
CREATE INDEX idx_downloads_identity ON downloads(identity);
