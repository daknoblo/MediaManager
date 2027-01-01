package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"database/sql"
)

// SearchTerm returns what a title is searched for by instead of its name, or nothing. The one
// administrators have chosen for something only they may know about is kept apart.
func (s *Store) SearchTerm(ctx context.Context, kind string, id int64, concealed bool) (string, error) {
	var term string
	err := s.db.QueryRowContext(ctx, `SELECT term FROM search_terms WHERE kind = ? AND tmdb_id = ? AND concealed = ?`, kind, id, concealed).Scan(&term)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("store: read search term: %w", err)
	}
	return term, nil
}

// SetSearchTerm remembers the term of a title, or forgets it if it is empty.
func (s *Store) SetSearchTerm(ctx context.Context, kind string, id int64, concealed bool, term string, userID int64) error {
	var err error
	if term == "" {
		_, err = s.db.ExecContext(ctx, `DELETE FROM search_terms WHERE kind = ? AND tmdb_id = ? AND concealed = ?`, kind, id, concealed)
	} else {
		_, err = s.db.ExecContext(ctx, `INSERT INTO search_terms(kind, tmdb_id, concealed, term, user_id, set_at) VALUES(?, ?, ?, ?, ?, ?)
            ON CONFLICT DO UPDATE SET term = excluded.term, user_id = excluded.user_id, set_at = excluded.set_at`, kind, id, concealed, term, nullID(userID), stamp(time.Now()))
	}
	if err != nil {
		return fmt.Errorf("store: save search term: %w", err)
	}
	return nil
}
