-- There are only administrators and users. What a user may do beyond planning is switched on
-- per account as modules, and each token has modules of its own. Nobody gains anything: every
-- role becomes exactly the modules it had. Settings and accounts belong to administrators, so
-- custom roles lose these permissions, and the audit log says so.
CREATE TABLE user_modules (
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    module  TEXT NOT NULL CHECK(module IN ('library.view', 'sort', 'download', 'delete', 'wish', 'wish.approve')),
    PRIMARY KEY (user_id, module)
) WITHOUT ROWID;

CREATE TABLE token_modules (
    token_id INTEGER NOT NULL REFERENCES api_tokens(id) ON DELETE CASCADE,
    module   TEXT NOT NULL CHECK(module IN ('library.view', 'sort', 'download', 'delete', 'wish', 'wish.approve')),
    PRIMARY KEY (token_id, module)
) WITHOUT ROWID;

-- NULL is an account that waits for approval.
ALTER TABLE users ADD COLUMN role TEXT CHECK(role IN ('admin', 'user'));
UPDATE users SET role = (SELECT CASE WHEN r.builtin = 'admin' THEN 'admin' ELSE 'user' END FROM roles r WHERE r.id = users.role_id)
    WHERE role_id IS NOT NULL;

INSERT INTO user_modules(user_id, module)
    SELECT u.id, p.permission FROM users u JOIN role_permissions p ON p.role_id = u.role_id
    WHERE u.role = 'user' AND p.permission IN ('library.view', 'sort', 'download', 'delete', 'wish', 'wish.approve');

-- The administrator role had every permission without listing them. A token never could
-- change settings or accounts, whatever its role said.
INSERT INTO token_modules(token_id, module)
    SELECT k.id, p.permission FROM api_tokens k JOIN roles r ON r.id = k.role_id JOIN role_permissions p ON p.role_id = r.id
    WHERE COALESCE(r.builtin, '') <> 'admin' AND p.permission IN ('library.view', 'sort', 'download', 'delete', 'wish', 'wish.approve')
    UNION
    SELECT k.id, m.value FROM api_tokens k JOIN roles r ON r.id = k.role_id, json_each('["library.view", "sort", "download", "delete", "wish", "wish.approve"]') m
    WHERE r.builtin = 'admin';

-- Who confirmed a download, so that it ends if that person or program loses the module
-- before SABnzbd has it. Tokens of an account have different names.
ALTER TABLE downloads ADD COLUMN confirmed_type TEXT NOT NULL DEFAULT '';
ALTER TABLE downloads ADD COLUMN confirmed_user INTEGER NOT NULL DEFAULT 0;
ALTER TABLE downloads ADD COLUMN confirmed_token INTEGER NOT NULL DEFAULT 0;
UPDATE downloads SET confirmed_type = CASE agent WHEN '' THEN 'user' ELSE 'agent' END, confirmed_user = COALESCE(user_id, 0),
    confirmed_token = COALESCE((SELECT k.id FROM api_tokens k WHERE k.user_id = downloads.user_id AND k.name = downloads.agent), 0);

INSERT INTO audit_log(at, actor_type, actor_id, action, object_type, object_id, outcome, detail)
    SELECT strftime('%Y-%m-%dT%H:%M:%SZ', 'now'), 'system', 'system', 'user.migrate', 'user', CAST(u.id AS TEXT), 'ok',
        u.email || ': ' || r.name || ' → user ['
        || COALESCE((SELECT group_concat(module, ' ') FROM user_modules m WHERE m.user_id = u.id), '') || ']'
        || COALESCE((SELECT ', dropped: ' || group_concat(p.permission, ' ') FROM role_permissions p WHERE p.role_id = r.id AND p.permission IN ('settings', 'users')), '')
    FROM users u JOIN roles r ON r.id = u.role_id
    WHERE u.role = 'user' ORDER BY u.id;

ALTER TABLE users DROP COLUMN role_id;
ALTER TABLE api_tokens DROP COLUMN role_id;
DROP TABLE role_permissions;
DROP TABLE roles;
