package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

// HiddenGap is something missing nobody wants to hear about.
type HiddenGap struct {
	ID      int64
	Kind    string // media.MediaMovie, media.MediaSeries or media.KindCollection
	TMDBID  int64
	Season  int // media.AllOf for the whole title
	Episode int // media.AllOf for the whole season
	PartID  int64

	Name     string // of the title
	PartName string // of the episode
	PartDate string
	Reason   string
	UserID   int64
	At       time.Time

	// Gone is set if TMDB does not have the episode any more. It hides nothing then: what has
	// its number now is something else.
	Gone bool
}

// HiddenGaps returns what is hidden, with the numbers seasons and episodes have at present.
func (s *Store) HiddenGaps(ctx context.Context) ([]HiddenGap, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, kind, tmdb_id, season, episode, part_id, name, part_name, part_date, reason, COALESCE(user_id, 0), created_at FROM hidden_gaps ORDER BY name COLLATE NOCASE, tmdb_id, season, episode, id`)
	if err != nil {
		return nil, fmt.Errorf("store: read hidden gaps: %w", err)
	}
	defer rows.Close()
	var out []HiddenGap
	numbered := false
	for rows.Next() {
		var v HiddenGap
		var at sql.NullString
		if err := rows.Scan(&v.ID, &v.Kind, &v.TMDBID, &v.Season, &v.Episode, &v.PartID, &v.Name, &v.PartName, &v.PartDate, &v.Reason, &v.UserID, &at); err != nil {
			return nil, fmt.Errorf("store: read hidden gaps: %w", err)
		}
		v.At = parseStamp(at)
		numbered = numbered || v.Season != media.AllOf
		out = append(out, v)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("store: read hidden gaps: %w", err)
	}
	if !numbered {
		return out, nil
	}
	now, err := s.numbers(ctx)
	if err != nil {
		return nil, err
	}
	for i := range out {
		now.follow(&out[i])
	}
	return out, nil
}

type place struct {
	series          int64
	season, episode int
}

// known is one season or episode as TMDB describes it at present.
type known struct {
	id         int64
	name, date string
}

// numbering is what is stored about the series something is hidden of.
type numbering struct {
	at     map[place]known
	places map[int64]place // by the number of the season or episode at TMDB
	loaded map[place]bool  // seasons whose episodes are known
}

func (s *Store) numbers(ctx context.Context) (numbering, error) {
	n := numbering{at: map[place]known{}, places: map[int64]place{}, loaded: map[place]bool{}}
	rows, err := s.db.QueryContext(ctx, `SELECT t.tmdb_id, s.number, s.tmdb_id, s.name, COALESCE(e.number, -1), COALESCE(e.tmdb_id, 0), COALESCE(e.name, ''), COALESCE(e.air_date, '')
        FROM titles t JOIN seasons s ON s.title_id = t.id LEFT JOIN episodes e ON e.season_id = s.id
        WHERE t.kind = 'series' AND t.tmdb_id IN (SELECT tmdb_id FROM hidden_gaps WHERE kind = 'series' AND season >= 0)`)
	if err != nil {
		return n, fmt.Errorf("store: read numbers: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		season, episode := place{episode: media.AllOf}, place{}
		var sn, ep known
		if err := rows.Scan(&season.series, &season.season, &sn.id, &sn.name, &episode.episode, &ep.id, &ep.name, &ep.date); err != nil {
			return n, fmt.Errorf("store: read numbers: %w", err)
		}
		n.at[season] = sn
		if sn.id > 0 {
			n.places[-sn.id] = season // seasons and episodes have numbers of their own
		}
		if episode.episode == media.AllOf {
			continue
		}
		n.loaded[season] = true
		episode.series, episode.season = season.series, season.season
		n.at[episode] = ep
		if ep.id > 0 {
			n.places[ep.id] = episode
		}
	}
	return n, rows.Err()
}

// follow gives a hidden season or episode the numbers it has now.
func (n numbering) follow(v *HiddenGap) {
	if v.Season == media.AllOf || v.PartID == 0 {
		return
	}
	id := v.PartID
	if v.Episode == media.AllOf {
		id = -id
	}
	if at, ok := n.places[id]; ok && at.series == v.TMDBID {
		v.Season, v.Episode = at.season, at.episode
		return
	}
	if v.Episode == media.AllOf || !n.loaded[place{v.TMDBID, v.Season, media.AllOf}] {
		return // nothing better is known than the number it had
	}
	// TMDB sometimes replaces an episode by one that is the same.
	other, ok := n.at[place{v.TMDBID, v.Season, v.Episode}]
	same := ok && ((v.PartDate != "" && v.PartDate == other.date && n.alone(v)) || (!unnamed(v.PartName) && strings.EqualFold(v.PartName, other.name)))
	v.Gone = !same
}

// unnamed reports whether an episode has no name of its own, such as "Episode 2".
func unnamed(name string) bool {
	words := strings.FieldsFunc(name, func(r rune) bool { return !unicode.IsLetter(r) })
	return len(words) == 0 || (len(words) == 1 && strings.ContainsFunc(name, unicode.IsDigit))
}

// alone reports whether no other episode of the season came out on the day the hidden one did.
func (n numbering) alone(v *HiddenGap) bool {
	same := 0
	for at, ep := range n.at {
		if at.series == v.TMDBID && at.season == v.Season && at.episode != media.AllOf && ep.date == v.PartDate {
			same++
		}
	}
	return same == 1
}

// HideGaps stores what nobody wants to hear about any more, and drops what was found for it
// without anybody asking.
func (s *Store) HideGaps(ctx context.Context, list []HiddenGap) error {
	return s.tx(ctx, func(q querier) error {
		for _, v := range list {
			if v.Kind == media.MediaSeries && v.Season != media.AllOf {
				// A day on which several episodes came out says nothing about which one it is.
				err := q.QueryRowContext(ctx, `SELECT CASE WHEN ?3 = -1 THEN s.tmdb_id ELSE COALESCE(e.tmdb_id, 0) END, COALESCE(e.name, ''),
                        CASE WHEN (SELECT COUNT(*) FROM episodes o WHERE o.season_id = s.id AND o.air_date = e.air_date) = 1 THEN e.air_date ELSE '' END
                    FROM titles t JOIN seasons s ON s.title_id = t.id AND s.number = ?2 LEFT JOIN episodes e ON e.season_id = s.id AND e.number = ?3 WHERE t.kind = 'series' AND t.tmdb_id = ?1`,
					v.TMDBID, v.Season, v.Episode).Scan(&v.PartID, &v.PartName, &v.PartDate)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return fmt.Errorf("store: find episode: %w", err)
				}
			}
			if _, err := q.ExecContext(ctx, `INSERT INTO hidden_gaps(kind, tmdb_id, season, episode, part_id, name, part_name, part_date, reason, user_id, created_at) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
                ON CONFLICT DO UPDATE SET reason = excluded.reason, user_id = excluded.user_id, created_at = excluded.created_at`,
				v.Kind, v.TMDBID, v.Season, v.Episode, v.PartID, v.Name, v.PartName, v.PartDate, v.Reason, nullID(v.UserID), stamp(time.Now())); err != nil {
				return fmt.Errorf("store: hide gap: %w", err)
			}
			if v.Kind == media.KindCollection {
				continue
			}
			if _, err := q.ExecContext(ctx, `DELETE FROM searches WHERE origin = 'gap' AND title_id = (SELECT id FROM titles WHERE kind = ?1 AND tmdb_id = ?2) AND (?3 = -1 OR (season = ?3 AND (?4 = -1 OR episode = ?4)))`,
				v.Kind, v.TMDBID, v.Season, v.Episode); err != nil {
				return fmt.Errorf("store: drop searches: %w", err)
			}
		}
		return nil
	})
}

// ShowGaps lets hidden gaps count again. It reports how many there were.
func (s *Store) ShowGaps(ctx context.Context, ids []int64) (int64, error) {
	list, err := json.Marshal(append([]int64{}, ids...))
	if err != nil {
		return 0, err
	}
	hidden, err := s.HiddenGaps(ctx)
	if err != nil {
		return 0, err
	}
	var n int64
	err = s.tx(ctx, func(q querier) error {
		// It is looked for soon again, however long the pause was. The question counts for its day.
		for _, v := range hidden {
			if !slices.Contains(ids, v.ID) {
				continue
			}
			if _, err := q.ExecContext(ctx, `UPDATE gap_searches SET tries = 0, done_at = NULL WHERE (kind = ?1 AND tmdb_id = ?2 AND (?3 = -1 OR season = ?3))
                OR (?1 = 'collection' AND kind = 'movie' AND tmdb_id IN (SELECT t.tmdb_id FROM titles t JOIN collection_parts p ON p.title_id = t.id WHERE p.collection_id = ?2))`, v.Kind, v.TMDBID, v.Season); err != nil {
				return fmt.Errorf("store: show gaps: %w", err)
			}
		}
		res, err := q.ExecContext(ctx, `DELETE FROM hidden_gaps WHERE id IN (SELECT value FROM json_each(?))`, string(list))
		if err != nil {
			return fmt.Errorf("store: show gaps: %w", err)
		}
		n, err = res.RowsAffected()
		return err
	})
	return n, err
}

// ApprovedScopes returns what approved wishes ask for: title keys with a season, or 0 for all.
func (s *Store) ApprovedScopes(ctx context.Context) (map[string][]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT t.kind, t.tmdb_id, w.season FROM wishes w JOIN titles t ON t.id = w.title_id WHERE w.state = 'approved'`)
	if err != nil {
		return nil, fmt.Errorf("store: read approved wishes: %w", err)
	}
	defer rows.Close()
	out := map[string][]int{}
	for rows.Next() {
		var kind string
		var id int64
		var season int
		if err := rows.Scan(&kind, &id, &season); err != nil {
			return nil, fmt.Errorf("store: read approved wishes: %w", err)
		}
		out[media.Key(kind, id)] = append(out[media.Key(kind, id)], season)
	}
	return out, rows.Err()
}

