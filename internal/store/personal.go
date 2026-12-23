package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

// ServerLink says which account of a media server belongs to a person.
type ServerLink struct {
	UserID   int64
	SourceID string
	External string // ID on the media server
	Name     string // there
	SyncedAt time.Time
}

// ServerLinks returns the links of one person, or of everybody for ID 0.
func (s *Store) ServerLinks(ctx context.Context, userID int64) ([]ServerLink, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT user_id, source_id, external_id, external_name, synced_at FROM media_server_users
        WHERE ?1 = 0 OR user_id = ?1 ORDER BY user_id, source_id`, userID)
	if err != nil {
		return nil, fmt.Errorf("store: read media server accounts: %w", err)
	}
	defer rows.Close()
	var out []ServerLink
	for rows.Next() {
		var l ServerLink
		var synced sql.NullString
		if err := rows.Scan(&l.UserID, &l.SourceID, &l.External, &l.Name, &synced); err != nil {
			return nil, fmt.Errorf("store: read media server accounts: %w", err)
		}
		l.SyncedAt = parseStamp(synced)
		out = append(out, l)
	}
	return out, rows.Err()
}

// SetServerLink links a person with an account of a media server. Without an
// external ID it removes the link. What another account brought disappears.
func (s *Store) SetServerLink(ctx context.Context, l ServerLink) error {
	return s.tx(ctx, func(q querier) error {
		var current string
		err := q.QueryRowContext(ctx, `SELECT external_id FROM media_server_users WHERE user_id = ? AND source_id = ?`, l.UserID, l.SourceID).Scan(&current)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("store: read media server account: %w", err)
		}
		if current == l.External {
			return nil
		}
		var exists int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE id = ?`, l.UserID).Scan(&exists); err != nil || exists == 0 {
			return errors.Join(domain.ErrNotFound, err)
		}
		if _, err := q.ExecContext(ctx, `DELETE FROM media_server_users WHERE user_id = ? AND source_id = ?`, l.UserID, l.SourceID); err != nil {
			return fmt.Errorf("store: remove media server account: %w", err)
		}
		before, err := historyTitles(ctx, q, l.UserID)
		if err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `DELETE FROM watch_events WHERE user_id = ? AND source = ?`, l.UserID, ServerSource(l.SourceID)); err != nil {
			return fmt.Errorf("store: remove events: %w", err)
		}
		if _, err := q.ExecContext(ctx, `DELETE FROM user_titles WHERE user_id = ?1 AND source = 'history'
            AND NOT EXISTS (SELECT 1 FROM watch_events e WHERE e.user_id = ?1 AND e.title_id = user_titles.title_id)`, l.UserID); err != nil {
			return fmt.Errorf("store: update own list: %w", err)
		}
		if err := dropUnusedTitles(ctx, q, before); err != nil {
			return err
		}
		if l.External == "" {
			return nil
		}
		if _, err := q.ExecContext(ctx, `INSERT INTO media_server_users(user_id, source_id, external_id, external_name) VALUES(?, ?, ?, ?)`,
			l.UserID, l.SourceID, l.External, l.Name); err != nil {
			return fmt.Errorf("store: save media server account: %w", err)
		}
		return nil
	})
}

