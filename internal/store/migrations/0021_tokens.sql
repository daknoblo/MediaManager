-- Access for programs. A token acts for its owner with the permissions that both
-- the owner and the role of the token have.
CREATE TABLE api_tokens (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    token_hash   TEXT NOT NULL UNIQUE,
    name         TEXT NOT NULL,
    user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    role_id      INTEGER NOT NULL REFERENCES roles(id) ON DELETE RESTRICT,
    personal     INTEGER NOT NULL DEFAULT 0, -- may read the history and lists of its owner
    created_at   TEXT NOT NULL,
    last_used_at TEXT,
    UNIQUE(user_id, name)
);

-- A role of that name may exist already. The interface shows the translated name of
-- built-in roles anyway.
INSERT INTO roles(name, builtin)
    SELECT CASE WHEN EXISTS (SELECT 1 FROM roles WHERE name = 'Agent') THEN 'Agent (built-in)' ELSE 'Agent' END, 'agent';
INSERT INTO role_permissions(role_id, permission)
    SELECT r.id, p.value FROM roles r, json_each('["library.view", "sort", "download", "wish"]') p WHERE r.builtin = 'agent';
