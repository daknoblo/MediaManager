package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
)

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func (s *Store) tx(ctx context.Context, fn func(q querier) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit: %w", err)
	}
	return nil
}

func duplicate(err error) error {
	if err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed") {
		return domain.ErrDuplicate
	}
	return err
}

// setModules replaces the modules of an account or token.
func setModules(ctx context.Context, q querier, table, column string, id int64, modules []domain.Permission) error {
	if _, err := q.ExecContext(ctx, `DELETE FROM `+table+` WHERE `+column+` = ?`, id); err != nil {
		return fmt.Errorf("store: change modules: %w", err)
	}
	for _, p := range modules {
		if _, err := q.ExecContext(ctx, `INSERT INTO `+table+`(`+column+`, module) VALUES(?, ?)`, id, string(p)); err != nil {
			return fmt.Errorf("store: change modules: %w", err)
		}
	}
	return nil
}

// modules reads a list that a query has joined with spaces, in display order.
func modules(joined string) []domain.Permission {
	out := []domain.Permission{}
	list := strings.Fields(joined)
	for _, p := range domain.Modules {
		if slices.Contains(list, string(p)) {
			out = append(out, p)
		}
	}
	return out
}

const userColumns = `id, email, name, COALESCE(role, ''), COALESCE((SELECT group_concat(module, ' ') FROM user_modules m WHERE m.user_id = users.id), ''), locale, disabled, created_at, last_seen`

func queryUsers(ctx context.Context, q querier, where string, args ...any) ([]domain.User, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+userColumns+` FROM users `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("store: query users: %w", err)
	}
	defer rows.Close()
	var out []domain.User
	for rows.Next() {
		var u domain.User
		var granted, created string
		var seen sql.NullString
		if err := rows.Scan(&u.ID, &u.Email, &u.Name, &u.Role, &granted, &u.Locale, &u.Disabled, &created, &seen); err != nil {
			return nil, fmt.Errorf("store: scan user: %w", err)
		}
		u.Modules = modules(granted)
		u.CreatedAt, _ = time.Parse(timeLayout, created)
		if seen.Valid {
			if t, err := time.Parse(timeLayout, seen.String); err == nil {
				u.LastSeen = &t
			}
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func oneUser(ctx context.Context, q querier, where string, args ...any) (domain.User, error) {
	users, err := queryUsers(ctx, q, where, args...)
	if err != nil {
		return domain.User{}, err
	}
	if len(users) == 0 {
		return domain.User{}, domain.ErrNotFound
	}
	return users[0], nil
}

// Users returns every account, waiting accounts first.
func (s *Store) Users(ctx context.Context) ([]domain.User, error) {
	return queryUsers(ctx, s.db, `ORDER BY role IS NOT NULL, email`)
}

// UserByID returns one account.
func (s *Store) UserByID(ctx context.Context, id int64) (domain.User, error) {
	return oneUser(ctx, s.db, `WHERE id = ?`, id)
}

// UserByEmail returns the account with an address, ignoring case.
func (s *Store) UserByEmail(ctx context.Context, email string) (domain.User, error) {
	return oneUser(ctx, s.db, `WHERE email = ?`, email)
}

// CreateUser adds an account; without a role it waits for approval.
func (s *Store) CreateUser(ctx context.Context, email string, v domain.UserChange) (int64, error) {
	var id int64
	err := s.tx(ctx, func(q querier) error {
		res, err := q.ExecContext(ctx,
			`INSERT INTO users(email, name, role, disabled, created_at) VALUES(?, ?, NULLIF(?, ''), ?, ?)`,
			email, v.Name, string(v.Role), v.Disabled, time.Now().UTC().Format(timeLayout))
		if err != nil {
			return fmt.Errorf("store: create user: %w", duplicate(err))
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		return setModules(ctx, q, "user_modules", "user_id", id, v.Modules)
	})
	return id, err
}

const activeAdmins = `SELECT COUNT(*) FROM users WHERE role = 'admin' AND disabled = 0`

// keepAdmin runs fn and rejects it if it removes the last active administrator.
func keepAdmin(ctx context.Context, q querier, fn func() error) error {
	var before, after int
	if err := q.QueryRowContext(ctx, activeAdmins).Scan(&before); err != nil {
		return err
	}
	if err := fn(); err != nil {
		return err
	}
	if err := q.QueryRowContext(ctx, activeAdmins).Scan(&after); err != nil {
		return err
	}
	if before > 0 && after == 0 {
		return domain.ErrLastAdmin
	}
	return nil
}

// UpdateUser applies a change atomically with the last-administrator check.
func (s *Store) UpdateUser(ctx context.Context, id int64, change domain.UserChange) error {
	return s.tx(ctx, func(q querier) error {
		return keepAdmin(ctx, q, func() error {
			res, err := q.ExecContext(ctx, `UPDATE users SET name = ?, role = NULLIF(?, ''), disabled = ? WHERE id = ?`,
				change.Name, string(change.Role), change.Disabled, id)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil || n != 1 {
				return errors.Join(err, domain.ErrNotFound)
			}
			if err := setModules(ctx, q, "user_modules", "user_id", id, change.Modules); err != nil {
				return err
			}
			if change.Disabled || change.Role == domain.RoleNone {
				for _, table := range []string{"sessions", "login_links"} {
					if _, err := q.ExecContext(ctx, `DELETE FROM `+table+` WHERE user_id = ?`, id); err != nil {
						return err
					}
				}
			}
			return nil
		})
	})
}

// DeleteUser removes an account and its sessions.
func (s *Store) DeleteUser(ctx context.Context, id int64) error {
	return s.tx(ctx, func(q querier) error {
		return keepAdmin(ctx, q, func() error {
			res, err := q.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, id)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil || n != 1 {
				return errors.Join(err, domain.ErrNotFound)
			}
			return nil
		})
	})
}

// SetUserLocale stores the personal interface language ("" follows the default).
func (s *Store) SetUserLocale(ctx context.Context, id int64, locale string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE users SET locale = ? WHERE id = ?`, locale, id)
	return err
}

// TouchUser records the last visit.
func (s *Store) TouchUser(ctx context.Context, id int64, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE users SET last_seen = ? WHERE id = ?`, at.UTC().Format(timeLayout), id)
	return err
}

// WaitingUsers counts accounts without a role.
func (s *Store) WaitingUsers(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role IS NULL AND disabled = 0`).Scan(&n)
	return n, err
}

// Token tables store only hashes; expiry uses a fixed-width form so that string
// comparison orders correctly.
const expiryLayout = "2006-01-02T15:04:05.000Z"

func expiry(t time.Time) string { return t.UTC().Format(expiryLayout) }

// CreateLoginLink stores a one-time sign-in token hash. It replaces an earlier
// link of the same account.
func (s *Store) CreateLoginLink(ctx context.Context, hash string, userID int64, expires time.Time) error {
	return s.tx(ctx, func(q querier) error {
		if _, err := q.ExecContext(ctx, `DELETE FROM login_links WHERE user_id = ?`, userID); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, `INSERT INTO login_links(token_hash, user_id, expires_at) VALUES(?, ?, ?)`, hash, userID, expiry(expires))
		return err
	})
}

// ConsumeLoginLink removes a link and returns its user while it is valid.
func (s *Store) ConsumeLoginLink(ctx context.Context, hash string, now time.Time) (int64, error) {
	var userID int64
	err := s.tx(ctx, func(q querier) error {
		if _, err := q.ExecContext(ctx, `DELETE FROM login_links WHERE expires_at <= ?`, expiry(now)); err != nil {
			return err
		}
		err := q.QueryRowContext(ctx, `DELETE FROM login_links WHERE token_hash = ? RETURNING user_id`, hash).Scan(&userID)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.ErrNotFound
		}
		return err
	})
	return userID, err
}

// CreateSession stores a session token hash and drops expired sessions.
func (s *Store) CreateSession(ctx context.Context, hash string, userID int64, client string, expires, now time.Time) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, expiry(now)); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions(token_hash, user_id, client, expires_at) VALUES(?, ?, ?, ?)`, hash, userID, client, expiry(expires))
	return err
}

