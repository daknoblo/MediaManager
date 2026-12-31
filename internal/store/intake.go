package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
)

// IntakeItem is an entry of a download folder. What was found out about it is stored as
// the sorting package writes it.
type IntakeItem struct {
	ID          int64
	FolderID    int64
	Folder      string
	AdminOnly   bool
	Name        string
	Directory   bool
	State       string
	Reason      string
	Listing     []byte
	Signature   string
	StableSince time.Time
	Proposal    []byte
	Choice      []byte
	DownloadID  int64
	FirstSeen   time.Time
	UpdatedAt   time.Time
}

const intakeColumns = `i.id, i.folder_id, d.path, d.admin_only, i.name, i.directory, i.state, i.reason, i.listing, i.signature, i.stable_since, i.proposal, i.choice, i.download_id, i.first_seen, i.updated_at`

func scanIntake(row rowScanner) (IntakeItem, error) {
	var v IntakeItem
	var stable, first, updated sql.NullString
	err := row.Scan(&v.ID, &v.FolderID, &v.Folder, &v.AdminOnly, &v.Name, &v.Directory, &v.State, &v.Reason, &v.Listing, &v.Signature, &stable, &v.Proposal, &v.Choice, &v.DownloadID, &first, &updated)
	v.StableSince, v.FirstSeen, v.UpdatedAt = parseStamp(stable), parseStamp(first), parseStamp(updated)
	return v, err
}

