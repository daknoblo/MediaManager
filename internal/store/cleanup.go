package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

// SaveTitleRemoval stores what a plan for whole titles is about. data is JSON of the service.
func (s *Store) SaveTitleRemoval(ctx context.Context, plan string, data []byte) error {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO title_removals(plan_id, data) VALUES(?, ?) ON CONFLICT(plan_id) DO UPDATE SET data = excluded.data`, plan, string(data)); err != nil {
		return fmt.Errorf("store: save removal: %w", err)
	}
	return nil
}

// TitleRemoval returns what SaveTitleRemoval has stored, or domain.ErrNotFound.
func (s *Store) TitleRemoval(ctx context.Context, plan string) ([]byte, error) {
	var data string
	err := s.db.QueryRowContext(ctx, `SELECT data FROM title_removals WHERE plan_id = ?`, plan).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: read removal: %w", err)
	}
	return []byte(data), nil
}

// KeepTitle has a title never suggested for deletion again, or takes that back.
func (s *Store) KeepTitle(ctx context.Context, userID int64, kind string, id int64, keep bool) error {
	query, args := `DELETE FROM kept_titles WHERE kind = ? AND tmdb_id = ?`, []any{kind, id}
	if keep {
		query, args = `INSERT INTO kept_titles(kind, tmdb_id, user_id, created_at) VALUES(?, ?, ?, ?) ON CONFLICT DO NOTHING`, []any{kind, id, nullID(userID), stamp(time.Now())}
	}
	if _, err := s.db.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("store: keep title: %w", err)
	}
	return nil
}

// KeptTitles returns the keys of the titles that are never suggested.
func (s *Store) KeptTitles(ctx context.Context) (map[string]bool, error) {
	return s.titleKeys(ctx, `SELECT kind, tmdb_id FROM kept_titles`)
}

// SpareFolder has nothing in a library suggested for deletion, or takes that back.
func (s *Store) SpareFolder(ctx context.Context, id int64, spare bool) error {
	res, err := s.db.ExecContext(ctx, `UPDATE folders SET spared = ? WHERE id = ?`, spare, id)
	if err != nil {
		return fmt.Errorf("store: spare folder: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(domain.ErrNotFound, err)
	}
	return nil
}

// SparedFolders returns the libraries nothing is suggested from.
func (s *Store) SparedFolders(ctx context.Context) (map[int64]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM folders WHERE spared = 1`)
	if err != nil {
		return nil, fmt.Errorf("store: read folders: %w", err)
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: read folders: %w", err)
		}
		out[id] = true
	}
	return out, rows.Err()
}

// StillWanted returns the keys of titles somebody else still wants, without saying who or why:
// a title on a list, a favorite, a wish, or a series that was watched since a day. Whoever
// uses it must not split the answer.
func (s *Store) StillWanted(ctx context.Context, except int64, since string) (map[string]bool, error) {
	return s.titleKeys(ctx, `SELECT t.kind, t.tmdb_id FROM titles t WHERE t.id IN (
            SELECT w.title_id FROM user_titles w JOIN users u ON u.id = w.user_id WHERE u.disabled = 0 AND u.id <> ?1 AND w.status IN ('planned', 'watching')
            UNION SELECT r.title_id FROM user_ratings r JOIN users u ON u.id = r.user_id WHERE u.disabled = 0 AND u.id <> ?1 AND r.rating = 2
            UNION SELECT w.title_id FROM wishes w JOIN users u ON u.id = w.user_id WHERE u.disabled = 0 AND u.id <> ?1 AND w.state IN ('open', 'approved')
            UNION SELECT e.title_id FROM watch_events e JOIN users u ON u.id = e.user_id JOIN titles x ON x.id = e.title_id
                WHERE u.disabled = 0 AND u.id <> ?1 AND x.kind = 'series' AND e.watched_on >= ?2)`, except, since)
}