// SessionUser returns the user of an unexpired session opened by client.
func (s *Store) SessionUser(ctx context.Context, hash, client string, now time.Time) (domain.User, error) {
	return oneUser(ctx, s.db, `WHERE id = (SELECT user_id FROM sessions WHERE token_hash = ? AND client = ? AND expires_at > ?)`, hash, client, expiry(now))
}

// DeleteSession ends a session.
func (s *Store) DeleteSession(ctx context.Context, hash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, hash)
	return err
}

// auditKept bounds the audit log; the oldest entries are dropped.
const auditKept = 50_000

// AppendAudit adds an entry to the audit log.
func (s *Store) AppendAudit(ctx context.Context, e domain.AuditEntry) error {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO audit_log(at, actor_type, actor_id, action, object_type, object_id, outcome, detail) VALUES(?, ?, ?, ?, ?, ?, ?, ?)`,
		e.At.UTC().Format(timeLayout), e.ActorType, e.ActorID, e.Action, e.ObjectType, e.ObjectID, e.Outcome, e.Detail)
	if err != nil {
		return fmt.Errorf("store: append audit: %w", err)
	}
	// Programs have a share of their own, so that they cannot push out what people did.
	if id, err := res.LastInsertId(); err == nil && id > auditKept {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM audit_log WHERE (actor_type = ?1) = ?2 AND id <= (
            SELECT id FROM audit_log WHERE (actor_type = ?1) = ?2 ORDER BY id DESC LIMIT 1 OFFSET ?3)`, domain.ActorAgent, e.ActorType == domain.ActorAgent, auditKept); err != nil {
			return fmt.Errorf("store: trim audit: %w", err)
		}
	}
	return nil
}

// AuditEntries returns entries older than the one with ID before, newest first;
// before 0 starts at the newest.
func (s *Store) AuditEntries(ctx context.Context, before int64, limit int) ([]domain.AuditEntry, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, at, actor_type, actor_id, action, object_type, object_id, outcome, detail FROM audit_log
         WHERE ? = 0 OR id < ? ORDER BY id DESC LIMIT ?`, before, before, limit)
	if err != nil {
		return nil, fmt.Errorf("store: audit entries: %w", err)
	}
	defer rows.Close()
	var out []domain.AuditEntry
	for rows.Next() {
		var e domain.AuditEntry
		var at string
		if err := rows.Scan(&e.ID, &at, &e.ActorType, &e.ActorID, &e.Action, &e.ObjectType, &e.ObjectID, &e.Outcome, &e.Detail); err != nil {
			return nil, fmt.Errorf("store: audit entries: %w", err)
		}
		e.At, _ = time.Parse(timeLayout, at)
		out = append(out, e)
	}
	return out, rows.Err()
}