func (s *Store) intake(ctx context.Context, tail string, args ...any) ([]IntakeItem, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+intakeColumns+` FROM intake_items i JOIN folders d ON d.id = i.folder_id `+tail, args...)
	if err != nil {
		return nil, fmt.Errorf("store: read intake: %w", err)
	}
	defer rows.Close()
	var out []IntakeItem
	for rows.Next() {
		v, err := scanIntake(rows)
		if err != nil {
			return nil, fmt.Errorf("store: read intake: %w", err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// IntakeItems returns all entries, those of one folder if it is not 0.
func (s *Store) IntakeItems(ctx context.Context, folder int64) ([]IntakeItem, error) {
	return s.intake(ctx, `WHERE d.role = 'download' AND (?1 = 0 OR i.folder_id = ?1) ORDER BY i.first_seen DESC, i.id DESC`, folder)
}

// RecentIntake returns all entries except those that have been gone since cutoff.
func (s *Store) RecentIntake(ctx context.Context, cutoff time.Time) ([]IntakeItem, error) {
	return s.intake(ctx, `WHERE d.role = 'download' AND (i.state <> 'gone' OR i.updated_at > ?) ORDER BY i.first_seen DESC, i.id DESC`, stamp(cutoff))
}

// IntakeItem returns one entry.
func (s *Store) IntakeItem(ctx context.Context, id int64) (IntakeItem, error) {
	list, err := s.intake(ctx, `WHERE d.role = 'download' AND i.id = ?`, id)
	if err != nil {
		return IntakeItem{}, err
	}
	if len(list) == 0 {
		return IntakeItem{}, domain.ErrNotFound
	}
	return list[0], nil
}

// SaveIntake stores an entry, a new one if it has no ID.
func (s *Store) SaveIntake(ctx context.Context, v *IntakeItem) error {
	now := time.Now()
	if len(v.Listing) == 0 {
		v.Listing = []byte("[]")
	}
	if len(v.Proposal) == 0 {
		v.Proposal = []byte("{}")
	}
	if len(v.Choice) == 0 {
		v.Choice = []byte("{}")
	}
	v.UpdatedAt = now
	if v.ID == 0 {
		v.FirstSeen = now
		err := s.db.QueryRowContext(ctx, `INSERT INTO intake_items(folder_id, name, directory, state, reason, listing, signature, stable_since, proposal, choice, download_id, first_seen, updated_at)
            VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`, v.FolderID, v.Name, v.Directory, v.State, v.Reason, string(v.Listing), v.Signature, stamp(v.StableSince), string(v.Proposal), string(v.Choice), v.DownloadID, stamp(now), stamp(now)).Scan(&v.ID)
		if err != nil {
			return fmt.Errorf("store: save intake: %w", err)
		}
		return nil
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE intake_items SET directory = ?, state = ?, reason = ?, listing = ?, signature = ?, stable_since = ?, proposal = ?, choice = ?, download_id = ?, updated_at = ? WHERE id = ?`,
		v.Directory, v.State, v.Reason, string(v.Listing), v.Signature, stamp(v.StableSince), string(v.Proposal), string(v.Choice), v.DownloadID, stamp(now), v.ID); err != nil {
		return fmt.Errorf("store: save intake: %w", err)
	}
	return nil
}

// PurgeIntake forgets entries that have been over since cutoff.
func (s *Store) PurgeIntake(ctx context.Context, cutoff time.Time) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM intake_items WHERE state = 'gone' AND updated_at < ?`, stamp(cutoff)); err != nil {
		return fmt.Errorf("store: purge intake: %w", err)
	}
	return nil
}

// SortDecision is what MediaManager would have done with a file.
type SortDecision struct {
	ID         int64
	FolderID   int64
	Item       string
	Source     string // below the root
	Size       int64
	ModTime    int64
	Action     string
	Target     string
	Certain    bool
	Confidence int
	Reason     string
	By         string
	Title      []byte
	Concealed  bool
	DecidedAt  time.Time
	LeftAt     time.Time
	Outcome    string
	Found      string
	CheckedAt  time.Time
}

const decisionColumns = `id, folder_id, item, source, size, mtime_ns, action, target, certain, confidence, reason, decided_by, title, concealed, decided_at, left_at, outcome, found, checked_at`

// SaveDecisions records decisions about the files of one entry. Those a person made
// stay when MediaManager looks again. A file that has grown since then is the same file.
func (s *Store) SaveDecisions(ctx context.Context, list []SortDecision) error {
	return s.tx(ctx, func(q querier) error {
		for _, v := range list {
			if _, err := q.ExecContext(ctx, `DELETE FROM sort_decisions WHERE source = ? AND left_at IS NULL AND (size <> ? OR mtime_ns <> ?)`, v.Source, v.Size, v.ModTime); err != nil {
				return fmt.Errorf("store: save decision: %w", err)
			}
			if _, err := q.ExecContext(ctx, `INSERT INTO sort_decisions(folder_id, item, source, size, mtime_ns, action, target, certain, confidence, reason, decided_by, title, concealed, decided_at)
                VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
                ON CONFLICT(source, size, mtime_ns) DO UPDATE SET action = excluded.action, target = excluded.target, certain = excluded.certain, confidence = excluded.confidence,
                    reason = excluded.reason, decided_by = excluded.decided_by, title = excluded.title, concealed = excluded.concealed, decided_at = excluded.decided_at,
                    left_at = NULL, outcome = '', found = '', checked_at = NULL
                WHERE excluded.decided_by <> '' OR sort_decisions.decided_by = ''`,
				v.FolderID, v.Item, v.Source, v.Size, v.ModTime, v.Action, v.Target, v.Certain, v.Confidence, v.Reason, v.By, string(v.Title), v.Concealed, stamp(time.Now())); err != nil {
				return fmt.Errorf("store: save decision: %w", err)
			}
		}
		return nil
	})
}

// Decisions returns what was decided, the newest first. Without all, concealed ones are
// left out. open selects those whose outcome is not settled.
func (s *Store) Decisions(ctx context.Context, all, open bool, limit int) ([]SortDecision, error) {
	return s.decisions(ctx, `WHERE (?1 OR concealed = 0) AND (NOT ?2 OR outcome IN ('', 'searching')) ORDER BY decided_at DESC, id DESC LIMIT ?3`, all, open, limit)
}

// DecisionsAbout returns what was decided about entries of download folders, by their paths
// below the root.
func (s *Store) DecisionsAbout(ctx context.Context, entries []string) ([]SortDecision, error) {
	raw, err := json.Marshal(append([]string{}, entries...))
	if err != nil {
		return nil, err
	}
	return s.decisions(ctx, `WHERE (SELECT d.path FROM folders d WHERE d.id = folder_id) || '/' || item IN (SELECT value FROM json_each(?)) ORDER BY id DESC`, string(raw))
}

func (s *Store) decisions(ctx context.Context, tail string, args ...any) ([]SortDecision, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+decisionColumns+` FROM sort_decisions `+tail, args...)
	if err != nil {
		return nil, fmt.Errorf("store: read decisions: %w", err)
	}
	defer rows.Close()
	var out []SortDecision
	for rows.Next() {
		var v SortDecision
		var decided, left, checked sql.NullString
		if err := rows.Scan(&v.ID, &v.FolderID, &v.Item, &v.Source, &v.Size, &v.ModTime, &v.Action, &v.Target, &v.Certain, &v.Confidence, &v.Reason, &v.By, &v.Title, &v.Concealed, &decided, &left, &v.Outcome, &v.Found, &checked); err != nil {
			return nil, fmt.Errorf("store: read decisions: %w", err)
		}
		v.DecidedAt, v.LeftAt, v.CheckedAt = parseStamp(decided), parseStamp(left), parseStamp(checked)
		out = append(out, v)
	}
	return out, rows.Err()
}

// SettleDecision records where a file is by now.
func (s *Store) SettleDecision(ctx context.Context, v SortDecision) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE sort_decisions SET left_at = ?, outcome = ?, found = ?, concealed = ?, checked_at = ? WHERE id = ?`,
		stampOrNull(v.LeftAt), v.Outcome, v.Found, v.Concealed, stamp(time.Now()), v.ID); err != nil {
		return fmt.Errorf("store: settle decision: %w", err)
	}
	return nil
}

// DropOwnDecisions forgets open decisions about files MediaManager has sorted itself since
// then: there is nobody to compare it with.
func (s *Store) DropOwnDecisions(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sort_decisions WHERE outcome IN ('', 'searching') AND EXISTS (SELECT 1 FROM file_steps x
        WHERE x.source = sort_decisions.source AND x.size = sort_decisions.size AND x.state = 'done' AND x.finished_at >= sort_decisions.decided_at)`); err != nil {
		return fmt.Errorf("store: drop own decisions: %w", err)
	}
	return nil
}