// ForgetServer removes the links with a media server that is no longer used.
// What was watched there stays in the histories.
func (s *Store) ForgetServer(ctx context.Context, sourceID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM media_server_users WHERE source_id = ?`, sourceID); err != nil {
		return fmt.Errorf("store: remove media server accounts: %w", err)
	}
	return nil
}

// ServerSource is the source of events from a media server.
func ServerSource(sourceID string) string { return "server:" + sourceID }

// ServerWatched is a movie or episode watched on a media server.
type ServerWatched struct {
	Title  media.Title
	Season int // 0 for movies
	Number int
	Date   string
}

// ReplaceServerEvents stores what one person has watched on a media server. Only
// titles that are still there, given by key, can become unwatched: deleting a
// file does not change what somebody has seen. It does nothing if the link has
// changed or the person has switched it off since. changed reports whether
// anything is different from before.
func (s *Store) ReplaceServerEvents(ctx context.Context, l ServerLink, watched []ServerWatched, present []string) (changed bool, err error) {
	source := ServerSource(l.SourceID)
	err = s.tx(ctx, func(q querier) error {
		var linked int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM media_server_users WHERE user_id = ? AND source_id = ? AND external_id = ?`, l.UserID, l.SourceID, l.External).Scan(&linked); err != nil {
			return fmt.Errorf("store: read media server account: %w", err)
		}
		off, err := userSetting(ctx, q, l.UserID, SettingJellyfin)
		if err != nil || linked == 0 || off == Off {
			return err
		}
		var before int
		if err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM watch_events WHERE user_id = ? AND source = ?`, l.UserID, source).Scan(&before); err != nil {
			return fmt.Errorf("store: read events: %w", err)
		}
		ids := map[string]int64{}
		type entry struct {
			ID     int64  `json:"id"`
			Season int    `json:"s"`
			Number int    `json:"n"`
			Date   string `json:"d"`
		}
		entries := []entry{}
		for _, w := range watched {
			id, ok := ids[w.Title.Key()]
			if !ok {
				if id, err = ensureTitle(ctx, q, w.Title); err != nil {
					return err
				}
				ids[w.Title.Key()] = id
			}
			entries = append(entries, entry{id, w.Season, w.Number, w.Date})
		}
		raw, err := json.Marshal(entries)
		if err != nil {
			return err
		}
		there, err := json.Marshal(append([]string{}, present...))
		if err != nil {
			return err
		}
		const given = `(SELECT json_extract(value, '$.id') AS id, json_extract(value, '$.s') AS s, json_extract(value, '$.n') AS n, json_extract(value, '$.d') AS d FROM json_each(?3))`
		res, err := q.ExecContext(ctx, `DELETE FROM watch_events WHERE user_id = ?1 AND source = ?2
            AND (title_id, season, number, watched_on) NOT IN (SELECT id, s, n, d FROM `+given+`)
            AND title_id IN (SELECT id FROM titles WHERE kind || ':' || tmdb_id IN (SELECT value FROM json_each(?4)))`, l.UserID, source, string(raw), string(there))
		if err != nil {
			return fmt.Errorf("store: remove events: %w", err)
		}
		removed, _ := res.RowsAffected()
		if _, err := q.ExecContext(ctx, `INSERT INTO watch_events(user_id, title_id, season, number, watched_on, source)
            SELECT ?1, id, s, n, d, ?2 FROM `+given+` WHERE true ON CONFLICT DO NOTHING`, l.UserID, source, string(raw)); err != nil {
			return fmt.Errorf("store: save events: %w", err)
		}
		var after int
		if err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM watch_events WHERE user_id = ? AND source = ?`, l.UserID, source).Scan(&after); err != nil {
			return fmt.Errorf("store: read events: %w", err)
		}
		changed = removed > 0 || after != before
		if _, err := q.ExecContext(ctx, `UPDATE media_server_users SET synced_at = ? WHERE user_id = ? AND source_id = ?`, stamp(time.Now()), l.UserID, l.SourceID); err != nil {
			return fmt.Errorf("store: save time of reading: %w", err)
		}
		return nil
	})
	return changed, err
}

// ClearDerived removes everything the history put on the list of one person.
func (s *Store) ClearDerived(ctx context.Context, userID int64) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM user_titles WHERE user_id = ? AND source = 'history'`, userID); err != nil {
		return fmt.Errorf("store: update own list: %w", err)
	}
	return nil
}

// Ratings returns what one person thinks of titles, by title key.
func (s *Store) Ratings(ctx context.Context, userID int64) (map[string]domain.Rating, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT t.kind, t.tmdb_id, r.rating FROM user_ratings r JOIN titles t ON t.id = r.title_id WHERE r.user_id = ?`, userID)
	if err != nil {
		return nil, fmt.Errorf("store: read ratings: %w", err)
	}
	defer rows.Close()
	out := map[string]domain.Rating{}
	for rows.Next() {
		var kind string
		var id int64
		var rating domain.Rating
		if err := rows.Scan(&kind, &id, &rating); err != nil {
			return nil, fmt.Errorf("store: read ratings: %w", err)
		}
		out[media.Key(kind, id)] = rating
	}
	return out, rows.Err()
}

