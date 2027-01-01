package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
)

// Freed is a file that was deleted, as the journal has it.
type Freed struct {
	Plan    string
	Kind    domain.PlanKind
	Size    int64
	Rule    string // why it went without a person
	At      time.Time
	For     int   // step that brought what is there instead, or -1
	Instead int64 // its size
}

// FreedElsewhere is the kind of what was gained with another program and taken over.
const FreedElsewhere domain.PlanKind = "elsewhere"

// Freed returns every file that was really deleted, without what only administrators may
// know about if all is not set.
func (s *Store) Freed(ctx context.Context, all bool) ([]Freed, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT s.plan_id, p.kind, s.size, s.rule, s.finished_at, COALESCE(n.seq, -1), COALESCE(n.size, 0)`+
		` FROM file_steps s JOIN file_plans p ON p.id = s.plan_id LEFT JOIN file_steps n ON n.plan_id = s.plan_id AND n.seq = s.needs AND n.kind = 'move' AND n.state = 'done'
        WHERE p.state <> 'open' AND s.kind = 'delete' AND s.state = 'done' AND (?1 OR NOT `+concealedPlan+`) ORDER BY s.finished_at, s.id`, all)
	if err != nil {
		return nil, fmt.Errorf("store: read deleted files: %w", err)
	}
	defer rows.Close()
	var out []Freed
	for rows.Next() {
		var v Freed
		var at sql.NullString
		if err := rows.Scan(&v.Plan, &v.Kind, &v.Size, &v.Rule, &at, &v.For, &v.Instead); err != nil {
			return nil, fmt.Errorf("store: read deleted files: %w", err)
		}
		v.At = parseStamp(at)
		out = append(out, v)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("store: read deleted files: %w", err)
	}
	more, err := s.freedElsewhere(ctx, all)
	out = append(out, more...)
	slices.SortStableFunc(out, func(a, b Freed) int { return a.At.Compare(b.At) })
	return out, err
}

// freedElsewhere returns what was taken over. Others only see what belongs to folders they see.
func (s *Store) freedElsewhere(ctx context.Context, all bool) ([]Freed, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT v.bytes, v.at FROM imported_savings v WHERE ?1 OR (v.concealed = 0
        AND EXISTS (SELECT 1 FROM folders d WHERE d.path = v.place AND d.admin_only = 0) AND EXISTS (SELECT 1 FROM folders d WHERE d.path = v.instead AND d.admin_only = 0))`, all)
	if err != nil {
		return nil, fmt.Errorf("store: read savings: %w", err)
	}
	defer rows.Close()
	var out []Freed
	for rows.Next() {
		v := Freed{Kind: FreedElsewhere, For: -1}
		var at sql.NullString
		if err := rows.Scan(&v.Size, &at); err != nil {
			return nil, fmt.Errorf("store: read savings: %w", err)
		}
		v.At = parseStamp(at)
		out = append(out, v)
	}
	return out, rows.Err()
}