// HasDecisions reports whether there is anything of the preview mode to compare, for people
// who do not see hidden folders without what is about those.
func (s *Store) HasDecisions(ctx context.Context, all bool) (bool, error) {
	var any bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sort_decisions WHERE ? OR concealed = 0)`, all).Scan(&any); err != nil {
		return false, fmt.Errorf("store: find decisions: %w", err)
	}
	return any, nil
}

// ClearDecisions forgets all decisions, to begin a new comparison.
func (s *Store) ClearDecisions(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sort_decisions`); err != nil {
		return fmt.Errorf("store: clear decisions: %w", err)
	}
	return nil
}

// FolderNotes returns the notes by path.
func (s *Store) FolderNotes(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT path, note FROM folder_notes`)
	if err != nil {
		return nil, fmt.Errorf("store: read notes: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var path, note string
		if err := rows.Scan(&path, &note); err != nil {
			return nil, fmt.Errorf("store: read notes: %w", err)
		}
		out[path] = note
	}
	return out, rows.Err()
}

// SetFolderNotes stores notes by path. An empty one removes the note.
func (s *Store) SetFolderNotes(ctx context.Context, notes map[string]string) error {
	return s.tx(ctx, func(q querier) error {
		for path, note := range notes {
			var err error
			if note == "" {
				_, err = q.ExecContext(ctx, `DELETE FROM folder_notes WHERE path = ?`, path)
			} else {
				_, err = q.ExecContext(ctx, `INSERT INTO folder_notes(path, note, updated_at) VALUES(?, ?, ?) ON CONFLICT(path) DO UPDATE SET note = excluded.note, updated_at = excluded.updated_at`, path, note, stamp(time.Now()))
			}
			if err != nil {
				return fmt.Errorf("store: save note: %w", err)
			}
		}
		return nil
	})
}