// RatedTitles returns the titles one person has rated.
func (s *Store) RatedTitles(ctx context.Context, userID int64) ([]media.Title, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+titleColumns+titleFrom+`JOIN user_ratings r ON r.title_id = t.id WHERE r.user_id = ?`, userID)
	if err != nil {
		return nil, fmt.Errorf("store: read ratings: %w", err)
	}
	defer rows.Close()
	var out []media.Title
	for rows.Next() {
		t, err := scanTitle(rows)
		if err != nil {
			return nil, fmt.Errorf("store: read ratings: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// SetRating stores or, with RatingNone, removes a rating.
func (s *Store) SetRating(ctx context.Context, userID int64, title media.Title, rating domain.Rating) error {
	return s.tx(ctx, func(q querier) error {
		if rating == domain.RatingNone {
			if _, err := q.ExecContext(ctx, `DELETE FROM user_ratings WHERE user_id = ? AND title_id = (SELECT id FROM titles WHERE kind = ? AND tmdb_id = ?)`, userID, title.Kind, title.TMDBID); err != nil {
				return fmt.Errorf("store: remove rating: %w", err)
			}
			return nil
		}
		id, err := ensureTitle(ctx, q, title)
		if err != nil {
			return err
		}
		var count int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM user_ratings WHERE user_id = ? AND title_id <> ?`, userID, id).Scan(&count); err != nil {
			return fmt.Errorf("store: count ratings: %w", err)
		}
		if count >= MaxUserTitles {
			return ErrListFull
		}
		if _, err := q.ExecContext(ctx, `INSERT INTO user_ratings(user_id, title_id, rating, updated_at) VALUES(?, ?, ?, ?)
            ON CONFLICT(user_id, title_id) DO UPDATE SET rating = excluded.rating, updated_at = excluded.updated_at`, userID, id, rating, stamp(time.Now())); err != nil {
			return fmt.Errorf("store: save rating: %w", err)
		}
		return nil
	})
}

// Origins of personal suggestions.
const (
	SuggestedByRules = "rules"
	SuggestedByAI    = "ai"
)

// Suggestion is a title suggested to one person. Data is JSON of the service.
type Suggestion struct {
	Kind   string
	TMDBID int64
	Score  float64
	Data   []byte
}

// Suggestions returns the suggestions of one origin, best first.
func (s *Store) Suggestions(ctx context.Context, userID int64, origin string) ([]Suggestion, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT kind, tmdb_id, score, data FROM user_suggestions WHERE user_id = ? AND origin = ? ORDER BY score DESC, tmdb_id`, userID, origin)
	if err != nil {
		return nil, fmt.Errorf("store: read suggestions: %w", err)
	}
	defer rows.Close()
	var out []Suggestion
	for rows.Next() {
		var v Suggestion
		if err := rows.Scan(&v.Kind, &v.TMDBID, &v.Score, &v.Data); err != nil {
			return nil, fmt.Errorf("store: read suggestions: %w", err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// ReplaceSuggestions stores new suggestions unless the history they are based on
// was deleted in the meantime or, for those of a model, consent was withdrawn.
func (s *Store) ReplaceSuggestions(ctx context.Context, userID int64, origin, epoch, consent string, suggestions []Suggestion) error {
	return s.tx(ctx, func(q querier) error {
		current, err := userSetting(ctx, q, userID, settingEpoch)
		if err != nil || current != epoch {
			return err
		}
		at := SettingRulesAt
		if origin == SuggestedByAI {
			at = SettingAIAt
			given, err := userSetting(ctx, q, userID, SettingAIConsent)
			if err != nil || given == "" || given != consent {
				return err
			}
		}
		if _, err := q.ExecContext(ctx, `DELETE FROM user_suggestions WHERE user_id = ? AND origin = ?`, userID, origin); err != nil {
			return fmt.Errorf("store: replace suggestions: %w", err)
		}
		for _, v := range suggestions {
			if _, err := q.ExecContext(ctx, `INSERT INTO user_suggestions(user_id, origin, kind, tmdb_id, score, data) VALUES(?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
				userID, origin, v.Kind, v.TMDBID, v.Score, string(v.Data)); err != nil {
				return fmt.Errorf("store: save suggestion: %w", err)
			}
		}
		return setUserSetting(ctx, q, userID, at, time.Now().UTC().Format(time.RFC3339))
	})
}

// SetAIConsent allows sending titles to one service, or withdraws that together
// with what came of it.
func (s *Store) SetAIConsent(ctx context.Context, userID int64, service string) error {
	return s.tx(ctx, func(q querier) error {
		if err := setUserSetting(ctx, q, userID, SettingAIConsent, service); err != nil {
			return err
		}
		for _, key := range []string{SettingAIAt, SettingAIProblem} {
			if err := setUserSetting(ctx, q, userID, key, ""); err != nil {
				return err
			}
		}
		if _, err := q.ExecContext(ctx, `DELETE FROM user_suggestions WHERE user_id = ? AND origin = 'ai'`, userID); err != nil {
			return fmt.Errorf("store: remove suggestions: %w", err)
		}
		return nil
	})
}

// Dismissed returns the keys of titles one person does not want suggested.
func (s *Store) Dismissed(ctx context.Context, userID int64) (map[string]bool, error) {
	return s.titleKeys(ctx, `SELECT kind, tmdb_id FROM user_dismissed WHERE user_id = ?`, userID)
}

// Dismiss keeps a title out of the suggestions of one person, or allows it again.
func (s *Store) Dismiss(ctx context.Context, userID int64, kind string, tmdbID int64, dismissed bool) error {
	var err error
	if dismissed {
		_, err = s.db.ExecContext(ctx, `INSERT INTO user_dismissed(user_id, kind, tmdb_id, created_at)
            SELECT ?1, ?2, ?3, ?4 WHERE (SELECT COUNT(*) FROM user_dismissed WHERE user_id = ?1) < ?5 ON CONFLICT DO NOTHING`, userID, kind, tmdbID, stamp(time.Now()), MaxUserTitles)
	} else {
		_, err = s.db.ExecContext(ctx, `DELETE FROM user_dismissed WHERE user_id = ? AND kind = ? AND tmdb_id = ?`, userID, kind, tmdbID)
	}
	if err != nil {
		return fmt.Errorf("store: save dismissal: %w", err)
	}
	return nil
}

// ClearDismissed allows all dismissed titles again.
func (s *Store) ClearDismissed(ctx context.Context, userID int64) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM user_dismissed WHERE user_id = ?`, userID); err != nil {
		return fmt.Errorf("store: clear dismissals: %w", err)
	}
	return nil
}

// HasTitle reports whether a title belongs to one person: listed, watched, rated
// or wished for.
func (s *Store) HasTitle(ctx context.Context, userID int64, kind string, tmdbID int64) (bool, error) {
	var has bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM titles t WHERE t.kind = ?2 AND t.tmdb_id = ?3 AND (
        EXISTS (SELECT 1 FROM user_titles WHERE title_id = t.id AND user_id = ?1) OR EXISTS (SELECT 1 FROM watch_events WHERE title_id = t.id AND user_id = ?1)
        OR EXISTS (SELECT 1 FROM user_ratings WHERE title_id = t.id AND user_id = ?1) OR EXISTS (SELECT 1 FROM wishes WHERE title_id = t.id AND user_id = ?1)))`,
		userID, kind, tmdbID).Scan(&has)
	if err != nil {
		return false, fmt.Errorf("store: find title of a person: %w", err)
	}
	return has, nil
}

// UserLocale returns the language one person chose for the interface.
func (s *Store) UserLocale(ctx context.Context, userID int64) (string, error) {
	var locale string
	err := s.db.QueryRowContext(ctx, `SELECT locale FROM users WHERE id = ?`, userID).Scan(&locale)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("store: read language: %w", err)
	}
	return locale, nil
}

// OffersOf returns who has the given titles, by title key.
func (s *Store) OffersOf(ctx context.Context, keys []string) (map[string][]media.Offer, error) {
	raw, err := json.Marshal(append([]string{}, keys...))
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT t.kind, t.tmdb_id, o.provider_id, o.offer FROM title_providers o JOIN titles t ON t.id = o.title_id
        WHERE t.kind || ':' || t.tmdb_id IN (SELECT value FROM json_each(?)) ORDER BY o.provider_id, o.offer`, string(raw))
	if err != nil {
		return nil, fmt.Errorf("store: read offers: %w", err)
	}
	defer rows.Close()
	out := map[string][]media.Offer{}
	for rows.Next() {
		var kind string
		var id int64
		var o media.Offer
		if err := rows.Scan(&kind, &id, &o.ProviderID, &o.Kind); err != nil {
			return nil, fmt.Errorf("store: read offers: %w", err)
		}
		key := media.Key(kind, id)
		out[key] = append(out[key], o)
	}
	return out, rows.Err()
}

// ActiveUsers returns the IDs of accounts with a role that were seen since then.
func (s *Store) ActiveUsers(ctx context.Context, since time.Time) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM users WHERE disabled = 0 AND role_id IS NOT NULL AND last_seen >= ? ORDER BY id`, since.UTC().Format(timeLayout))
	if err != nil {
		return nil, fmt.Errorf("store: read active accounts: %w", err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: read active accounts: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// CountOwn counts the rows of one person in a table of personal data.
func (s *Store) CountOwn(ctx context.Context, table string, userID int64) (int, error) {
	switch table {
	case "imports", "import_titles", "import_rows", "watch_events", "user_suggestions", "user_titles", "user_ratings", "wishes":
	default:
		return 0, fmt.Errorf("store: %q holds no personal data", table)
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table+` WHERE user_id = ?`, userID).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count personal data: %w", err)
	}
	return n, nil
}
