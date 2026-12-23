-- Application settings. Secrets live in their own rows and only as ciphertext.
CREATE TABLE settings (
    key        TEXT PRIMARY KEY,
    value      TEXT NOT NULL,
    encrypted  INTEGER NOT NULL DEFAULT 0,
    revision   INTEGER NOT NULL DEFAULT 1,
    updated_at TEXT NOT NULL
);
