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

// MaxOpenWishes is how many wishes of one person can wait at once.
const MaxOpenWishes = 100

// Wish is one title somebody would like to have.
type Wish struct {
	ID        int64
	UserID    int64
	User      string // name or address of the person
	Title     media.Title
	Season    int // 0 for all of it
	Note      string
	State     domain.WishState
	Answer    string
	DecidedAt time.Time
	Seen      bool
	CreatedAt time.Time
}

// AddWish stores a new wish.
func (s *Store) AddWish(ctx context.Context, userID int64, title media.Title, season int, note string) error {
	return s.tx(ctx, func(q querier) error {
		var open int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM wishes WHERE user_id = ? AND state = 'open'`, userID).Scan(&open); err != nil {
			return fmt.Errorf("store: count wishes: %w", err)
		}
		if open >= MaxOpenWishes {
			return ErrListFull
		}
		id, err := ensureTitle(ctx, q, title)
		if err != nil {
			return err
		}
		// All of a title includes every season.
		var covered int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM wishes WHERE user_id = ? AND title_id = ? AND season IN (0, ?) AND state IN ('open', 'approved')`, userID, id, season).Scan(&covered); err != nil {
			return fmt.Errorf("store: find wish: %w", err)
		}
		if covered > 0 {
			return domain.ErrDuplicate
		}
		if _, err := q.ExecContext(ctx, `INSERT INTO wishes(user_id, title_id, season, note, state, created_at) VALUES(?, ?, ?, ?, 'open', ?)`,
			userID, id, season, note, stamp(time.Now())); err != nil {
			return fmt.Errorf("store: save wish: %w", duplicate(err))
		}
		return nil
	})
}

func (s *Store) wishes(ctx context.Context, tail string, args ...any) ([]Wish, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT w.id, w.user_id, CASE a.name WHEN '' THEN a.email ELSE a.name END, w.season, w.note, w.state, w.answer, w.decided_at, w.seen, w.created_at, `+
		titleColumns+titleFrom+`JOIN wishes w ON w.title_id = t.id JOIN users a ON a.id = w.user_id `+tail, args...)
	if err != nil {
		return nil, fmt.Errorf("store: read wishes: %w", err)
	}
	defer rows.Close()
	var out []Wish
	for rows.Next() {
		var w Wish
		var decided sql.NullString
		var created string
		if w.Title, err = scanTitle(prefixedRow{rows, []any{&w.ID, &w.UserID, &w.User, &w.Season, &w.Note, &w.State, &w.Answer, &decided, &w.Seen, &created}}); err != nil {
			return nil, fmt.Errorf("store: read wishes: %w", err)
		}
		w.DecidedAt = parseStamp(decided)
		w.CreatedAt, _ = time.Parse(expiryLayout, created)
		out = append(out, w)
	}
	return out, rows.Err()
}

// WishesOf returns the wishes of one person, newest first.
func (s *Store) WishesOf(ctx context.Context, userID int64, limit int) ([]Wish, error) {
	return s.wishes(ctx, `WHERE w.user_id = ? ORDER BY w.state = 'open' DESC, w.id DESC LIMIT ?`, userID, limit)
}

// AllWishes returns the wishes of everybody in one state, open ones in the order
// they were made and others newest first.
func (s *Store) AllWishes(ctx context.Context, state domain.WishState, limit int) ([]Wish, error) {
	order := `w.decided_at DESC, w.id DESC`
	if state == domain.WishOpen {
		order = `w.id`
	}
	return s.wishes(ctx, `WHERE w.state = ? ORDER BY `+order+` LIMIT ?`, state, limit)
}

// WishByID returns one wish, or domain.ErrNotFound.
func (s *Store) WishByID(ctx context.Context, id int64) (Wish, error) {
	found, err := s.wishes(ctx, `WHERE w.id = ?`, id)
	if err != nil {
		return Wish{}, err
	}
	if len(found) == 0 {
		return Wish{}, domain.ErrNotFound
	}
	return found[0], nil
}

// CountOpenWishes returns how many different wishes wait for a decision.
func (s *Store) CountOpenWishes(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM (SELECT DISTINCT title_id, season FROM wishes WHERE state = 'open')`).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count wishes: %w", err)
	}
	return n, nil
}

// CountUnseenWishes returns how many decisions one person has not seen.
func (s *Store) CountUnseenWishes(ctx context.Context, userID int64) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM wishes WHERE user_id = ? AND seen = 0`, userID).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count wishes: %w", err)
	}
	return n, nil
}

// MarkWishesSeen notes that one person has seen all decisions, except about the wishes that
// were still open when they were shown.
func (s *Store) MarkWishesSeen(ctx context.Context, userID int64, open []int64) error {
	raw, err := json.Marshal(append([]int64{}, open...))
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE wishes SET seen = 1 WHERE user_id = ? AND seen = 0 AND id NOT IN (SELECT value FROM json_each(?))`, userID, string(raw)); err != nil {
		return fmt.Errorf("store: mark wishes: %w", err)
	}
	return nil
}

// WithdrawWish takes back an open wish of the person.
func (s *Store) WithdrawWish(ctx context.Context, userID, id int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE wishes SET state = 'withdrawn' WHERE id = ? AND user_id = ? AND state = 'open'`, id, userID)
	if err != nil {
		return fmt.Errorf("store: withdraw wish: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(domain.ErrNotFound, err)
	}
	return nil
}

// FulfilWishes closes open wishes for what is there by now. Whoever wished for it is told.
func (s *Store) FulfilWishes(ctx context.Context, ids []int64) (int64, error) {
	list, err := json.Marshal(ids)
	if err != nil {
		return 0, err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE wishes SET state = 'fulfilled', decided_by = NULL, decided_at = ?, seen = 0 WHERE state = 'open' AND id IN (SELECT value FROM json_each(?))`, stamp(time.Now()), string(list))
	if err != nil {
		return 0, fmt.Errorf("store: fulfil wishes: %w", err)
	}
	return res.RowsAffected()
}

// DecideWish records a decision about a wish and about all open ones for the
// same thing. A decision can be changed later.
func (s *Store) DecideWish(ctx context.Context, id, by int64, state domain.WishState, answer string) error {
	return s.tx(ctx, func(q querier) error {
		var titleID int64
		var season int
		err := q.QueryRowContext(ctx, `SELECT title_id, season FROM wishes WHERE id = ? AND state NOT IN ('withdrawn', 'fulfilled')`, id).Scan(&titleID, &season)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("store: find wish: %w", err)
		}
		if _, err := q.ExecContext(ctx, `UPDATE wishes SET state = ?1, answer = ?2, decided_by = ?3, decided_at = ?4, seen = user_id = ?3
            WHERE id = ?5 OR (title_id = ?6 AND season = ?7 AND state = 'open')`, state, answer, by, stamp(time.Now()), id, titleID, season); err != nil {
			return fmt.Errorf("store: decide wish: %w", duplicate(err))
		}
		return nil
	})
}
