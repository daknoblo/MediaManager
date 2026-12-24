-- Since when nothing is left of what a plan was about in the download folder. What appears
-- there later under the same name has nothing to do with it.
ALTER TABLE file_plans ADD COLUMN left_at TEXT;