// GapSearch says when a movie or season with gaps was looked for.
type GapSearch struct {
	Kind   string
	TMDBID int64
	Season int

	AskedAt   time.Time
	DoneAt    time.Time // of the last answer
	Tries     int       // without anything new since
	Asks      int       // all questions so far
	Ahead     int       // how many in a row, up to the last one, were not for older gaps
	Dismissed []string  // names of releases, see ReleaseKey
}

// Open reports whether the last question has no answer.
func (v GapSearch) Open() bool { return v.DoneAt.Before(v.AskedAt) }

// ReleaseKey is what makes two offers the same release, wherever they come from.
func ReleaseKey(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

// GapSearches returns everything that was looked for.
func (s *Store) GapSearches(ctx context.Context) ([]GapSearch, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT kind, tmdb_id, season, asked_at, done_at, tries, asks, ahead, dismissed FROM gap_searches ORDER BY kind, tmdb_id, season`)
	if err != nil {
		return nil, fmt.Errorf("store: read searches for gaps: %w", err)
	}
	defer rows.Close()
	var out []GapSearch
	for rows.Next() {
		var v GapSearch
		var asked, done sql.NullString
		var dismissed []byte
		if err := rows.Scan(&v.Kind, &v.TMDBID, &v.Season, &asked, &done, &v.Tries, &v.Asks, &v.Ahead, &dismissed); err != nil {
			return nil, fmt.Errorf("store: read searches for gaps: %w", err)
		}
		if err := json.Unmarshal(dismissed, &v.Dismissed); err != nil {
			return nil, fmt.Errorf("store: read searches for gaps: %w", err)
		}
		v.AskedAt, v.DoneAt = parseStamp(asked), parseStamp(done)
		out = append(out, v)
	}
	return out, rows.Err()
}

// GapAsked notes that indexers are asked now. It counts even if the answer gets lost.
func (s *Store) GapAsked(ctx context.Context, kind string, id int64, season, ahead int, at time.Time) error {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO gap_searches(kind, tmdb_id, season, asked_at, asks, ahead) VALUES(?, ?, ?, ?, 1, ?)
        ON CONFLICT(kind, tmdb_id, season) DO UPDATE SET asked_at = excluded.asked_at, asks = asks + 1, ahead = excluded.ahead`, kind, id, season, stamp(at), ahead); err != nil {
		return fmt.Errorf("store: save search for a gap: %w", err)
	}
	return nil
}

