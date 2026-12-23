package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Setting is one row of the settings table. Encrypted rows hold ciphertext.
type Setting struct {
	Value     string
	Encrypted bool
}

// Settings returns every stored setting.
func (s *Store) Settings(ctx context.Context) (map[string]Setting, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, value, encrypted FROM settings`)
	if err != nil {
		return nil, fmt.Errorf("store: read settings: %w", err)
	}
	defer rows.Close()
	out := map[string]Setting{}
	for rows.Next() {
		var key string
		var v Setting
		if err := rows.Scan(&key, &v.Value, &v.Encrypted); err != nil {
			return nil, fmt.Errorf("store: read settings: %w", err)
		}
		out[key] = v
	}
	return out, rows.Err()
}

// ReplaceSettings atomically makes the table equal to values. A row's revision
// only advances when its content changes.
func (s *Store) ReplaceSettings(ctx context.Context, values map[string]Setting) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: save settings: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC().Format(timeLayout)
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		v := values[key]
		if _, err := tx.ExecContext(ctx, `
            INSERT INTO settings(key, value, encrypted, revision, updated_at) VALUES(?, ?, ?, 1, ?)
            ON CONFLICT(key) DO UPDATE SET value = excluded.value, encrypted = excluded.encrypted,
                revision = revision + 1, updated_at = excluded.updated_at
            WHERE value <> excluded.value OR encrypted <> excluded.encrypted`,
			key, v.Value, v.Encrypted, now); err != nil {
			return fmt.Errorf("store: save setting %s: %w", key, err)
		}
	}
	args := make([]any, len(keys))
	for i, key := range keys {
		args[i] = key
	}
	query := `DELETE FROM settings`
	if len(keys) > 0 {
		query += ` WHERE key NOT IN (?` + strings.Repeat(",?", len(keys)-1) + `)`
	}
	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("store: prune settings: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: save settings: %w", err)
	}
	return nil
}
