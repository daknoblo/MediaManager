package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
)

var (
	// ErrNotFound means the account, role or token does not exist.
	ErrNotFound = errors.New("not found")
	// ErrDuplicate means the email address or role name is already taken.
	ErrDuplicate = errors.New("already exists")
	// ErrLastAdmin protects against removing the last active administrator.
	ErrLastAdmin = errors.New("at least one active administrator must remain")
	// ErrRoleInUse means accounts still use the role.
	ErrRoleInUse = errors.New("the role is still assigned to accounts")
	// ErrBuiltinRole means the role cannot be changed that way.
	ErrBuiltinRole = errors.New("built-in roles cannot be changed this way")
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
		return ErrDuplicate
	}
	return err
}

// Roles returns every role, built-in roles first.
func (s *Store) Roles(ctx context.Context) ([]domain.Role, error) { return roles(ctx, s.db) }

func roles(ctx context.Context, q querier) ([]domain.Role, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT r.id, r.name, COALESCE(r.builtin, ''), (SELECT COUNT(*) FROM users u WHERE u.role_id = r.id)
        FROM roles r ORDER BY CASE r.builtin WHEN 'admin' THEN 0 WHEN 'user' THEN 1 ELSE 2 END, r.name`)
	if err != nil {
		return nil, fmt.Errorf("store: list roles: %w", err)
	}
	var out []domain.Role
	for rows.Next() {
		var r domain.Role
		if err := rows.Scan(&r.ID, &r.Name, &r.Builtin, &r.Users); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("store: list roles: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("store: list roles: %w", err)
	}
	perms, err := q.QueryContext(ctx, `SELECT role_id, permission FROM role_permissions`)
	if err != nil {
		return nil, fmt.Errorf("store: list permissions: %w", err)
	}
	defer perms.Close()
	granted := map[int64][]domain.Permission{}
	for perms.Next() {
		var id int64
		var p domain.Permission
		if err := perms.Scan(&id, &p); err != nil {
			return nil, fmt.Errorf("store: list permissions: %w", err)
		}
		granted[id] = append(granted[id], p)
	}
	for i := range out {
		if out[i].Builtin == domain.BuiltinAdmin {
			out[i].Permissions = append([]domain.Permission(nil), domain.Permissions...)
			continue
		}
		normalized := []domain.Permission{}
		for _, p := range domain.Permissions {
			for _, g := range granted[out[i].ID] {
				if g == p {
					normalized = append(normalized, p)
				}
			}
		}
		out[i].Permissions = normalized
	}
	return out, perms.Err()
}

func setPermissions(ctx context.Context, q querier, roleID int64, perms []domain.Permission) error {
	if _, err := q.ExecContext(ctx, `DELETE FROM role_permissions WHERE role_id = ?`, roleID); err != nil {
		return err
	}
	for _, p := range perms {
		if _, err := q.ExecContext(ctx, `INSERT INTO role_permissions(role_id, permission) VALUES(?, ?)`, roleID, string(p)); err != nil {
			return err
		}
	}
	return nil
}

// CreateRole adds a custom role.
func (s *Store) CreateRole(ctx context.Context, name string, perms []domain.Permission) (int64, error) {
	var id int64
	err := s.tx(ctx, func(q querier) error {
		res, err := q.ExecContext(ctx, `INSERT INTO roles(name) VALUES(?)`, name)
		if err != nil {
			return duplicate(err)
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		return setPermissions(ctx, q, id, perms)
	})
	return id, err
}

// UpdateRole changes a role. The administrator role is immutable and built-in
// roles keep their name.
func (s *Store) UpdateRole(ctx context.Context, id int64, name string, perms []domain.Permission) error {
	return s.tx(ctx, func(q querier) error {
		var builtin, current string
		err := q.QueryRowContext(ctx, `SELECT COALESCE(builtin, ''), name FROM roles WHERE id = ?`, id).Scan(&builtin, &current)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if builtin == domain.BuiltinAdmin || (builtin != "" && name != current) {
			return ErrBuiltinRole
		}
		if _, err := q.ExecContext(ctx, `UPDATE roles SET name = ? WHERE id = ?`, name, id); err != nil {
			return duplicate(err)
		}
		return setPermissions(ctx, q, id, perms)
	})
}

// DeleteRole removes an unused custom role.
func (s *Store) DeleteRole(ctx context.Context, id int64) error {
	return s.tx(ctx, func(q querier) error {
		var builtin string
		var users int
		err := q.QueryRowContext(ctx, `SELECT COALESCE(builtin, ''), (SELECT COUNT(*) FROM users WHERE role_id = roles.id) FROM roles WHERE id = ?`, id).Scan(&builtin, &users)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return ErrNotFound
		case err != nil:
			return err
		case builtin != "":
			return ErrBuiltinRole
		case users > 0:
			return ErrRoleInUse
		}
		_, err = q.ExecContext(ctx, `DELETE FROM roles WHERE id = ?`, id)
		return err
	})
}

const userColumns = `id, email, name, role_id, locale, disabled, created_at, last_seen`

func queryUsers(ctx context.Context, q querier, where string, args ...any) ([]domain.User, error) {
	all, err := roles(ctx, q)
	if err != nil {
		return nil, err
	}
	byID := map[int64]domain.Role{}
	for _, r := range all {
		byID[r.ID] = r
	}
	rows, err := q.QueryContext(ctx, `SELECT `+userColumns+` FROM users `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("store: query users: %w", err)
	}
	defer rows.Close()
	var out []domain.User
	for rows.Next() {
		var u domain.User
		var roleID sql.NullInt64
		var created string
		var seen sql.NullString
		if err := rows.Scan(&u.ID, &u.Email, &u.Name, &roleID, &u.Locale, &u.Disabled, &created, &seen); err != nil {
			return nil, fmt.Errorf("store: scan user: %w", err)
		}
		if roleID.Valid {
			role, ok := byID[roleID.Int64]
			if !ok {
				return nil, fmt.Errorf("store: user %d has an unknown role", u.ID)
			}
			u.Role = &role
		}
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
		return domain.User{}, ErrNotFound
	}
	return users[0], nil
}

// Users returns every account, waiting accounts first.
func (s *Store) Users(ctx context.Context) ([]domain.User, error) {
	return queryUsers(ctx, s.db, `ORDER BY role_id IS NOT NULL, email`)
}

// UserByID returns one account.
func (s *Store) UserByID(ctx context.Context, id int64) (domain.User, error) {
	return oneUser(ctx, s.db, `WHERE id = ?`, id)
}

// UserByEmail returns the account with an address, ignoring case.
func (s *Store) UserByEmail(ctx context.Context, email string) (domain.User, error) {
	return oneUser(ctx, s.db, `WHERE email = ?`, email)
}

// CreateUser adds an account; a nil role leaves it waiting for approval.
func (s *Store) CreateUser(ctx context.Context, email, name string, roleID *int64) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO users(email, name, role_id, created_at) VALUES(?, ?, ?, ?)`,
		email, name, roleID, time.Now().UTC().Format(timeLayout))
	if err != nil {
		return 0, fmt.Errorf("store: create user: %w", duplicate(err))
	}
	return res.LastInsertId()
}