// FoundGap is what was found for a part of a title.
type FoundGap struct {
	Search
	Hits []Hit
}

// GapDone stores the answer. What was found before for the same episodes is replaced, so that
// nobody has to decide twice. whole is set if it was asked for a movie or a whole season.
func (s *Store) GapDone(ctx context.Context, v GapSearch, episodes []int, whole bool, found []FoundGap) error {
	parts, err := json.Marshal(append([]int{}, episodes...))
	if err != nil {
		return err
	}
	return s.tx(ctx, func(q querier) error {
		if _, err := q.ExecContext(ctx, `UPDATE gap_searches SET done_at = ?, tries = ? WHERE kind = ? AND tmdb_id = ? AND season = ?`, stamp(v.DoneAt), v.Tries, v.Kind, v.TMDBID, v.Season); err != nil {
			return fmt.Errorf("store: save search for a gap: %w", err)
		}
		if _, err := q.ExecContext(ctx, `DELETE FROM searches WHERE origin = 'gap' AND title_id = (SELECT id FROM titles WHERE kind = ? AND tmdb_id = ?) AND season = ? AND ((? AND episode = 0) OR episode IN (SELECT value FROM json_each(?)))`,
			v.Kind, v.TMDBID, v.Season, whole, string(parts)); err != nil {
			return fmt.Errorf("store: replace searches: %w", err)
		}
		for _, f := range found {
			titleID, err := ensureTitle(ctx, q, f.Title)
			if err != nil {
				return err
			}
			names, err := json.Marshal(append([]string{}, f.Names...))
			if err != nil {
				return err
			}
			asked, err := json.Marshal(append([]string{}, f.Asked...))
			if err != nil {
				return err
			}
			report, err := json.Marshal(append([]SearchStep{}, f.Report...))
			if err != nil {
				return err
			}
			res, err := q.ExecContext(ctx, `INSERT INTO searches(title_id, season, episode, purpose, origin, state, names, asked, report, created_at, finished_at) VALUES(?, ?, ?, 'missing', 'gap', 'done', ?, ?, ?, ?, ?)`,
				titleID, f.Scope.Season, f.Scope.Episode, string(names), string(asked), string(report), stamp(v.DoneAt), stamp(v.DoneAt))
			if err != nil {
				return fmt.Errorf("store: save search: %w", err)
			}
			id, err := res.LastInsertId()
			if err != nil {
				return err
			}
			if err := saveHits(ctx, q, id, f.Hits); err != nil {
				return err
			}
		}
		return nil
	})
}

