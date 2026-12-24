-- Set if several titles have the name of a file and the best known one was taken: nothing is
-- deleted because of such a file until somebody confirms it, or the next scan finds out that
-- there is only one. Of files from before this version nobody knows that, so all those without
-- a year count until they are looked at again.
ALTER TABLE files ADD COLUMN unsure INTEGER NOT NULL DEFAULT 0;

UPDATE files SET unsure = 1 WHERE match = 'found' AND COALESCE(json_extract(parsed, '$.year'), 0) = 0 AND COALESCE(json_extract(parsed, '$.ownYear'), 0) = 0
    AND COALESCE(json_extract(parsed, '$.aboveYear'), 0) = 0 AND COALESCE(json_extract(parsed, '$.tmdbId'), 0) = 0;

-- What was deleted of a download only administrators may know about.
UPDATE file_plans SET concealed = 1 WHERE kind = 'download' AND ref <> '' AND ref IN (SELECT job FROM downloads WHERE concealed = 1);