// ActiveWishes returns the keys of titles a person, or anybody for ID 0, has a wish for.
func (s *Store) ActiveWishes(ctx context.Context, userID int64, state domain.WishState) (map[string]bool, error) {
	return s.titleKeys(ctx, `SELECT DISTINCT t.kind, t.tmdb_id FROM wishes w JOIN titles t ON t.id = w.title_id WHERE w.state = ?1 AND (?2 = 0 OR w.user_id = ?2)`, state, userID)
}

// UnsettledRemovals returns the plans for whole titles that have hidden some of them, but are not
// going on.
func (s *Store) UnsettledRemovals(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT p.id FROM file_plans p JOIN title_removals r ON r.plan_id = p.id WHERE p.state <> 'confirmed'
        AND EXISTS (SELECT 1 FROM json_each(r.data, '$.titles') t WHERE json_extract(t.value, '$.hid') = 1)`)
	if err != nil {
		return nil, fmt.Errorf("store: read removals: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: read removals: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// Unread counts the accounts besides one whose media server has not said for a while what they
// have watched, or who are linked with none.
func (s *Store) Unread(ctx context.Context, except int64, since time.Time) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users u WHERE u.disabled = 0 AND u.role IS NOT NULL AND u.id <> ?1
        AND NOT EXISTS (SELECT 1 FROM media_server_users m WHERE m.user_id = u.id AND m.synced_at >= ?2)`, except, stamp(since)).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count accounts: %w", err)
	}
	return n, nil
}

// Viewing is how far one person is with a title.
type Viewing struct {
	Kind     string
	TMDBID   int64
	Units    int    // movies or different episodes, without specials
	Last     string // ISO 8601, may be empty
	Released int    // episodes until today, 0 if unknown
}

// Viewings returns what one person has watched, by title key. It is private to that person.
func (s *Store) Viewings(ctx context.Context, userID int64) (map[string]Viewing, error) {
	list, err := s.WatchProgress(ctx, userID)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT t.id, t.kind, t.tmdb_id FROM titles t JOIN watch_events e ON e.title_id = t.id WHERE e.user_id = ?`, userID)
	if err != nil {
		return nil, fmt.Errorf("store: read history: %w", err)
	}
	defer rows.Close()
	ids := map[int64]media.Title{}
	for rows.Next() {
		var t media.Title
		if err := rows.Scan(&t.ID, &t.Kind, &t.TMDBID); err != nil {
			return nil, fmt.Errorf("store: read history: %w", err)
		}
		ids[t.ID] = t
	}
	out := map[string]Viewing{}
	for _, p := range list {
		if t, ok := ids[p.TitleID]; ok {
			out[t.Key()] = Viewing{Kind: t.Kind, TMDBID: t.TMDBID, Units: p.Units, Last: p.Last, Released: p.Released}
		}
	}
	return out, rows.Err()
}

// TitleScores returns what TMDB says about titles and which of them are on the shared list, by
// title key.
func (s *Store) TitleScores(ctx context.Context) (map[string]media.Title, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT kind, tmdb_id, rating, votes, monitored FROM titles WHERE votes > 0 OR monitored = 1`)
	if err != nil {
		return nil, fmt.Errorf("store: read ratings: %w", err)
	}
	defer rows.Close()
	out := map[string]media.Title{}
	for rows.Next() {
		var t media.Title
		if err := rows.Scan(&t.Kind, &t.TMDBID, &t.Rating, &t.Votes, &t.Monitored); err != nil {
			return nil, fmt.Errorf("store: read ratings: %w", err)
		}
		out[t.Key()] = t
	}
	return out, rows.Err()
}

// Underway returns the places confirmed plans still have something to do with, without one plan.
func (s *Store) Underway(ctx context.Context, except string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT s.source, s.target FROM file_steps s JOIN file_plans p ON p.id = s.plan_id
        WHERE p.state = 'confirmed' AND p.id <> ? AND s.state IN ('planned', 'working')`, except)
	if err != nil {
		return nil, fmt.Errorf("store: read plans: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var from, to string
		if err := rows.Scan(&from, &to); err != nil {
			return nil, fmt.Errorf("store: read plans: %w", err)
		}
		out = append(out, from)
		if to != "" {
			out = append(out, to)
		}
	}
	return out, rows.Err()
}
