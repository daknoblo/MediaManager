-- What was done while sorting with files of a download only administrators may know about: a
-- step began in the directory where that download ended, as SABnzbd named it.
UPDATE file_plans SET concealed = 1 WHERE concealed = 0 AND id IN (
    SELECT s.plan_id FROM downloads d JOIN file_steps s
        ON instr(s.source, '/') > 0 AND substr(lower(d.storage) || '/', -length(rtrim(s.source, replace(s.source, '/', '')))) = lower(rtrim(s.source, replace(s.source, '/', '')))
    WHERE d.concealed = 1 AND instr(rtrim(s.source, '/'), '/') < length(rtrim(s.source, replace(s.source, '/', ''))));
