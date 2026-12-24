-- The same as before for plans that only took files from further inside: they end with looking
-- whether the directory of the download is empty.
UPDATE file_plans SET concealed = 1 WHERE concealed = 0 AND id IN (
    SELECT s.plan_id FROM downloads d JOIN file_steps s
        ON s.kind = 'tidy' AND instr(s.source, '/') > 0 AND substr('/' || lower(rtrim(d.storage, '/')), -length(s.source) - 1) = '/' || lower(s.source)
    WHERE d.concealed = 1);
