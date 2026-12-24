-- Where a file was, below its folder, when a person said which title it is. The answer goes
-- with a file that is moved, but in the directory of another title nothing is deleted because
-- of it. Empty for answers from before this version, of which nobody knows that.
ALTER TABLE files ADD COLUMN settled TEXT NOT NULL DEFAULT '';
