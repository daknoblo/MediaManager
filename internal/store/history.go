package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

// Origins of a status on a personal list. Derived ones never replace decisions.
const (
	statusHistory = "history" // others are "manual"
)

// Import is one file somebody handed in.
type Import struct {
	ID        int64
	Source    string
	State     domain.ImportState
	Language  string
	Added     int // new lines
	Known     int // lines an earlier import already had
	Skipped   int
	Invalid   int
	CreatedAt time.Time
}

// Candidate is a title an imported name may stand for.
type Candidate struct {
	Kind   string  `json:"kind"`
	TMDBID int64   `json:"id"`
	Name   string  `json:"name"`
	Year   int     `json:"year,omitempty"`
	Poster string  `json:"poster,omitempty"`
	Score  float64 `json:"score"`
}

// ImportTitle is a name in imported files with what it stands for.
type ImportTitle struct {
	ID         int64
	Source     string
	Key        string
	Cluster    string
	Name       string
	Series     bool
	State      domain.MatchState
	Kind       string // of the title it stands for
	TMDBID     int64  // 0 while unknown
	Title      string
	Year       int
	Poster     string
	Confidence float64
	Decided    bool
	Episodes   bool // still have to be found
	Candidates []Candidate
	Lines      int
	Found      int // lines whose episode is known
	First      string
	Last       string
}

// ImportRow is one line of an imported file.
type ImportRow struct {
	ID      int64
	Key     string // of its title
	Dedupe  string
	Title   string
	Date    string
	Season  int
	Episode string
	Number  int
}

// AddImport stores a file that was read. Lines earlier imports already had are
// counted only. Without a new line nothing is stored and the ID stays 0.
func (s *Store) AddImport(ctx context.Context, userID int64, imp Import, titles []ImportTitle, rows []ImportRow) (Import, error) {
	err := s.tx(ctx, func(q querier) error {
		var open int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM imports WHERE user_id = ? AND state <> 'done'`, userID).Scan(&open); err != nil {
			return fmt.Errorf("store: find open import: %w", err)
		}
		if open > 0 {
			return domain.ErrImportOpen
		}
		known := map[string]bool{}
		keys, err := q.QueryContext(ctx, `SELECT dedupe_key FROM import_rows WHERE user_id = ?`, userID)
		if err != nil {
			return fmt.Errorf("store: read imported lines: %w", err)
		}
		for keys.Next() {
			var key string
			if err := keys.Scan(&key); err != nil {
				_ = keys.Close()
				return fmt.Errorf("store: read imported lines: %w", err)
			}
			known[key] = true
		}
		if err := keys.Close(); err != nil {
			return err
		}
		needed := map[string]bool{}
		for _, r := range rows {
			if known[r.Dedupe] {
				imp.Known++
			} else {
				imp.Added++
				needed[r.Key] = true
			}
		}
		if imp.Added == 0 {
			return nil
		}
		imp.CreatedAt, imp.State = time.Now(), domain.ImportMatching
		if err := q.QueryRowContext(ctx, `INSERT INTO imports(user_id, source, state, language, added, known, skipped, invalid, created_at)
            VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`, userID, imp.Source, imp.State, imp.Language, imp.Added, imp.Known, imp.Skipped, imp.Invalid,
			stamp(imp.CreatedAt)).Scan(&imp.ID); err != nil {
			return fmt.Errorf("store: save import: %w", err)
		}
		ids := map[string]int64{}
		for _, t := range titles {
			if !needed[t.Key] {
				continue
			}
			var id int64
			if t.TMDBID > 0 {
				// The file itself says which title it is. What a person has decided about it stays.
				// Titles are shared by everybody, so the text of the file must not get there.
				title, err := ensureTitle(ctx, q, media.Title{Kind: t.Kind, TMDBID: t.TMDBID, Name: Nameless(t.TMDBID)})
				if err != nil {
					return err
				}
				if err := q.QueryRowContext(ctx, `INSERT INTO import_titles(user_id, source, key, cluster, name, series, state, title_id, confidence, episodes) VALUES(?, ?, ?, ?, ?, ?, 'matched', ?, 1, ?)
                    ON CONFLICT(user_id, source, key) DO UPDATE SET episodes = excluded.episodes AND state = 'matched' RETURNING id`,
					userID, imp.Source, t.Key, t.Cluster, t.Name, t.Series, title, t.Kind == media.MediaSeries).Scan(&id); err != nil {
					return fmt.Errorf("store: save imported title: %w", err)
				}
				ids[t.Key] = id
				continue
			}
			// New lines of a known series need their episodes.
			if err := q.QueryRowContext(ctx, `INSERT INTO import_titles(user_id, source, key, cluster, name, series, state) VALUES(?, ?, ?, ?, ?, ?, 'new')
                ON CONFLICT(user_id, source, key) DO UPDATE SET episodes = state = 'matched' RETURNING id`,
				userID, imp.Source, t.Key, t.Cluster, t.Name, t.Series).Scan(&id); err != nil {
				return fmt.Errorf("store: save imported title: %w", err)
			}
			ids[t.Key] = id
		}
		for _, r := range rows {
			if known[r.Dedupe] {
				continue
			}
			if _, err := q.ExecContext(ctx, `INSERT INTO import_rows(user_id, import_id, import_title_id, raw_title, watched_on, season, episode, number, dedupe_key)
                VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)`, userID, imp.ID, ids[r.Key], r.Title, r.Date, r.Season, r.Episode, r.Number, r.Dedupe); err != nil {
				return fmt.Errorf("store: save imported line: %w", err)
			}
		}
		return nil
	})
	return imp, err
}

// Imports returns the last files of one person, newest first.
func (s *Store) Imports(ctx context.Context, userID int64, limit int) ([]Import, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, source, state, language, added, known, skipped, invalid, created_at FROM imports
        WHERE user_id = ? ORDER BY id DESC LIMIT ?`, userID, limit)
	if err != nil {
		return nil, fmt.Errorf("store: read imports: %w", err)
	}
	defer rows.Close()
	var out []Import
	for rows.Next() {
		var i Import
		var created string
		if err := rows.Scan(&i.ID, &i.Source, &i.State, &i.Language, &i.Added, &i.Known, &i.Skipped, &i.Invalid, &created); err != nil {
			return nil, fmt.Errorf("store: read imports: %w", err)
		}
		i.CreatedAt, _ = time.Parse(expiryLayout, created)
		out = append(out, i)
	}
	return out, rows.Err()
}