// DismissGap notes that nobody wants the releases a search for gaps has found. They are not
// shown again, only others are.
func (s *Store) DismissGap(ctx context.Context, id int64) error {
	return s.tx(ctx, func(q querier) error {
		var kind string
		var tmdbID int64
		var season int
		err := q.QueryRowContext(ctx, `SELECT t.kind, t.tmdb_id, q.season FROM searches q JOIN titles t ON t.id = q.title_id WHERE q.id = ? AND q.origin = 'gap'`, id).Scan(&kind, &tmdbID, &season)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("store: find search: %w", err)
		}
		rows, err := q.QueryContext(ctx, `SELECT name FROM releases WHERE search_id = ?1 UNION SELECT value FROM gap_searches, json_each(dismissed) WHERE kind = ?2 AND tmdb_id = ?3 AND season = ?4`, id, kind, tmdbID, season)
		if err != nil {
			return fmt.Errorf("store: read releases: %w", err)
		}
		defer rows.Close()
		names := map[string]bool{}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				return fmt.Errorf("store: read releases: %w", err)
			}
			names[ReleaseKey(name)] = true
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return fmt.Errorf("store: read releases: %w", err)
		}
		list := make([]string, 0, len(names))
		for name := range names {
			list = append(list, name)
		}
		raw, err := json.Marshal(list)
		if err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `INSERT INTO gap_searches(kind, tmdb_id, season, tries, dismissed) VALUES(?, ?, ?, 1, ?)
            ON CONFLICT(kind, tmdb_id, season) DO UPDATE SET dismissed = excluded.dismissed, tries = MAX(tries, 1)`, kind, tmdbID, season, string(raw)); err != nil {
			return fmt.Errorf("store: dismiss releases: %w", err)
		}
		if _, err := q.ExecContext(ctx, `DELETE FROM searches WHERE id = ?`, id); err != nil {
			return fmt.Errorf("store: drop search: %w", err)
		}
		return nil
	})
}

// DropGapSearches forgets results nobody needs any more.
func (s *Store) DropGapSearches(ctx context.Context, ids []int64) error {
	list, err := json.Marshal(append([]int64{}, ids...))
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM searches WHERE origin = 'gap' AND id IN (SELECT value FROM json_each(?))`, string(list)); err != nil {
		return fmt.Errorf("store: drop searches: %w", err)
	}
	return nil
}

// SearchesAsked returns the newest searches somebody or a wish has asked for.
func (s *Store) SearchesAsked(ctx context.Context, limit int) ([]Search, error) {
	return s.searches(ctx, `WHERE q.origin <> 'gap' ORDER BY q.id DESC LIMIT ?`, limit)
}

// FoundForGaps returns the results of the regular search for gaps, the newest first.
func (s *Store) FoundForGaps(ctx context.Context) ([]Search, error) {
	return s.searches(ctx, `WHERE q.origin = 'gap' ORDER BY q.id DESC`)
}
