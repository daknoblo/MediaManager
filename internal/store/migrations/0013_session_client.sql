-- Emergency sessions only work from the address that opened them: browsers send
-- cookies to every port of a host, so another local service could replay one.
DELETE FROM sessions;
ALTER TABLE sessions ADD COLUMN client TEXT NOT NULL DEFAULT '';