// numbered is true for titles the file itself named by their number. What is stored about them
// is not shown: it would tell which numbers are known here, and so what others have.
const numbered = `(m.decided = 0 AND t.id IS NOT NULL AND m.key = t.kind || ' tmdb ' || t.tmdb_id)`

const importTitleColumns = `m.id, m.source, m.key, m.cluster, m.name, m.series, m.state, m.confidence, m.decided, m.episodes, m.candidates,
    COALESCE(t.kind, ''), COALESCE(t.tmdb_id, 0), CASE WHEN ` + numbered + ` THEN m.name ELSE COALESCE(t.name, '') END,
    CASE WHEN ` + numbered + ` THEN 0 ELSE COALESCE(t.year, 0) END, CASE WHEN ` + numbered + ` THEN '' ELSE COALESCE(t.poster, '') END,
    (SELECT COUNT(*) FROM import_rows r WHERE r.import_title_id = m.id),
    (SELECT COUNT(*) FROM import_rows r WHERE r.import_title_id = m.id AND r.found_number IS NOT NULL),
    COALESCE((SELECT MIN(watched_on) FROM import_rows r WHERE r.import_title_id = m.id), ''),
    COALESCE((SELECT MAX(watched_on) FROM import_rows r WHERE r.import_title_id = m.id), '')`

