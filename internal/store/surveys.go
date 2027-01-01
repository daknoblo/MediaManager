package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Surveyed is what is known about looking for other releases of a movie or season.
type Surveyed struct {
	Kind   string
	TMDBID int64
	Season int // 0 for movies

	AskedAt   time.Time
	DoneAt    time.Time // of the last answer
	Names     []string  // the title can have in releases
	Hits      []SurveyHit
	Dismissed []string // identities
}

// Open reports whether the last question has no answer.
func (v Surveyed) Open() bool { return v.DoneAt.Before(v.AskedAt) }

// SurveyHit is a release without anything that leads to it.
type SurveyHit struct {
	Identity  string    `json:"identity"`
	Name      string    `json:"name"`
	Indexer   string    `json:"indexer"`
	Size      int64     `json:"size"`
	ByID      bool      `json:"byId,omitempty"`
	ByTerm    bool      `json:"byTerm,omitempty"` // it only came up because of a term somebody has chosen
	Published time.Time `json:"published,omitzero"`
}

// Surveys returns everything that was asked for.
func (s *Store) Surveys(ctx context.Context) ([]Surveyed, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT kind, tmdb_id, season, asked_at, done_at, names, hits, dismissed FROM surveys ORDER BY kind, tmdb_id, season`)
	if err != nil {
		return nil, fmt.Errorf("store: read surveys: %w", err)
	}
	defer rows.Close()
	var out []Surveyed
	for rows.Next() {
		var v Surveyed
		var asked, done sql.NullString
		var names, hits, dismissed []byte
		if err := rows.Scan(&v.Kind, &v.TMDBID, &v.Season, &asked, &done, &names, &hits, &dismissed); err != nil {
			return nil, fmt.Errorf("store: read surveys: %w", err)
		}
		if err := errors.Join(json.Unmarshal(names, &v.Names), json.Unmarshal(hits, &v.Hits), json.Unmarshal(dismissed, &v.Dismissed)); err != nil {
			return nil, fmt.Errorf("store: read surveys: %w", err)
		}
		v.AskedAt, v.DoneAt = parseStamp(asked), parseStamp(done)
		out = append(out, v)
	}
	return out, rows.Err()
}

// SurveyAsked notes that indexers are asked now. It counts even if the answer gets lost.
func (s *Store) SurveyAsked(ctx context.Context, kind string, id int64, season int, at time.Time) error {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO surveys(kind, tmdb_id, season, asked_at, asks) VALUES(?, ?, ?, ?, 1)
        ON CONFLICT(kind, tmdb_id, season) DO UPDATE SET asked_at = excluded.asked_at, asks = asks + 1`, kind, id, season, stamp(at)); err != nil {
		return fmt.Errorf("store: save survey: %w", err)
	}
	return nil
}

// SurveyAsks returns how often indexers were asked about something.
func (s *Store) SurveyAsks(ctx context.Context, kind string, id int64, season int) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(asks), 0) FROM surveys WHERE kind = ? AND tmdb_id = ? AND season = ?`, kind, id, season).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: read survey: %w", err)
	}
	return n, nil
}

// SurveyDone stores the answer. What was dismissed stays dismissed.
func (s *Store) SurveyDone(ctx context.Context, v Surveyed) error {
	names, err := json.Marshal(append([]string{}, v.Names...))
	if err != nil {
		return err
	}
	hits, err := json.Marshal(append([]SurveyHit{}, v.Hits...))
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE surveys SET done_at = ?, names = ?, hits = ? WHERE kind = ? AND tmdb_id = ? AND season = ?`,
		stamp(v.DoneAt), string(names), string(hits), v.Kind, v.TMDBID, v.Season); err != nil {
		return fmt.Errorf("store: save survey: %w", err)
	}
	return nil
}

// DismissSurvey notes that nobody wants to hear about the releases found for something.
// Others found later are told again.
func (s *Store) DismissSurvey(ctx context.Context, kind string, id int64, season int, identities []string) error {
	list, err := json.Marshal(append([]string{}, identities...))
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE surveys SET dismissed = ? WHERE kind = ? AND tmdb_id = ? AND season = ?`, string(list), kind, id, season); err != nil {
		return fmt.Errorf("store: save survey: %w", err)
	}
	return nil
}

// DropSurvey forgets something that is not in the library any more.
func (s *Store) DropSurvey(ctx context.Context, kind string, id int64, season int) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM surveys WHERE kind = ? AND tmdb_id = ? AND season = ?`, kind, id, season); err != nil {
		return fmt.Errorf("store: drop survey: %w", err)
	}
	return nil
}
