package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"modernc.org/sqlite"

	"github.com/daknoblo/MediaManager/internal/domain"
)

// durable runs a transaction that has survived even a power failure once it returns.
// What is about to happen to a file must be known afterwards.
func (s *Store) durable(ctx context.Context, fn func(q querier) error) (err error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("store: begin: %w", err)
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	if _, err := conn.ExecContext(ctx, `PRAGMA synchronous=FULL`); err != nil {
		return fmt.Errorf("store: begin: %w", err)
	}
	defer func() {
		_, resetErr := conn.ExecContext(context.WithoutCancel(ctx), `PRAGMA synchronous=NORMAL`)
		err = errors.Join(err, resetErr)
	}()
	tx, err := conn.BeginTx(ctx, nil)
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

const planColumns = `p.id, p.kind, p.ref, p.actor_type, p.user_id, p.token_id, p.actor, p.concealed, p.state, p.problem, p.created_at, p.confirmed_at, p.finished_at`

func scanPlan(row rowScanner) (domain.Plan, error) {
	var p domain.Plan
	var created, confirmed, finished sql.NullString
	err := row.Scan(&p.ID, &p.Kind, &p.Ref, &p.ActorType, &p.UserID, &p.TokenID, &p.Actor, &p.Concealed, &p.State, &p.Problem, &created, &confirmed, &finished)
	p.CreatedAt, p.ConfirmedAt, p.FinishedAt = parseStamp(created), parseStamp(confirmed), parseStamp(finished)
	return p, err
}

const stepColumns = `s.id, s.plan_id, s.seq, s.kind, s.source, s.target, s.size, s.mtime_ns, s.print, s.survivors, s.needs, s.rule, s.note, s.state, s.phase, s.aside, s.partial, s.checksum, s.problem, s.started_at, s.finished_at`

func stepTargets(v *domain.Step, survivors, note *[]byte, started, finished *sql.NullString) []any {
	return []any{&v.ID, &v.Plan, &v.Seq, &v.Kind, &v.Source, &v.Target, &v.Stamp.Size, &v.Stamp.ModTime, &v.Stamp.Print, survivors, &v.Needs, &v.Rule, note, &v.State, &v.Phase, &v.Aside, &v.Partial, &v.Checksum, &v.Problem, started, finished}
}

func readStep(v *domain.Step, survivors, note []byte, started, finished sql.NullString) error {
	v.StartedAt, v.FinishedAt = parseStamp(started), parseStamp(finished)
	return errors.Join(json.Unmarshal(survivors, &v.Survivors), json.Unmarshal(note, &v.Note))
}

// AddPlan stores what somebody is shown.
func (s *Store) AddPlan(ctx context.Context, p domain.Plan) error {
	return s.durable(ctx, func(q querier) error {
		if _, err := q.ExecContext(ctx, `INSERT INTO file_plans(id, kind, ref, actor_type, user_id, token_id, actor, concealed, state, created_at) VALUES(?, ?, ?, ?, ?, ?, ?, ?, 'open', ?)`,
			p.ID, p.Kind, p.Ref, p.ActorType, p.UserID, p.TokenID, p.Actor, p.Concealed, stamp(p.CreatedAt)); err != nil {
			return fmt.Errorf("store: save plan: %w", err)
		}
		for i, v := range p.Steps {
			survivors, err := json.Marshal(append([]domain.Survivor{}, v.Survivors...))
			if err != nil {
				return err
			}
			note, err := json.Marshal(v.Note)
			if err != nil {
				return err
			}
			if _, err := q.ExecContext(ctx, `INSERT INTO file_steps(plan_id, seq, kind, source, target, size, mtime_ns, print, survivors, needs, rule, note, state, aside, partial)
                VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'planned', ?, ?)`,
				p.ID, i, v.Kind, v.Source, v.Target, v.Stamp.Size, v.Stamp.ModTime, v.Stamp.Print, string(survivors), v.Needs, v.Rule, string(note), v.Aside, v.Partial); err != nil {
				return fmt.Errorf("store: save plan: %w", err)
			}
		}
		// What nobody confirmed is of no use later.
		_, err := q.ExecContext(ctx, `DELETE FROM file_plans WHERE state = 'open' AND created_at < ?`, stamp(p.CreatedAt.Add(-24*time.Hour)))
		return err
	})
}

// Plan returns a plan with its steps.
func (s *Store) Plan(ctx context.Context, id string) (domain.Plan, error) {
	p, err := scanPlan(s.db.QueryRowContext(ctx, `SELECT `+planColumns+` FROM file_plans p WHERE p.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return p, domain.ErrNotFound
	}
	if err != nil {
		return p, fmt.Errorf("store: read plan: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+stepColumns+` FROM file_steps s WHERE s.plan_id = ? ORDER BY s.seq`, id)
	if err != nil {
		return p, fmt.Errorf("store: read steps: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var v domain.Step
		var survivors, note []byte
		var started, finished sql.NullString
		if err := rows.Scan(stepTargets(&v, &survivors, &note, &started, &finished)...); err != nil {
			return p, fmt.Errorf("store: read steps: %w", err)
		}
		if err := readStep(&v, survivors, note, started, finished); err != nil {
			return p, fmt.Errorf("store: read steps: %w", err)
		}
		p.Steps = append(p.Steps, v)
	}
	return p, rows.Err()
}

// ConfirmPlan releases a plan together with the task that carries it out. It reports
// false if somebody did that before.
func (s *Store) ConfirmPlan(ctx context.Context, id string, t domain.Task) (bool, error) {
	confirmed := false
	err := s.durable(ctx, func(q querier) error {
		res, err := q.ExecContext(ctx, `UPDATE file_plans SET state = 'confirmed', confirmed_at = ? WHERE id = ? AND state = 'open'`, stamp(time.Now()), id)
		if err != nil {
			return fmt.Errorf("store: confirm plan: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		confirmed = true
		_, err = enqueueTask(ctx, q, t)
		return err
	})
	return confirmed && err == nil, err
}

// ConfirmedPlans returns the plans that are not over, the oldest first.
func (s *Store) ConfirmedPlans(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM file_plans WHERE state = 'confirmed' ORDER BY confirmed_at, id`)
	if err != nil {
		return nil, fmt.Errorf("store: read plans: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: read plans: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// SaveStep stores how far a step is. It returns only when that is safe.
func (s *Store) SaveStep(ctx context.Context, v domain.Step) error {
	return s.durable(ctx, func(q querier) error {
		var started, finished any
		if !v.StartedAt.IsZero() {
			started = stamp(v.StartedAt)
		}
		if !v.FinishedAt.IsZero() {
			finished = stamp(v.FinishedAt)
		}
		res, err := q.ExecContext(ctx, `UPDATE file_steps SET state = ?, target = ?, phase = ?, checksum = ?, problem = ?, started_at = ?, finished_at = ? WHERE id = ?`,
			v.State, v.Target, v.Phase, v.Checksum, v.Problem, started, finished, v.ID)
		if err != nil {
			return fmt.Errorf("store: save step: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return errors.Join(domain.ErrNotFound, err)
		}
		if v.Kind == domain.StepMove && v.State == domain.StepDone {
			defer s.files.Add(1)
			return cameFrom(ctx, q, v.Target, v.Stamp.Size, v.Stamp.ModTime, v.Source)
		}
		return nil
	})
}

// EndPlan records how a plan ended, or why it waits if the state is confirmed.
func (s *Store) EndPlan(ctx context.Context, id string, state domain.PlanState, problem string) error {
	return s.durable(ctx, func(q querier) error {
		var finished any
		if state != domain.PlanConfirmed {
			finished = stamp(time.Now())
		}
		if _, err := q.ExecContext(ctx, `UPDATE file_plans SET state = ?, problem = ?, finished_at = ? WHERE id = ?`, state, problem, finished, id); err != nil {
			return fmt.Errorf("store: end plan: %w", err)
		}
		return nil
	})
}

// Change is a step together with the plan it belongs to.
type Change struct {
	domain.Step
	Kind      domain.PlanKind
	Ref       string
	Actor     string
	ActorType string
	UserID    int64
	Concealed bool
	Waits     string // why the plan waits
}

func init() {
	// The functions of SQLite only know the letters of English.
	sqlite.MustRegisterDeterministicScalarFunction("mm_inside", 2, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		at, _ := args[0].(string)
		folder, _ := args[1].(string)
		return folder != "" && strings.HasPrefix(strings.ToLower(at), strings.ToLower(folder)+"/"), nil
	})
}

// concealedPlan is true for a plan p that names something only administrators may know
// about: when it was made, or by the folders that are hidden now.
const concealedPlan = `(p.concealed = 1 OR p.id IN (
        SELECT x.plan_id FROM file_steps x JOIN folders d ON d.admin_only = 1 WHERE mm_inside(x.source, d.path) OR mm_inside(x.target, d.path) OR
            EXISTS (SELECT 1 FROM json_each(x.survivors) v WHERE mm_inside(json_extract(v.value, '$.path'), d.path))))`

// planPlace is the entry a plan p is about: what is tidied up in the end, or the only file.
const planPlace = `COALESCE((SELECT t.source FROM file_steps t WHERE t.plan_id = p.id AND t.kind = 'tidy' LIMIT 1),
    (SELECT f.source FROM file_steps f WHERE f.plan_id = p.id ORDER BY f.seq LIMIT 1), '')`

// PlanPlace is an entry something was done with.
type PlanPlace struct {
	Place string
	At    time.Time // when
	Left  bool      // nothing of it is there any more
}

// ConcealedEntries returns the entries something was done with that only administrators may
// know about. Their places last longer than their numbers.
func (s *Store) ConcealedEntries(ctx context.Context) ([]PlanPlace, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+planPlace+`, p.created_at, p.left_at IS NOT NULL FROM file_plans p WHERE p.kind = 'sort' AND p.state <> 'open' AND `+concealedPlan)
	if err != nil {
		return nil, fmt.Errorf("store: concealed entries: %w", err)
	}
	defer rows.Close()
	var out []PlanPlace
	for rows.Next() {
		var v PlanPlace
		var at sql.NullString
		if err := rows.Scan(&v.Place, &at, &v.Left); err != nil {
			return nil, fmt.Errorf("store: concealed entries: %w", err)
		}
		v.At = parseStamp(at)
		out = append(out, v)
	}
	return out, rows.Err()
}

// EntriesLeft notes that of the entries of a download folder only some are there.
func (s *Store) EntriesLeft(ctx context.Context, folder string, there map[string]bool) error {
	rows, err := s.db.QueryContext(ctx, `SELECT p.id, `+planPlace+` FROM file_plans p WHERE p.kind = 'sort' AND p.state NOT IN ('open', 'confirmed') AND p.left_at IS NULL`)
	if err != nil {
		return fmt.Errorf("store: entries: %w", err)
	}
	var gone []string
	err = func() error {
		defer rows.Close()
		for rows.Next() {
			var id, place string
			if err := rows.Scan(&id, &place); err != nil {
				return fmt.Errorf("store: entries: %w", err)
			}
			if name, ok := strings.CutPrefix(place, folder+"/"); ok && !strings.Contains(name, "/") && !there[name] {
				gone = append(gone, id)
			}
		}
		return rows.Err()
	}()
	if err != nil || len(gone) == 0 {
		return err
	}
	list, err := json.Marshal(gone)
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE file_plans SET left_at = ? WHERE id IN (SELECT value FROM json_each(?))`, stamp(time.Now()), string(list)); err != nil {
		return fmt.Errorf("store: entries: %w", err)
	}
	return nil
}

// Changes returns what was or is being done with files, the newest first. Without
// concealed ones if all is not set.
func (s *Store) Changes(ctx context.Context, all bool, offset, limit int) ([]Change, int, error) {
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*)`+changesFrom, all).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store: count changes: %w", err)
	}
	out, err := s.changes(ctx, `1`, ` ORDER BY (s.state IN ('planned', 'working')) DESC, s.finished_at DESC, s.id LIMIT ?2 OFFSET ?3`, all, limit, offset)
	return out, total, err
}

const changesFrom = ` FROM file_steps s JOIN file_plans p ON p.id = s.plan_id WHERE p.state <> 'open' AND s.kind <> 'tidy' AND (?1 OR NOT ` + concealedPlan + `)`

func (s *Store) changes(ctx context.Context, where, tail string, args ...any) ([]Change, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+stepColumns+`, p.kind, p.ref, p.actor, p.actor_type, p.user_id, p.concealed, p.problem`+changesFrom+` AND `+where+tail, args...)
	if err != nil {
		return nil, fmt.Errorf("store: read changes: %w", err)
	}
	defer rows.Close()
	var out []Change
	for rows.Next() {
		var c Change
		var survivors, note []byte
		var started, finished sql.NullString
		if err := rows.Scan(append(stepTargets(&c.Step, &survivors, &note, &started, &finished), &c.Kind, &c.Ref, &c.Actor, &c.ActorType, &c.UserID, &c.Concealed, &c.Waits)...); err != nil {
			return nil, fmt.Errorf("store: read changes: %w", err)
		}
		if err := readStep(&c.Step, survivors, note, started, finished); err != nil {
			return nil, fmt.Errorf("store: read changes: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ChangesOf returns what was done with files of one title, the newest first. Without
// concealed ones if all is not set.
func (s *Store) ChangesOf(ctx context.Context, all bool, kind string, tmdbID int64, limit int) ([]Change, error) {
	return s.changes(ctx, `json_valid(s.note) AND ((json_extract(s.note, '$.tmdbId') = ?2 AND json_extract(s.note, '$.titleKind') = ?3)
            OR json_extract(s.note, '$.tmdbId') IN (SELECT -o.id FROM own_titles o JOIN titles t ON t.id = o.title_id WHERE t.kind = ?3 AND t.tmdb_id = ?2)) AND s.state IN ('done', 'failed', 'unclear')`,
		` ORDER BY s.finished_at DESC, s.id DESC LIMIT ?4`, all, tmdbID, kind, limit)
}

// PlansFor returns the plans for one entry that are not only shown, the newest first.
func (s *Store) PlansFor(ctx context.Context, kind domain.PlanKind, ref string) ([]domain.Plan, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+planColumns+` FROM file_plans p WHERE p.kind = ? AND p.ref = ? AND p.state <> 'open' ORDER BY p.confirmed_at DESC LIMIT 20`, kind, ref)
	if err != nil {
		return nil, fmt.Errorf("store: read plans: %w", err)
	}
	defer rows.Close()
	var out []domain.Plan
	for rows.Next() {
		p, err := scanPlan(rows)
		if err != nil {
			return nil, fmt.Errorf("store: read plans: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// PlanEnd is the newest plan for an entry and how far it is.
type PlanEnd struct {
	ID      string
	State   domain.PlanState
	Problem string // why it waits, or why a step of it did not work
	At      time.Time
}

// PlanEnds returns the newest plan for each entry that is not only shown, by its number.
func (s *Store) PlanEnds(ctx context.Context, kind domain.PlanKind) (map[string]PlanEnd, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT p.ref, p.id, p.state, CASE p.state WHEN 'confirmed' THEN p.problem ELSE
            COALESCE((SELECT x.problem FROM file_steps x WHERE x.plan_id = p.id AND x.state IN ('failed', 'unclear') AND x.kind <> 'tidy' ORDER BY x.problem = 'needs', x.seq LIMIT 1), '') END,
            COALESCE(p.finished_at, p.confirmed_at) FROM file_plans p WHERE p.kind = ? AND p.ref <> '' AND p.state <> 'open' ORDER BY p.confirmed_at`, kind)
	if err != nil {
		return nil, fmt.Errorf("store: read plans: %w", err)
	}
	defer rows.Close()
	out := map[string]PlanEnd{}
	for rows.Next() {
		var ref string
		var v PlanEnd
		var at sql.NullString
		if err := rows.Scan(&ref, &v.ID, &v.State, &v.Problem, &at); err != nil {
			return nil, fmt.Errorf("store: read plans: %w", err)
		}
		v.At = parseStamp(at)
		out[ref] = v
	}
	return out, rows.Err()
}

// Touched is a place where a file has appeared or disappeared.
type Touched struct {
	Path string
	Gone bool
}

// TouchedSince returns where files were moved or deleted since some time, and more than
// limit only if there were more.
func (s *Store) TouchedSince(ctx context.Context, since time.Time, limit int) ([]Touched, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT s.kind, s.source, s.target FROM file_steps s WHERE s.finished_at >= ? AND s.state = 'done' AND s.kind <> 'tidy' ORDER BY s.finished_at LIMIT ?`, stamp(since), limit+1)
	if err != nil {
		return nil, fmt.Errorf("store: read changes: %w", err)
	}
	defer rows.Close()
	var out []Touched
	for rows.Next() {
		var kind domain.StepKind
		var source, target string
		if err := rows.Scan(&kind, &source, &target); err != nil {
			return nil, fmt.Errorf("store: read changes: %w", err)
		}
		if out = append(out, Touched{Path: source, Gone: true}); kind == domain.StepMove {
			out = append(out, Touched{Path: target})
		}
	}
	return out, rows.Err()
}

// ErrUnfinished reports changes of files that have to come to an end first.
var ErrUnfinished = errors.New("changes of files are not finished")

// FilesOnTheWay reports whether a step that has begun concerns a folder.
func (s *Store) FilesOnTheWay(ctx context.Context, folder string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM file_steps s JOIN file_plans p ON p.id = s.plan_id WHERE p.state = 'confirmed' AND s.state = 'working' AND s.phase <> ''
        AND (substr(s.source, 1, length(?1) + 1) = ?1 || '/' OR substr(s.target, 1, length(?1) + 1) = ?1 || '/')`, folder).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("store: files on the way: %w", err)
	}
	return n > 0, nil
}

// Stray is a file under a name MediaManager gives only for a moment.
type Stray struct {
	Path string
	Size int64
	// Original is the path it had, if the journal knows it.
	Original string
}

// SetStrays stores what a complete scan of a folder has found.
func (s *Store) SetStrays(ctx context.Context, folder int64, list []Stray) error {
	return s.tx(ctx, func(q querier) error {
		if _, err := q.ExecContext(ctx, `DELETE FROM file_strays WHERE folder_id = ?`, folder); err != nil {
			return fmt.Errorf("store: strays: %w", err)
		}
		for _, v := range list {
			if _, err := q.ExecContext(ctx, `INSERT OR REPLACE INTO file_strays(path, folder_id, size) VALUES(?, ?, ?)`, v.Path, folder, v.Size); err != nil {
				return fmt.Errorf("store: strays: %w", err)
			}
		}
		return nil
	})
}

// Strays returns files that no plan is working on any more but still have such a name.
func (s *Store) Strays(ctx context.Context) ([]Stray, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT f.path, f.size, COALESCE((SELECT s.source FROM file_steps s WHERE s.aside = f.path LIMIT 1), '') FROM file_strays f
        WHERE NOT EXISTS (SELECT 1 FROM file_steps s JOIN file_plans p ON p.id = s.plan_id WHERE p.state = 'confirmed' AND s.aside = f.path) ORDER BY f.path`)
	if err != nil {
		return nil, fmt.Errorf("store: strays: %w", err)
	}
	defer rows.Close()
	var out []Stray
	for rows.Next() {
		var v Stray
		if err := rows.Scan(&v.Path, &v.Size, &v.Original); err != nil {
			return nil, fmt.Errorf("store: strays: %w", err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// DropStray forgets one.
func (s *Store) DropStray(ctx context.Context, path string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM file_strays WHERE path = ?`, path); err != nil {
		return fmt.Errorf("store: strays: %w", err)
	}
	return nil
}
