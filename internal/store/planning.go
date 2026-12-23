package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

// UserTitle is a title on somebody's list.
type UserTitle struct {
	Title     media.Title
	Status    domain.WatchStatus
	UpdatedAt time.Time
}

// MaxUserTitles is how many titles one list can hold.
const MaxUserTitles = 10_000

// ErrListFull reports a list that has reached MaxUserTitles.
var ErrListFull = errors.New("list is full")

// SetUserTitle puts a title on the list of one person and, in the same
// transaction, queues what has to follow. An empty status removes the title.
func (s *Store) SetUserTitle(ctx context.Context, userID int64, title media.Title, status domain.WatchStatus, follow *domain.Task) error {
	return s.tx(ctx, func(q querier) error {
		if status == "" {
			_, err := q.ExecContext(ctx, `DELETE FROM user_titles WHERE user_id = ? AND title_id = (SELECT id FROM titles WHERE kind = ? AND tmdb_id = ?)`,
				userID, title.Kind, title.TMDBID)
			if err != nil {
				return fmt.Errorf("store: remove from list: %w", err)
			}
			// The history must not put it back until more is watched.
			if _, err := q.ExecContext(ctx, `INSERT INTO user_settings(user_id, key, value) SELECT ?1, '`+removedPrefix+`' || t.id, ?4 FROM titles t
                WHERE t.kind = ?2 AND t.tmdb_id = ?3 AND EXISTS (SELECT 1 FROM watch_events e WHERE e.user_id = ?1 AND e.title_id = t.id)
                ON CONFLICT(user_id, key) DO UPDATE SET value = excluded.value`, userID, title.Kind, title.TMDBID, time.Now().Format(time.DateOnly)); err != nil {
				return fmt.Errorf("store: remember removal: %w", err)
			}
			return nil
		}
		id, err := ensureTitle(ctx, q, title)
		if err != nil {
			return err
		}
		var others int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM user_titles WHERE user_id = ? AND title_id <> ?`, userID, id).Scan(&others); err != nil {
			return fmt.Errorf("store: count list: %w", err)
		}
		if others >= MaxUserTitles {
			return ErrListFull
		}
		if _, err := q.ExecContext(ctx, `
            INSERT INTO user_titles(user_id, title_id, status, source, updated_at) VALUES(?, ?, ?, 'manual', ?)
            ON CONFLICT(user_id, title_id) DO UPDATE SET status = excluded.status, source = excluded.source, updated_at = excluded.updated_at`,
			userID, id, status, stamp(time.Now())); err != nil {
			return fmt.Errorf("store: save on list: %w", err)
		}
		if follow != nil {
			_, err = enqueueTask(ctx, q, *follow)
		}
		return err
	})
}

// UserStatuses returns the status of every title on the list of one person, by
// title key.
func (s *Store) UserStatuses(ctx context.Context, userID int64) (map[string]domain.WatchStatus, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT t.kind, t.tmdb_id, u.status FROM user_titles u JOIN titles t ON t.id = u.title_id WHERE u.user_id = ?`, userID)
	if err != nil {
		return nil, fmt.Errorf("store: read list: %w", err)
	}
	defer rows.Close()
	out := map[string]domain.WatchStatus{}
	for rows.Next() {
		var kind string
		var id int64
		var status domain.WatchStatus
		if err := rows.Scan(&kind, &id, &status); err != nil {
			return nil, fmt.Errorf("store: read list: %w", err)
		}
		out[media.Key(kind, id)] = status
	}
	return out, rows.Err()
}

// UserTitles returns the list of one person, last changed first.
func (s *Store) UserTitles(ctx context.Context, userID int64) ([]UserTitle, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT u.status, u.updated_at, `+titleColumns+titleFrom+`
        JOIN user_titles u ON u.title_id = t.id WHERE u.user_id = ? ORDER BY u.updated_at DESC, t.name`, userID)
	if err != nil {
		return nil, fmt.Errorf("store: read list: %w", err)
	}
	defer rows.Close()
	var out []UserTitle
	for rows.Next() {
		var u UserTitle
		var updated string
		u.Title, err = scanTitle(prefixedRow{rows, []any{&u.Status, &updated}})
		if err != nil {
			return nil, fmt.Errorf("store: read list: %w", err)
		}
		u.UpdatedAt, _ = time.Parse(expiryLayout, updated)
		out = append(out, u)
	}
	return out, rows.Err()
}

// prefixedRow scans additional leading columns.
type prefixedRow struct {
	row    rowScanner
	prefix []any
}

func (p prefixedRow) Scan(dest ...any) error { return p.row.Scan(append(p.prefix, dest...)...) }

// Release is one coming date of a title.
type Release struct {
	Kind       string // of the title
	TMDBID     int64
	Name       string
	Poster     string
	Date       string
	Season     int
	Episode    int
	Episodic   string // name of the episode
	Release    string // kind of release of a movie, may be empty
	Collection string // set when only the collection connects the movie
	Followed   bool   // on the person's list
	Shared     bool   // owned, or on the shared virtual collection
}

// Releases returns what is released from one day to another, for titles on the
// list of one person and for the shared inventory. owned holds title keys.
func (s *Store) Releases(ctx context.Context, userID int64, owned []string, from, to string) ([]Release, error) {
	if owned == nil {
		owned = []string{}
	}
	keys, err := json.Marshal(owned)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
        WITH relevant AS (
            SELECT t.*, EXISTS (SELECT 1 FROM user_titles u WHERE u.title_id = t.id AND u.user_id = ?1 AND u.status <> 'dropped') AS followed,
                (t.monitored = 1 OR t.kind || ':' || t.tmdb_id IN (SELECT value FROM json_each(?2))) AS shared
            FROM titles t
            WHERE NOT EXISTS (SELECT 1 FROM user_titles u WHERE u.title_id = t.id AND u.user_id = ?1 AND u.status = 'dropped')
        ), picked AS (SELECT * FROM relevant WHERE followed OR shared)
        SELECT p.kind, p.tmdb_id, p.name, p.poster, e.air_date, s.number, e.number, e.name, '', '', p.followed, p.shared
            FROM picked p JOIN seasons s ON s.title_id = p.id JOIN episodes e ON e.season_id = s.id
            WHERE e.air_date BETWEEN ?3 AND ?4 AND s.number > 0
        UNION
        SELECT p.kind, p.tmdb_id, p.name, p.poster, json_extract(p.next_episode, '$.airDate'), json_extract(p.next_episode, '$.season'),
                json_extract(p.next_episode, '$.number'), COALESCE(json_extract(p.next_episode, '$.name'), ''), '', '', p.followed, p.shared
            FROM picked p WHERE p.next_episode IS NOT NULL AND json_extract(p.next_episode, '$.airDate') BETWEEN ?3 AND ?4
                AND NOT EXISTS (SELECT 1 FROM seasons s JOIN episodes e ON e.season_id = s.id WHERE s.title_id = p.id
                    AND s.number = json_extract(p.next_episode, '$.season') AND e.number = json_extract(p.next_episode, '$.number'))
        UNION
        SELECT p.kind, p.tmdb_id, p.name, p.poster, r.date, 0, 0, '', r.kind, '', p.followed, p.shared
            FROM picked p JOIN title_releases r ON r.title_id = p.id WHERE p.kind = 'movie' AND r.date BETWEEN ?3 AND ?4
        UNION
        SELECT p.kind, p.tmdb_id, p.name, p.poster, p.release_date, 0, 0, '', '', '', p.followed, p.shared
            FROM picked p WHERE p.kind = 'movie' AND p.release_date BETWEEN ?3 AND ?4
                AND NOT EXISTS (SELECT 1 FROM title_releases r WHERE r.title_id = p.id)
        UNION
        SELECT t.kind, t.tmdb_id, t.name, t.poster, t.release_date, 0, 0, '', '', c.name, max(p.followed), max(p.shared)
            FROM picked p JOIN collections c ON c.tmdb_id = p.collection_id JOIN collection_parts cp ON cp.collection_id = c.tmdb_id
            JOIN relevant t ON t.id = cp.title_id
            WHERE t.release_date BETWEEN ?3 AND ?4 AND NOT t.followed AND NOT t.shared GROUP BY t.id
        ORDER BY 5, 3, 6, 7`, userID, string(keys), from, to)
	if err != nil {
		return nil, fmt.Errorf("store: read releases: %w", err)
	}
	defer rows.Close()
	var out []Release
	for rows.Next() {
		var r Release
		if err := rows.Scan(&r.Kind, &r.TMDBID, &r.Name, &r.Poster, &r.Date, &r.Season, &r.Episode, &r.Episodic, &r.Release, &r.Collection, &r.Followed, &r.Shared); err != nil {
			return nil, fmt.Errorf("store: read releases: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Providers returns the providers known for a region, most prominent first.
func (s *Store) Providers(ctx context.Context, region string) ([]domain.Provider, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT region, tmdb_id, name, logo, priority, movies, series, group_key, group_override, active, seen_at
        FROM providers WHERE region = ? ORDER BY priority, name`, region)
	if err != nil {
		return nil, fmt.Errorf("store: read providers: %w", err)
	}
	defer rows.Close()
	var out []domain.Provider
	for rows.Next() {
		var p domain.Provider
		var seen string
		if err := rows.Scan(&p.Region, &p.ID, &p.Name, &p.Logo, &p.Priority, &p.Movies, &p.Series, &p.Group, &p.Override, &p.Active, &seen); err != nil {
			return nil, fmt.Errorf("store: read providers: %w", err)
		}
		p.SeenAt, _ = time.Parse(expiryLayout, seen)
		out = append(out, p)
	}
	return out, rows.Err()
}

// ReplaceProviders stores the current providers of a region. Missing ones
// become inactive. Known ones keep their group even if they were renamed.
func (s *Store) ReplaceProviders(ctx context.Context, region string, providers []domain.Provider) error {
	return s.tx(ctx, func(q querier) error {
		if _, err := q.ExecContext(ctx, `UPDATE providers SET active = 0 WHERE region = ?`, region); err != nil {
			return fmt.Errorf("store: update providers: %w", err)
		}
		now := stamp(time.Now())
		for _, p := range providers {
			if _, err := q.ExecContext(ctx, `
                INSERT INTO providers(region, tmdb_id, name, logo, priority, movies, series, group_key, active, seen_at) VALUES(?, ?, ?, ?, ?, ?, ?, ?, 1, ?)
                ON CONFLICT(region, tmdb_id) DO UPDATE SET name = excluded.name, logo = excluded.logo, priority = excluded.priority,
                    movies = excluded.movies, series = excluded.series, active = 1, seen_at = excluded.seen_at`,
				region, p.ID, p.Name, p.Logo, p.Priority, p.Movies, p.Series, p.Group, now); err != nil {
				return fmt.Errorf("store: save provider: %w", err)
			}
		}
		return nil
	})
}

// SetProviderGroup corrects the group of a provider; empty restores the rule.
func (s *Store) SetProviderGroup(ctx context.Context, region string, id int64, group string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE providers SET group_override = ? WHERE region = ? AND tmdb_id = ?`, group, region, id)
	if err != nil {
		return fmt.Errorf("store: correct provider group: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return domain.ErrNotFound
	}
	return nil
}

// UserProviders returns what one person chose, by provider group.
func (s *Store) UserProviders(ctx context.Context, userID int64) (map[string]domain.ProviderChoice, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT provider_group, subscribed, wanted FROM user_providers WHERE user_id = ?`, userID)
	if err != nil {
		return nil, fmt.Errorf("store: read provider choice: %w", err)
	}
	defer rows.Close()
	out := map[string]domain.ProviderChoice{}
	for rows.Next() {
		var group string
		var c domain.ProviderChoice
		if err := rows.Scan(&group, &c.Subscribed, &c.Wanted); err != nil {
			return nil, fmt.Errorf("store: read provider choice: %w", err)
		}
		out[group] = c
	}
	return out, rows.Err()
}

// SetUserProviders stores the choice of one person for the given groups. Other
// groups keep theirs.
func (s *Store) SetUserProviders(ctx context.Context, userID int64, choices map[string]domain.ProviderChoice) error {
	return s.tx(ctx, func(q querier) error {
		for group, c := range choices {
			var err error
			if c == (domain.ProviderChoice{}) {
				_, err = q.ExecContext(ctx, `DELETE FROM user_providers WHERE user_id = ? AND provider_group = ?`, userID, group)
			} else {
				_, err = q.ExecContext(ctx, `INSERT INTO user_providers(user_id, provider_group, subscribed, wanted) VALUES(?, ?, ?, ?)
                    ON CONFLICT(user_id, provider_group) DO UPDATE SET subscribed = excluded.subscribed, wanted = excluded.wanted`, userID, group, c.Subscribed, c.Wanted)
			}
			if err != nil {
				return fmt.Errorf("store: save provider choice: %w", err)
			}
		}
		return nil
	})
}

// Posters returns the posters of the given title keys.
func (s *Store) Posters(ctx context.Context, keys []string) (map[string]string, error) {
	raw, err := json.Marshal(keys)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT kind || ':' || tmdb_id, poster FROM titles
        WHERE poster <> '' AND kind || ':' || tmdb_id IN (SELECT value FROM json_each(?))`, string(raw))
	if err != nil {
		return nil, fmt.Errorf("store: read posters: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var key, poster string
		if err := rows.Scan(&key, &poster); err != nil {
			return nil, fmt.Errorf("store: read posters: %w", err)
		}
		out[key] = poster
	}
	return out, rows.Err()
}