func (s *Store) importTitles(ctx context.Context, where string, args ...any) ([]ImportTitle, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+importTitleColumns+` FROM import_titles m LEFT JOIN titles t ON t.id = m.title_id `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("store: read imported titles: %w", err)
	}
	defer rows.Close()
	var out []ImportTitle
	for rows.Next() {
		var m ImportTitle
		var candidates string
		if err := rows.Scan(&m.ID, &m.Source, &m.Key, &m.Cluster, &m.Name, &m.Series, &m.State, &m.Confidence, &m.Decided, &m.Episodes, &candidates,
			&m.Kind, &m.TMDBID, &m.Title, &m.Year, &m.Poster, &m.Lines, &m.Found, &m.First, &m.Last); err != nil {
			return nil, fmt.Errorf("store: read imported titles: %w", err)
		}
		if err := json.Unmarshal([]byte(candidates), &m.Candidates); err != nil {
			return nil, fmt.Errorf("store: read candidates: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// UnmatchedTitles returns some of what still has to be looked up, series first: they
// explain names the file does not mark as series.
func (s *Store) UnmatchedTitles(ctx context.Context, userID int64) ([]ImportTitle, error) {
	return s.importTitles(ctx, `WHERE m.user_id = ? AND (m.state = 'new' OR m.episodes = 1) ORDER BY m.cluster, m.series DESC, m.id LIMIT 400`, userID)
}

// ImportTitle returns one name of the person, or nil.
func (s *Store) ImportTitle(ctx context.Context, userID, id int64) (*ImportTitle, error) {
	found, err := s.importTitles(ctx, `WHERE m.user_id = ? AND m.id = ?`, userID, id)
	if err != nil || len(found) == 0 {
		return nil, err
	}
	return &found[0], nil
}

// MatchedTitles returns what names were found to stand for, most lines first.
func (s *Store) MatchedTitles(ctx context.Context, userID int64, query string, limit, offset int) (titles []ImportTitle, total int, err error) {
	like := "%" + escapeLike(query) + "%"
	const where = `m.user_id = ?1 AND m.state = 'matched' AND (m.name LIKE ?2 ESCAPE '\' OR (t.name LIKE ?2 ESCAPE '\' AND NOT ` + numbered + `))`
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM import_titles m JOIN titles t ON t.id = m.title_id WHERE `+where, userID, like).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store: count imported titles: %w", err)
	}
	titles, err = s.importTitles(ctx, `WHERE `+where+` ORDER BY m.confidence, m.cluster, m.name LIMIT ?3 OFFSET ?4`, userID, like, limit, offset)
	return titles, total, err
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// ReviewClusters returns the names a person has to decide about, a page of
// clusters at a time, those with the most lines first.
func (s *Store) ReviewClusters(ctx context.Context, userID int64, limit, offset int) (titles []ImportTitle, clusters int, err error) {
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT cluster) FROM import_titles WHERE user_id = ? AND state = 'review'`, userID).Scan(&clusters); err != nil {
		return nil, 0, fmt.Errorf("store: count open titles: %w", err)
	}
	titles, err = s.importTitles(ctx, `JOIN (SELECT o.cluster AS cluster, COUNT(r.id) AS lines FROM import_titles o JOIN import_rows r ON r.import_title_id = o.id
            WHERE o.user_id = ?1 AND o.state = 'review' GROUP BY o.cluster ORDER BY lines DESC, o.cluster LIMIT ?2 OFFSET ?3) c ON c.cluster = m.cluster
        WHERE m.user_id = ?1 AND m.state = 'review' ORDER BY c.lines DESC, m.cluster, m.name`, userID, limit, offset)
	return titles, clusters, err
}

// MatchCounts says how many names are in which state and how many lines they
// stand for.
type MatchCounts struct {
	Titles map[domain.MatchState]int
	Lines  map[domain.MatchState]int
	// Unknown counts lines of known series whose episode was not found.
	Unknown int
}

// CountMatches sums up all imported names of one person.
func (s *Store) CountMatches(ctx context.Context, userID int64) (MatchCounts, error) {
	c := MatchCounts{Titles: map[domain.MatchState]int{}, Lines: map[domain.MatchState]int{}}
	rows, err := s.db.QueryContext(ctx, `SELECT m.state, COUNT(DISTINCT m.id), COUNT(r.id), COALESCE(SUM(m.state = 'matched' AND t.kind = 'series' AND r.found_number IS NULL), 0)
        FROM import_titles m JOIN import_rows r ON r.import_title_id = m.id LEFT JOIN titles t ON t.id = m.title_id WHERE m.user_id = ? GROUP BY m.state`, userID)
	if err != nil {
		return c, fmt.Errorf("store: count imported titles: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var state domain.MatchState
		var titles, lines, unknown int
		if err := rows.Scan(&state, &titles, &lines, &unknown); err != nil {
			return c, fmt.Errorf("store: count imported titles: %w", err)
		}
		c.Titles[state], c.Lines[state] = titles, lines
		c.Unknown += unknown
	}
	return c, rows.Err()
}

// ImportRows returns the lines with one name.
func (s *Store) ImportRows(ctx context.Context, userID, importTitleID int64) ([]ImportRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, raw_title, watched_on, season, episode, number FROM import_rows
        WHERE user_id = ? AND import_title_id = ? ORDER BY watched_on DESC, id`, userID, importTitleID)
	if err != nil {
		return nil, fmt.Errorf("store: read imported lines: %w", err)
	}
	defer rows.Close()
	var out []ImportRow
	for rows.Next() {
		var r ImportRow
		if err := rows.Scan(&r.ID, &r.Title, &r.Date, &r.Season, &r.Episode, &r.Number); err != nil {
			return nil, fmt.Errorf("store: read imported lines: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// EpisodeRef names an episode. Number is 0 while only the season is known.
type EpisodeRef struct{ Season, Number int }

// Match is what a name was found to stand for.
type Match struct {
	State      domain.MatchState
	Title      media.Title // for MatchFound
	Confidence float64
	Candidates []Candidate
	Episodes   map[int64]EpisodeRef // by line, for series
}

// SaveMatch stores the result of a search unless the person deleted the name or
// decided about it in the meantime.
func (s *Store) SaveMatch(ctx context.Context, userID, id int64, m Match) error {
	candidates, err := json.Marshal(append([]Candidate{}, m.Candidates...))
	if err != nil {
		return err
	}
	return s.tx(ctx, func(q querier) error {
		var state domain.MatchState
		var titleID sql.NullInt64
		err := q.QueryRowContext(ctx, `SELECT state, title_id FROM import_titles WHERE id = ? AND user_id = ?`, id, userID).Scan(&state, &titleID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("store: find imported title: %w", err)
		}
		if state != domain.MatchNew && state != domain.MatchFound {
			return nil
		}
		var target any
		if m.State == domain.MatchFound {
			found, err := ensureTitle(ctx, q, m.Title)
			if err != nil {
				return err
			}
			if state == domain.MatchFound && titleID.Int64 != found {
				return nil // the person chose something else
			}
			target = found
		}
		if state == domain.MatchNew {
			if _, err := q.ExecContext(ctx, `UPDATE import_titles SET state = ?, title_id = ?, confidence = ?, candidates = ?, episodes = 0 WHERE id = ?`,
				m.State, target, m.Confidence, string(candidates), id); err != nil {
				return fmt.Errorf("store: save match: %w", err)
			}
		} else if _, err := q.ExecContext(ctx, `UPDATE import_titles SET episodes = 0 WHERE id = ?`, id); err != nil {
			return fmt.Errorf("store: save match: %w", err)
		}
		for row, e := range m.Episodes {
			var season, number any
			if e.Season > 0 || e.Number > 0 {
				season = e.Season
			}
			if e.Number > 0 {
				number = e.Number
			}
			if _, err := q.ExecContext(ctx, `UPDATE import_rows SET found_season = ?, found_number = ? WHERE id = ? AND import_title_id = ?`, season, number, row, id); err != nil {
				return fmt.Errorf("store: save episode of line: %w", err)
			}
		}
		return syncEvents(ctx, q, userID, id)
	})
}

// DecideTitles records what the person says some names stand for. Without a
// title they are ignored. It returns how many names were changed.
func (s *Store) DecideTitles(ctx context.Context, userID int64, ids []int64, title *media.Title) (int, error) {
	changed := 0
	err := s.tx(ctx, func(q querier) error {
		var target any
		state := domain.MatchIgnored
		if title != nil {
			id, err := ensureTitle(ctx, q, *title)
			if err != nil {
				return err
			}
			target, state = id, domain.MatchFound
		}
		for _, id := range ids {
			res, err := q.ExecContext(ctx, `UPDATE import_titles SET state = ?, title_id = ?, confidence = 1, decided = 1, episodes = ? WHERE id = ? AND user_id = ? AND state <> 'new'`,
				state, target, title != nil && title.Kind == media.MediaSeries, id, userID)
			if err != nil {
				return fmt.Errorf("store: save decision: %w", err)
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n == 0 {
				continue
			}
			changed++
			if _, err := q.ExecContext(ctx, `UPDATE import_rows SET found_season = NULL, found_number = NULL WHERE import_title_id = ?`, id); err != nil {
				return fmt.Errorf("store: forget episodes: %w", err)
			}
			if err := syncEvents(ctx, q, userID, id); err != nil {
				return err
			}
		}
		return nil
	})
	return changed, err
}

// syncEvents rebuilds the events that follow from the lines with one name, or
// from all lines if id is 0. Only accepted imports count.
func syncEvents(ctx context.Context, q querier, userID, id int64) error {
	if _, err := q.ExecContext(ctx, `DELETE FROM watch_events WHERE user_id = ?1 AND row_id IS NOT NULL
        AND (?2 = 0 OR row_id IN (SELECT id FROM import_rows WHERE import_title_id = ?2))`, userID, id); err != nil {
		return fmt.Errorf("store: replace events: %w", err)
	}
	if _, err := q.ExecContext(ctx, `INSERT INTO watch_events(user_id, title_id, season, number, watched_on, source, row_id)
        SELECT r.user_id, m.title_id, CASE t.kind WHEN 'movie' THEN 0 ELSE r.found_season END, CASE t.kind WHEN 'movie' THEN 0 ELSE r.found_number END,
            r.watched_on, m.source, r.id
        FROM import_rows r JOIN import_titles m ON m.id = r.import_title_id JOIN titles t ON t.id = m.title_id JOIN imports i ON i.id = r.import_id
        WHERE r.user_id = ?1 AND i.state = 'done' AND m.state = 'matched' AND (?2 = 0 OR m.id = ?2)
        ON CONFLICT DO NOTHING`, userID, id); err != nil {
		return fmt.Errorf("store: save events: %w", err)
	}
	return nil
}

// FinishMatching makes an import ready once nothing is left to look up.
func (s *Store) FinishMatching(ctx context.Context, userID int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE imports SET state = 'ready' WHERE user_id = ?1 AND state = 'matching'
        AND NOT EXISTS (SELECT 1 FROM import_titles WHERE user_id = ?1 AND (state = 'new' OR episodes = 1))`, userID)
	if err != nil {
		return fmt.Errorf("store: finish import: %w", err)
	}
	return nil
}

// ApplyImport accepts the open import and queues what follows.
func (s *Store) ApplyImport(ctx context.Context, userID int64, follow domain.Task) error {
	return s.tx(ctx, func(q querier) error {
		res, err := q.ExecContext(ctx, `UPDATE imports SET state = 'done', applied_at = ? WHERE user_id = ? AND state = 'ready'`, stamp(time.Now()), userID)
		if err != nil {
			return fmt.Errorf("store: accept import: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return errors.Join(domain.ErrNotFound, err)
		}
		if err := syncEvents(ctx, q, userID, 0); err != nil {
			return err
		}
		_, err = enqueueTask(ctx, q, follow)
		return err
	})
}

// DiscardImport removes the open import with everything only it brought.
func (s *Store) DiscardImport(ctx context.Context, userID int64) error {
	return s.tx(ctx, func(q querier) error {
		before, err := historyTitles(ctx, q, userID)
		if err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `DELETE FROM imports WHERE user_id = ? AND state <> 'done'`, userID); err != nil {
			return fmt.Errorf("store: discard import: %w", err)
		}
		if _, err := q.ExecContext(ctx, `DELETE FROM import_titles WHERE user_id = ? AND id NOT IN (SELECT import_title_id FROM import_rows)`, userID); err != nil {
			return fmt.Errorf("store: discard import: %w", err)
		}
		return dropUnusedTitles(ctx, q, before)
	})
}

func historyTitles(ctx context.Context, q querier, userID int64) (string, error) {
	var ids string
	err := q.QueryRowContext(ctx, `SELECT json_group_array(id) FROM (SELECT title_id AS id FROM watch_events WHERE user_id = ?1
        UNION SELECT title_id FROM import_titles WHERE user_id = ?1 AND title_id IS NOT NULL)`, userID).Scan(&ids)
	if err != nil {
		return "", fmt.Errorf("store: read history: %w", err)
	}
	return ids, nil
}

// dropUnusedTitles deletes those of the given titles that nothing else refers to.
// They would show that somebody had watched them.
func dropUnusedTitles(ctx context.Context, q querier, ids string) error {
	_, err := q.ExecContext(ctx, `DELETE FROM titles AS t WHERE t.id IN (SELECT value FROM json_each(?2)) AND t.viewed_at IS NULL AND t.used_at IS NULL
        AND NOT `+maintained+` AND NOT EXISTS (SELECT 1 FROM collection_parts p WHERE p.title_id = t.id)`, stamp(time.Now().Add(time.Hour)), ids)
	if err != nil {
		return fmt.Errorf("store: drop unused titles: %w", err)
	}
	return nil
}

// Seen is a title in the history of one person.
type Seen struct {
	Title media.Title
	Times int    // events
	Units int    // different episodes, at least 1
	Last  string // ISO 8601, may be empty
}

const seenColumns = `COUNT(*), COUNT(DISTINCT CASE WHEN e.number IS NULL THEN 'row' || e.id ELSE COALESCE(e.season, 0) || 'x' || e.number END), MAX(e.watched_on), `

func (s *Store) seen(ctx context.Context, tail string, args ...any) ([]Seen, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+seenColumns+titleColumns+titleFrom+` JOIN watch_events e ON e.title_id = t.id `+tail, args...)
	if err != nil {
		return nil, fmt.Errorf("store: read history: %w", err)
	}
	defer rows.Close()
	var out []Seen
	for rows.Next() {
		var v Seen
		if v.Title, err = scanTitle(prefixedRow{rows, []any{&v.Times, &v.Units, &v.Last}}); err != nil {
			return nil, fmt.Errorf("store: read history: %w", err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// History returns everything one person has watched, last watched first.
func (s *Store) History(ctx context.Context, userID int64) ([]Seen, error) {
	return s.seen(ctx, `WHERE e.user_id = ? GROUP BY t.id ORDER BY MAX(e.watched_on) DESC, t.name`, userID)
}

// HistoryPage returns a part of the history.
func (s *Store) HistoryPage(ctx context.Context, userID int64, kind, query string, limit, offset int) (seen []Seen, total int, err error) {
	like := "%" + escapeLike(query) + "%"
	const where = `WHERE e.user_id = ?1 AND (?2 = '' OR t.kind = ?2) AND t.name LIKE ?3 ESCAPE '\'`
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT t.id) FROM watch_events e JOIN titles t ON t.id = e.title_id `+where, userID, kind, like).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store: count history: %w", err)
	}
	seen, err = s.seen(ctx, where+` GROUP BY t.id ORDER BY MAX(e.watched_on) DESC, t.name LIMIT ?4 OFFSET ?5`, userID, kind, like, limit, offset)
	return seen, total, err
}

// SeenKeys returns the keys of all titles in the history of one person.
func (s *Store) SeenKeys(ctx context.Context, userID int64) (map[string]bool, error) {
	return s.titleKeys(ctx, `SELECT DISTINCT t.kind, t.tmdb_id FROM watch_events e JOIN titles t ON t.id = e.title_id WHERE e.user_id = ?`, userID)
}

func (s *Store) titleKeys(ctx context.Context, query string, args ...any) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: read titles of a person: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var kind string
		var id int64
		if err := rows.Scan(&kind, &id); err != nil {
			return nil, fmt.Errorf("store: read titles of a person: %w", err)
		}
		out[media.Key(kind, id)] = true
	}
	return out, rows.Err()
}

// WatchEvent is one viewing.
type WatchEvent struct {
	Kind   string
	TMDBID int64
	Name   string
	Season int
	Number int
	Known  bool // season and number are certain
	Date   string
	Source string
}

// WatchEvents returns single viewings of one person, newest first. With a title
// ID only those of that title.
func (s *Store) WatchEvents(ctx context.Context, userID int64, kind string, tmdbID int64) ([]WatchEvent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT t.kind, t.tmdb_id, t.name, COALESCE(e.season, 0), COALESCE(e.number, 0), e.number IS NOT NULL, e.watched_on, e.source
        FROM watch_events e JOIN titles t ON t.id = e.title_id WHERE e.user_id = ?1 AND (?3 = 0 OR (t.kind = ?2 AND t.tmdb_id = ?3))
        ORDER BY e.watched_on DESC, t.name, e.season DESC, e.number DESC`, userID, kind, tmdbID)
	if err != nil {
		return nil, fmt.Errorf("store: read history: %w", err)
	}
	defer rows.Close()
	var out []WatchEvent
	for rows.Next() {
		var e WatchEvent
		if err := rows.Scan(&e.Kind, &e.TMDBID, &e.Name, &e.Season, &e.Number, &e.Known, &e.Date, &e.Source); err != nil {
			return nil, fmt.Errorf("store: read history: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// DeleteHistory removes everything known about what one person has watched and
// what was derived from it. Own decisions, ratings and wishes stay.
func (s *Store) DeleteHistory(ctx context.Context, userID int64) error {
	return s.tx(ctx, func(q querier) error {
		before, err := historyTitles(ctx, q, userID)
		if err != nil {
			return err
		}
		for _, statement := range []string{
			`DELETE FROM watch_events WHERE user_id = ?`,
			`DELETE FROM imports WHERE user_id = ?`, // with their lines
			`DELETE FROM import_titles WHERE user_id = ?`,
			`DELETE FROM user_suggestions WHERE user_id = ?`,
			`DELETE FROM user_titles WHERE user_id = ? AND source = 'history'`,
			`UPDATE media_server_users SET synced_at = NULL WHERE user_id = ?`,
			`DELETE FROM user_settings WHERE user_id = ? AND (key LIKE 'suggestions.%' OR key LIKE '` + removedPrefix + `%')`,
		} {
			if _, err := q.ExecContext(ctx, statement, userID); err != nil {
				return fmt.Errorf("store: delete history: %w", err)
			}
		}
		// Otherwise the media server would bring its part back.
		if err := setUserSetting(ctx, q, userID, SettingJellyfin, Off); err != nil {
			return err
		}
		// Work that is still running must not store results of what is gone.
		if err := setUserSetting(ctx, q, userID, settingEpoch, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
		return dropUnusedTitles(ctx, q, before)
	})
}

// HistoryEpoch changes whenever one person deletes the history.
func (s *Store) HistoryEpoch(ctx context.Context, userID int64) (string, error) {
	return s.UserSetting(ctx, userID, settingEpoch)
}

// Off is the value of personal settings that are on by default.
const Off = "off"

// Keys of personal settings.
const (
	SettingJellyfin  = "history.jellyfin"  // Off stops reading what was watched there
	SettingStatuses  = "history.statuses"  // Off keeps the history out of the own list
	SettingAIConsent = "ai.consent"        // the service titles may be sent to
	SettingRulesAt   = "suggestions.rules" // when they were last built
	SettingAIAt      = "suggestions.ai"
	SettingAIProblem = "suggestions.problem" // why the last request to a model failed
	settingEpoch     = "history.epoch"
	// removedPrefix marks titles taken off the own list, by title row.
	removedPrefix = "removed:"
)

// UserSetting returns a personal setting, empty if it is not set.
func (s *Store) UserSetting(ctx context.Context, userID int64, key string) (string, error) {
	return userSetting(ctx, s.db, userID, key)
}

func userSetting(ctx context.Context, q querier, userID int64, key string) (string, error) {
	var value string
	err := q.QueryRowContext(ctx, `SELECT value FROM user_settings WHERE user_id = ? AND key = ?`, userID, key).Scan(&value)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("store: read personal setting: %w", err)
	}
	return value, nil
}

// SetUserSetting stores a personal setting; an empty value removes it.
func (s *Store) SetUserSetting(ctx context.Context, userID int64, key, value string) error {
	return setUserSetting(ctx, s.db, userID, key, value)
}

func setUserSetting(ctx context.Context, q querier, userID int64, key, value string) error {
	var err error
	if value == "" {
		_, err = q.ExecContext(ctx, `DELETE FROM user_settings WHERE user_id = ? AND key = ?`, userID, key)
	} else {
		_, err = q.ExecContext(ctx, `INSERT INTO user_settings(user_id, key, value) VALUES(?, ?, ?) ON CONFLICT(user_id, key) DO UPDATE SET value = excluded.value`, userID, key, value)
	}
	if err != nil {
		return fmt.Errorf("store: save personal setting: %w", err)
	}
	return nil
}

// IncompleteTitles returns titles in the history of one person whose details
// were never loaded.
func (s *Store) IncompleteTitles(ctx context.Context, userID int64) ([]media.Title, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+titleColumns+titleFrom+`WHERE t.fetched_at IS NULL AND t.id IN (SELECT title_id FROM watch_events WHERE user_id = ?) ORDER BY t.id`, userID)
	if err != nil {
		return nil, fmt.Errorf("store: read history: %w", err)
	}
	defer rows.Close()
	var out []media.Title
	for rows.Next() {
		t, err := scanTitle(rows)
		if err != nil {
			return nil, fmt.Errorf("store: read history: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// NamelessTitles returns titles in the imports of one person of which only the number is known.
func (s *Store) NamelessTitles(ctx context.Context, userID int64) ([]media.Title, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+titleColumns+titleFrom+`WHERE t.fetched_at IS NULL AND t.name = 'TMDB ' || t.tmdb_id AND t.id IN (SELECT title_id FROM import_titles WHERE user_id = ?) ORDER BY t.id`, userID)
	if err != nil {
		return nil, fmt.Errorf("store: read imported titles: %w", err)
	}
	defer rows.Close()
	var out []media.Title
	for rows.Next() {
		t, err := scanTitle(rows)
		if err != nil {
			return nil, fmt.Errorf("store: read imported titles: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Progress compares what one person has watched with what there is.
type Progress struct {
	TitleID  int64
	Kind     string
	Units    int
	Last     string
	Released int // episodes until today, without specials; 0 if unknown
	Status   domain.WatchStatus
	Manual   bool
	Changed  time.Time
	Removed  string // day the person took it off the list
}

// WatchProgress returns the progress of all titles in a history.
func (s *Store) WatchProgress(ctx context.Context, userID int64) ([]Progress, error) {
	rows, err := s.db.QueryContext(ctx, `
        WITH mine AS (
            SELECT e.title_id AS id, MAX(e.watched_on) AS last,
                COUNT(DISTINCT CASE WHEN e.number IS NULL THEN 'row' || e.id ELSE COALESCE(e.season, 0) || 'x' || e.number END) AS units
            FROM watch_events e WHERE e.user_id = ?1 AND (e.season IS NULL OR e.season > 0 OR e.number = 0) GROUP BY e.title_id
        )
        SELECT t.id, t.kind, mine.units, mine.last, COALESCE(u.status, ''), COALESCE(u.source, '') = 'manual', u.updated_at,
            COALESCE((SELECT value FROM user_settings WHERE user_id = ?1 AND key = '`+removedPrefix+`' || t.id), ''),
            CASE WHEN t.fetched_at IS NULL THEN 0 ELSE COALESCE((SELECT SUM(CASE
                WHEN t.next_episode IS NULL OR s.number < json_extract(t.next_episode, '$.season') THEN s.episode_count
                WHEN s.number = json_extract(t.next_episode, '$.season') THEN json_extract(t.next_episode, '$.number') - 1
                ELSE 0 END) FROM seasons s WHERE s.title_id = t.id AND s.number > 0), 0) END
        FROM mine JOIN titles t ON t.id = mine.id LEFT JOIN user_titles u ON u.title_id = t.id AND u.user_id = ?1`, userID)
	if err != nil {
		return nil, fmt.Errorf("store: compare history: %w", err)
	}
	defer rows.Close()
	var out []Progress
	for rows.Next() {
		var p Progress
		var changed sql.NullString
		if err := rows.Scan(&p.TitleID, &p.Kind, &p.Units, &p.Last, &p.Status, &p.Manual, &changed, &p.Removed, &p.Released); err != nil {
			return nil, fmt.Errorf("store: compare history: %w", err)
		}
		p.Changed = parseStamp(changed)
		out = append(out, p)
	}
	return out, rows.Err()
}

// SaveDerived stores statuses that follow from the history, by title row, and
// removes derived ones whose title is no longer in it. replace names manual
// decisions the history has moved on from.
func (s *Store) SaveDerived(ctx context.Context, userID int64, statuses map[int64]domain.WatchStatus, replace map[int64]bool) error {
	return s.tx(ctx, func(q querier) error {
		if _, err := q.ExecContext(ctx, `DELETE FROM user_titles WHERE user_id = ?1 AND source = 'history'
            AND NOT EXISTS (SELECT 1 FROM watch_events e WHERE e.user_id = ?1 AND e.title_id = user_titles.title_id)`, userID); err != nil {
			return fmt.Errorf("store: update own list: %w", err)
		}
		var count int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM user_titles WHERE user_id = ?`, userID).Scan(&count); err != nil {
			return fmt.Errorf("store: count list: %w", err)
		}
		now := stamp(time.Now())
		for id, status := range statuses {
			// The history can be gone since it was read.
			res, err := q.ExecContext(ctx, `INSERT INTO user_titles(user_id, title_id, status, source, updated_at)
                SELECT ?1, ?2, ?3, ?4, ?5 WHERE EXISTS (SELECT 1 FROM watch_events WHERE user_id = ?1 AND title_id = ?2)
                    AND (?7 < ?8 OR EXISTS (SELECT 1 FROM user_titles WHERE user_id = ?1 AND title_id = ?2))
                ON CONFLICT(user_id, title_id) DO UPDATE SET status = excluded.status, source = excluded.source, updated_at = excluded.updated_at
                WHERE status <> excluded.status AND (source <> 'manual' OR ?6)`,
				userID, id, status, statusHistory, now, replace[id], count, MaxUserTitles)
			if err != nil {
				return fmt.Errorf("store: update own list: %w", err)
			}
			if n, err := res.RowsAffected(); err == nil {
				count += int(n)
			}
		}
		return nil
	})
}