// UserChange describes the administrative fields of an account.
type UserChange struct {
	Name     string
	RoleID   *int64
	Disabled bool
}

const activeAdmins = `SELECT COUNT(*) FROM users u JOIN roles r ON r.id = u.role_id WHERE r.builtin = 'admin' AND u.disabled = 0`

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
		return ErrLastAdmin
	}
	return nil
}

// UpdateUser applies a change atomically with the last-administrator check.
func (s *Store) UpdateUser(ctx context.Context, id int64, change UserChange) error {
	return s.tx(ctx, func(q querier) error {
		return keepAdmin(ctx, q, func() error {
			res, err := q.ExecContext(ctx, `UPDATE users SET name = ?, role_id = ?, disabled = ? WHERE id = ?`,
				change.Name, change.RoleID, change.Disabled, id)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil || n != 1 {
				return errors.Join(err, ErrNotFound)
			}
			if change.Disabled || change.RoleID == nil {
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
				return errors.Join(err, ErrNotFound)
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
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role_id IS NULL AND disabled = 0`).Scan(&n)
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
			return ErrNotFound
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

// AuditEntry is one line of the audit log.
type AuditEntry struct {
	ID         int64
	At         time.Time
	ActorType  string
	ActorID    string
	Action     string
	ObjectType string
	ObjectID   string
	Outcome    string
	Detail     string
}

// auditKept bounds the audit log; the oldest entries are dropped.
const auditKept = 50_000

// AppendAudit adds an entry to the audit log.
func (s *Store) AppendAudit(ctx context.Context, e AuditEntry) error {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO audit_log(at, actor_type, actor_id, action, object_type, object_id, outcome, detail) VALUES(?, ?, ?, ?, ?, ?, ?, ?)`,
		e.At.UTC().Format(timeLayout), e.ActorType, e.ActorID, e.Action, e.ObjectType, e.ObjectID, e.Outcome, e.Detail)
	if err != nil {
		return fmt.Errorf("store: append audit: %w", err)
	}
	if id, err := res.LastInsertId(); err == nil && id > auditKept {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM audit_log WHERE id <= ?`, id-auditKept); err != nil {
			return fmt.Errorf("store: trim audit: %w", err)
		}
	}
	return nil
}

// AuditEntries returns entries older than the one with ID before, newest first;
// before 0 starts at the newest.
func (s *Store) AuditEntries(ctx context.Context, before int64, limit int) ([]AuditEntry, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, at, actor_type, actor_id, action, object_type, object_id, outcome, detail FROM audit_log
         WHERE ? = 0 OR id < ? ORDER BY id DESC LIMIT ?`, before, before, limit)
	if err != nil {
		return nil, fmt.Errorf("store: audit entries: %w", err)
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		var at string
		if err := rows.Scan(&e.ID, &at, &e.ActorType, &e.ActorID, &e.Action, &e.ObjectType, &e.ObjectID, &e.Outcome, &e.Detail); err != nil {
			return nil, fmt.Errorf("store: audit entries: %w", err)
		}
		e.At, _ = time.Parse(timeLayout, at)
		out = append(out, e)
	}
	return out, rows.Err()
}
