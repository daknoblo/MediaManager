package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"database/sql"

	"github.com/daknoblo/MediaManager/internal/domain"
)

const tokenColumns = `k.id, k.name, k.user_id, COALESCE((SELECT group_concat(module, ' ') FROM token_modules m WHERE m.token_id = k.id), ''), k.personal, k.created_at, k.last_used_at`

func (s *Store) tokens(ctx context.Context, tail string, args ...any) ([]domain.Token, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+tokenColumns+` FROM api_tokens k `+tail, args...)
	if err != nil {
		return nil, fmt.Errorf("store: read tokens: %w", err)
	}
	var out []domain.Token
	for rows.Next() {
		var t domain.Token
		var granted, created string
		var used sql.NullString
		if err := rows.Scan(&t.ID, &t.Name, &t.UserID, &granted, &t.Personal, &created, &used); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("store: read tokens: %w", err)
		}
		t.Modules = modules(granted)
		t.CreatedAt, _ = time.Parse(expiryLayout, created)
		t.LastUsed = parseStamp(used)
		out = append(out, t)
	}
	return out, errors.Join(rows.Err(), rows.Close())
}

// AddToken stores the hash of a new token.
func (s *Store) AddToken(ctx context.Context, hash string, t domain.Token, most int) (int64, error) {
	var id int64
	err := s.tx(ctx, func(q querier) error {
		var n int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM api_tokens WHERE user_id = ?`, t.UserID).Scan(&n); err != nil {
			return fmt.Errorf("store: count tokens: %w", err)
		}
		if n >= most {
			return ErrListFull
		}
		res, err := q.ExecContext(ctx, `INSERT INTO api_tokens(token_hash, name, user_id, personal, created_at) VALUES(?, ?, ?, ?, ?)`,
			hash, t.Name, t.UserID, t.Personal, stamp(time.Now()))
		if err != nil {
			return fmt.Errorf("store: save token: %w", duplicate(err))
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		return setModules(ctx, q, "token_modules", "token_id", id, t.Modules)
	})
	return id, err
}

// Tokens returns the tokens of one account, or of all for 0.
func (s *Store) Tokens(ctx context.Context, userID int64) ([]domain.Token, error) {
	return s.tokens(ctx, `WHERE ?1 = 0 OR k.user_id = ?1 ORDER BY k.user_id, k.id`, userID)
}

func one(tokens []domain.Token, err error) (domain.Token, error) {
	if err != nil {
		return domain.Token{}, err
	}
	if len(tokens) == 0 {
		return domain.Token{}, domain.ErrNotFound
	}
	return tokens[0], nil
}

// Token returns one token.
func (s *Store) Token(ctx context.Context, id int64) (domain.Token, error) {
	return one(s.tokens(ctx, `WHERE k.id = ?`, id))
}

// TokenByHash returns the token with a hash.
func (s *Store) TokenByHash(ctx context.Context, hash string) (domain.Token, error) {
	return one(s.tokens(ctx, `WHERE k.token_hash = ?`, hash))
}

// SetTokenModules changes what a token may do.
func (s *Store) SetTokenModules(ctx context.Context, id int64, list []domain.Permission) error {
	return s.tx(ctx, func(q querier) error {
		var n int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM api_tokens WHERE id = ?`, id).Scan(&n); err != nil {
			return fmt.Errorf("store: change token: %w", err)
		}
		if n == 0 {
			return domain.ErrNotFound
		}
		return setModules(ctx, q, "token_modules", "token_id", id, list)
	})
}

// TouchToken notes that a token was used.
func (s *Store) TouchToken(ctx context.Context, id int64, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE api_tokens SET last_used_at = ? WHERE id = ?`, stamp(at), id)
	return err
}

// DeleteToken revokes a token.
func (s *Store) DeleteToken(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM api_tokens WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("store: delete token: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(domain.ErrNotFound, err)
	}
	return nil
}
