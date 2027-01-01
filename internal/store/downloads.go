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

// ErrActive reports that something for the same part of a title is under way.
var ErrActive = errors.New("a download for this is already going on")

// Search is one request for releases of a title.
type Search struct {
	ID         int64
	Title      media.Title
	Scope      domain.Scope
	Purpose    domain.Purpose
	FileID     int64
	Origin     string
	UserID     int64 // 0 for the application itself
	Agent      string
	Concealed  bool
	State      domain.SearchState
	Problem    string
	Term       string   // asked for this time instead of the name, as somebody typed it
	Names      []string // of the title
	Asked      []string // what was asked for by name
	Report     []SearchStep
	CreatedAt  time.Time
	FinishedAt time.Time
	Unsure     bool // asked for before its title was connected with one of TMDB
	Found      int
}

// SearchStep is what one indexer was asked and answered.
type SearchStep struct {
	Indexer string `json:"indexer"`
	ByID    bool   `json:"byId,omitempty"`
	Found   int    `json:"found"`
	// Skipped is a problem code if the indexer was not asked.
	Skipped string `json:"skipped,omitempty"`
}

// Hit is a release an indexer offers.
type Hit struct {
	ID        int64
	SearchID  int64
	Identity  string
	Name      string
	IndexerID int64
	Indexer   string
	Size      int64
	Grabs     int
	ByID      bool
	ByTerm    bool // it only came up because of a term somebody has chosen
	Published time.Time
	Link      string // secret
}

// Download is a confirmed release.
type Download struct {
	ID          int64
	Title       media.Title
	Scope       domain.Scope
	Purpose     domain.Purpose
	FileID      int64
	Identity    string
	Release     string
	IndexerID   int64
	Indexer     string
	Size        int64
	Link        string // secret
	Origin      string
	UserID      int64
	User        string
	Agent       string
	Confirmed   Confirmer
	Concealed   bool
	Unsure      bool // asked for before its title was connected with one of TMDB
	State       domain.DownloadState
	Problem     string
	Message     string
	Checks      int
	Job         string
	KnownJobs   []string
	Category    string
	Percent     int
	Storage     string
	Loaded      bool // the NZB file is stored
	CreatedAt   time.Time
	SubmittedAt time.Time
	FinishedAt  time.Time
	UpdatedAt   time.Time
}

func nullID(id int64) any {
	if id <= 0 {
		return nil
	}
	return id
}

// Confirmer is who wanted something to happen that is carried out later.
type Confirmer struct {
	Type          string
	User, TokenID int64
}

// ConfirmedBy describes an actor for later.
func ConfirmedBy(a domain.Actor) Confirmer { return Confirmer{a.Type, a.UserID, a.TokenID()} }

// Confirmer returns somebody with the permissions they have now.
func (s *Store) Confirmer(ctx context.Context, c Confirmer) (domain.Actor, error) {
	switch c.Type {
	case domain.ActorSystem:
		return domain.SystemActor(), nil
	case domain.ActorUser, domain.ActorAgent:
		u, err := s.UserByID(ctx, c.User)
		if err != nil {
			return domain.Actor{}, err
		}
		if c.Type == domain.ActorUser {
			return domain.UserActor(u), nil
		}
		t, err := s.Token(ctx, c.TokenID)
		if err != nil || t.UserID != u.ID {
			return domain.Actor{}, errors.Join(err, domain.ErrNotFound)
		}
		return domain.AgentActor(u, t), nil
	default:
		return domain.Actor{}, domain.ErrNotFound
	}
}

// ConfirmDownload stores that somebody wanted a download once more.
func (s *Store) ConfirmDownload(ctx context.Context, id int64, c Confirmer) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE downloads SET confirmed_type = ?, confirmed_user = ?, confirmed_token = ? WHERE id = ?`, c.Type, c.User, c.TokenID, id); err != nil {
		return fmt.Errorf("store: confirm download: %w", err)
	}
	return nil
}

// AddSearch stores a search together with the task that runs it. If the same is
// being looked for already, it returns that search and reports false. Searches in unseen
// do not count: whoever asks may not know about them.
func (s *Store) AddSearch(ctx context.Context, v Search, unseen []int64, task func(id int64) (domain.Task, error)) (id int64, fresh bool, err error) {
	skip, err := json.Marshal(append([]int64{}, unseen...))
	if err != nil {
		return 0, false, err
	}
	err = s.tx(ctx, func(q querier) error {
		titleID, ownID, err := anyTitle(ctx, q, v.Title)
		if err != nil {
			return err
		}
		err = q.QueryRowContext(ctx, `SELECT id FROM searches WHERE title_id IS ? AND own_id IS ? AND season = ? AND episode = ? AND purpose = ? AND file_id = ? AND concealed = ? AND term = ?
            AND unsure = 0 AND state IN ('queued', 'running', 'waiting') AND id NOT IN (SELECT value FROM json_each(?)) ORDER BY id DESC LIMIT 1`, titleID, ownID, v.Scope.Season, v.Scope.Episode, v.Purpose, v.FileID, v.Concealed, v.Term, string(skip)).Scan(&id)
		if err == nil {
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("store: find search: %w", err)
		}
		res, err := q.ExecContext(ctx, `INSERT INTO searches(title_id, own_id, season, episode, purpose, file_id, origin, user_id, agent, concealed, term, state, created_at)
            VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'queued', ?)`, titleID, ownID, v.Scope.Season, v.Scope.Episode, v.Purpose, v.FileID, v.Origin, nullID(v.UserID), v.Agent, v.Concealed, v.Term, stamp(time.Now()))
		if err != nil {
			return fmt.Errorf("store: save search: %w", err)
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		fresh = true
		t, err := task(id)
		if err != nil {
			return err
		}
		_, err = enqueueTask(ctx, q, t)
		return err
	})
	return id, fresh, err
}

const searchColumns = `q.id, q.season, q.episode, q.purpose, q.file_id, q.origin, COALESCE(q.user_id, 0), q.agent, q.concealed, q.state, q.problem, q.term, q.names, q.asked, q.report, q.created_at, q.finished_at, q.unsure,
    (SELECT COUNT(*) FROM releases r WHERE r.search_id = q.id), `

func (s *Store) searches(ctx context.Context, tail string, args ...any) ([]Search, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+searchColumns+anyTitleColumns+` FROM searches q`+anyTitleJoin("q")+tail, args...)
	if err != nil {
		return nil, fmt.Errorf("store: read searches: %w", err)
	}
	defer rows.Close()
	var out []Search
	for rows.Next() {
		var v Search
		var names, asked, report, created string
		var finished sql.NullString
		if v.Title, err = scanTitle(prefixedRow{rows, []any{&v.ID, &v.Scope.Season, &v.Scope.Episode, &v.Purpose, &v.FileID, &v.Origin, &v.UserID, &v.Agent, &v.Concealed,
			&v.State, &v.Problem, &v.Term, &names, &asked, &report, &created, &finished, &v.Unsure, &v.Found}}); err != nil {
			return nil, fmt.Errorf("store: read searches: %w", err)
		}
		if err := errors.Join(json.Unmarshal([]byte(report), &v.Report), json.Unmarshal([]byte(names), &v.Names), json.Unmarshal([]byte(asked), &v.Asked)); err != nil {
			return nil, fmt.Errorf("store: read searches: %w", err)
		}
		v.CreatedAt, _ = time.Parse(expiryLayout, created)
		v.FinishedAt = parseStamp(finished)
		out = append(out, v)
	}
	return out, rows.Err()
}

// Search returns one search, or domain.ErrNotFound.
func (s *Store) Search(ctx context.Context, id int64) (Search, error) {
	found, err := s.searches(ctx, `WHERE q.id = ?`, id)
	if err != nil {
		return Search{}, err
	}
	if len(found) == 0 {
		return Search{}, domain.ErrNotFound
	}
	return found[0], nil
}

// Searches returns the newest searches.
func (s *Store) Searches(ctx context.Context, limit int) ([]Search, error) {
	return s.searches(ctx, `ORDER BY q.id DESC LIMIT ?`, limit)
}

// OpenSearches returns the searches that are not over.
func (s *Store) OpenSearches(ctx context.Context) ([]Search, error) {
	return s.searches(ctx, `WHERE q.state IN ('queued', 'running', 'waiting') ORDER BY q.id`)
}

// SearchesOf returns the searches for one title, newest first.
func (s *Store) SearchesOf(ctx context.Context, kind string, tmdbID int64) ([]Search, error) {
	return s.searches(ctx, `WHERE `+ofTitle("q")+`ORDER BY q.id DESC LIMIT 100`, kind, tmdbID)
}

// SetSearch changes the state of a search that is not over yet.
func (s *Store) SetSearch(ctx context.Context, id int64, state domain.SearchState, problem string) error {
	var finished any
	if !state.Open() {
		finished = stamp(time.Now())
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE searches SET state = ?, problem = ?, finished_at = ? WHERE id = ? AND state IN ('queued', 'running', 'waiting')`, state, problem, finished, id); err != nil {
		return fmt.Errorf("store: save search: %w", err)
	}
	return nil
}

// TakeOverSearch assigns an open search of the application to a person and reports
// whether it was one.
func (s *Store) TakeOverSearch(ctx context.Context, id, userID int64) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE searches SET user_id = ? WHERE id = ? AND user_id IS NULL AND state IN ('queued', 'waiting')`, nullID(userID), id)
	if err != nil {
		return false, fmt.Errorf("store: take over search: %w", err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// FinishSearch stores the result of a search.
func (s *Store) FinishSearch(ctx context.Context, id int64, problem string, names, asked []string, report []SearchStep, hits []Hit) error {
	raw, err := json.Marshal(append([]SearchStep{}, report...))
	if err != nil {
		return err
	}
	rawNames, err := json.Marshal(append([]string{}, names...))
	if err != nil {
		return err
	}
	rawAsked, err := json.Marshal(append([]string{}, asked...))
	if err != nil {
		return err
	}
	return s.tx(ctx, func(q querier) error {
		res, err := q.ExecContext(ctx, `UPDATE searches SET state = 'done', problem = ?, names = ?, asked = ?, report = ?, finished_at = ? WHERE id = ? AND state IN ('queued', 'running', 'waiting')`,
			problem, string(rawNames), string(rawAsked), string(raw), stamp(time.Now()), id)
		if err != nil {
			return fmt.Errorf("store: finish search: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err // cancelled in the meantime
		}
		if _, err := q.ExecContext(ctx, `DELETE FROM releases WHERE search_id = ?`, id); err != nil {
			return fmt.Errorf("store: replace releases: %w", err)
		}
		return saveHits(ctx, q, id, hits)
	})
}

func saveHits(ctx context.Context, q querier, search int64, hits []Hit) error {
	for _, r := range hits {
		if _, err := q.ExecContext(ctx, `INSERT INTO releases(search_id, identity, name, indexer_id, indexer, size, grabs, by_id, by_term, published, link)
            VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
			search, r.Identity, r.Name, r.IndexerID, r.Indexer, r.Size, r.Grabs, r.ByID, r.ByTerm, stampOrNull(r.Published), r.Link); err != nil {
			return fmt.Errorf("store: save release: %w", err)
		}
	}
	return nil
}

const hitColumns = `id, search_id, identity, name, indexer_id, indexer, size, grabs, by_id, by_term, published, link`

func (s *Store) hits(ctx context.Context, tail string, args ...any) ([]Hit, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+hitColumns+` FROM releases `+tail, args...)
	if err != nil {
		return nil, fmt.Errorf("store: read releases: %w", err)
	}
	defer rows.Close()
	var out []Hit
	for rows.Next() {
		var r Hit
		var published sql.NullString
		if err := rows.Scan(&r.ID, &r.SearchID, &r.Identity, &r.Name, &r.IndexerID, &r.Indexer, &r.Size, &r.Grabs, &r.ByID, &r.ByTerm, &published, &r.Link); err != nil {
			return nil, fmt.Errorf("store: read releases: %w", err)
		}
		r.Published = parseStamp(published)
		out = append(out, r)
	}
	return out, rows.Err()
}

// Hits returns what a search has found.
func (s *Store) Hits(ctx context.Context, searchID int64) ([]Hit, error) {
	return s.hits(ctx, `WHERE search_id = ? ORDER BY id`, searchID)
}

// Hit returns one release, or domain.ErrNotFound.
func (s *Store) Hit(ctx context.Context, id int64) (Hit, error) {
	found, err := s.hits(ctx, `WHERE id = ?`, id)
	if err != nil {
		return Hit{}, err
	}
	if len(found) == 0 {
		return Hit{}, domain.ErrNotFound
	}
	return found[0], nil
}

// PurgeSearches deletes searches that ended before a point in time. What was found for gaps
// waits longer for a decision.
func (s *Store) PurgeSearches(ctx context.Context, before, gaps time.Time) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM searches WHERE state NOT IN ('queued', 'running', 'waiting') AND finished_at < CASE origin WHEN 'gap' THEN ?2 ELSE ?1 END`, stamp(before), stamp(gaps)); err != nil {
		return fmt.Errorf("store: purge searches: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM removals WHERE created_at < ?`, stamp(before)); err != nil {
		return fmt.Errorf("store: purge removals: %w", err)
	}
	return nil
}

var activeStates = func() string {
	names := make([]string, len(domain.DownloadsActive))
	for i, state := range domain.DownloadsActive {
		names[i] = "'" + string(state) + "'"
	}
	return "(" + strings.Join(names, ", ") + ")"
}()

// overlaps selects downloads that cover at least a part of season ?2 and episode ?3
// of title ?1.
const overlaps = `d.title_id IS ?1 AND d.own_id IS ?5 AND ((d.season = 0 AND d.episode = 0) OR (?2 = 0 AND ?3 = 0) OR (d.season = ?2 AND (d.episode = 0 OR ?3 = 0 OR d.episode = ?3)))`

// AddDownload stores a confirmed release together with the task that hands it over.
// If exactly this release is on its way already, it returns that download and
// reports false. ErrActive names another one for the same part of the title. Downloads in
// unseen do not count: whoever asks may not know about them.
func (s *Store) AddDownload(ctx context.Context, v Download, unseen []int64, task func(id int64) (domain.Task, error)) (id int64, fresh bool, err error) {
	defer s.loads.Add(1)
	skip, err := json.Marshal(append([]int64{}, unseen...))
	if err != nil {
		return 0, false, err
	}
	err = s.tx(ctx, func(q querier) error {
		titleID, ownID, err := anyTitle(ctx, q, v.Title)
		if err != nil {
			return err
		}
		err = q.QueryRowContext(ctx, `SELECT id FROM downloads WHERE identity = ? AND id NOT IN (SELECT value FROM json_each(?)) AND state IN `+activeStates, v.Identity, string(skip)).Scan(&id)
		if err == nil {
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("store: find download: %w", err)
		}
		err = q.QueryRowContext(ctx, `SELECT d.id FROM downloads d WHERE `+overlaps+` AND d.id NOT IN (SELECT value FROM json_each(?4)) AND d.state IN `+activeStates+` ORDER BY d.id LIMIT 1`, titleID, v.Scope.Season, v.Scope.Episode, string(skip), ownID).Scan(&id)
		if err == nil {
			return ErrActive
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("store: find download: %w", err)
		}
		now := stamp(time.Now())
		res, err := q.ExecContext(ctx, `INSERT INTO downloads(title_id, own_id, season, episode, purpose, file_id, identity, release, indexer_id, indexer, size, link, origin, user_id, agent, confirmed_type, confirmed_user, confirmed_token, concealed, unsure, state, created_at, updated_at)
            VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'waiting', ?, ?)`,
			titleID, ownID, v.Scope.Season, v.Scope.Episode, v.Purpose, v.FileID, v.Identity, v.Release, v.IndexerID, v.Indexer, v.Size, v.Link, v.Origin, nullID(v.UserID), v.Agent, v.Confirmed.Type, v.Confirmed.User, v.Confirmed.TokenID, v.Concealed, v.Unsure || (media.Own(v.Title.TMDBID) && ownID == nil), now, now)
		if err != nil {
			return fmt.Errorf("store: save download: %w", err)
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		fresh = true
		t, err := task(id)
		if err != nil {
			return err
		}
		_, err = enqueueTask(ctx, q, t)
		return err
	})
	return id, fresh, err
}

const downloadColumns = `d.id, d.season, d.episode, d.purpose, d.file_id, d.identity, d.release, d.indexer_id, d.indexer, d.size, d.link, d.origin, COALESCE(d.user_id, 0),
    COALESCE((SELECT CASE a.name WHEN '' THEN a.email ELSE a.name END FROM users a WHERE a.id = d.user_id), ''), d.agent, d.confirmed_type, d.confirmed_user, d.confirmed_token, d.concealed, d.unsure, d.state, d.problem, d.message, d.checks,
    d.job, d.known_jobs, d.category, d.percent, d.storage, EXISTS (SELECT 1 FROM download_files f WHERE f.download_id = d.id), d.created_at, d.submitted_at, d.finished_at, d.updated_at, `

func (s *Store) downloads(ctx context.Context, tail string, args ...any) ([]Download, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+downloadColumns+anyTitleColumns+` FROM downloads d`+anyTitleJoin("d")+tail, args...)
	if err != nil {
		return nil, fmt.Errorf("store: read downloads: %w", err)
	}
	defer rows.Close()
	var out []Download
	for rows.Next() {
		var v Download
		var known string
		var created, submitted, finished, updated sql.NullString
		if v.Title, err = scanTitle(prefixedRow{rows, []any{&v.ID, &v.Scope.Season, &v.Scope.Episode, &v.Purpose, &v.FileID, &v.Identity, &v.Release, &v.IndexerID, &v.Indexer, &v.Size, &v.Link,
			&v.Origin, &v.UserID, &v.User, &v.Agent, &v.Confirmed.Type, &v.Confirmed.User, &v.Confirmed.TokenID, &v.Concealed, &v.Unsure, &v.State, &v.Problem, &v.Message, &v.Checks, &v.Job, &known, &v.Category, &v.Percent, &v.Storage, &v.Loaded,
			&created, &submitted, &finished, &updated}}); err != nil {
			return nil, fmt.Errorf("store: read downloads: %w", err)
		}
		if err := json.Unmarshal([]byte(known), &v.KnownJobs); err != nil {
			return nil, fmt.Errorf("store: read downloads: %w", err)
		}
		v.CreatedAt, v.SubmittedAt, v.FinishedAt, v.UpdatedAt = parseStamp(created), parseStamp(submitted), parseStamp(finished), parseStamp(updated)
		out = append(out, v)
	}
	return out, rows.Err()
}

// Download returns one download, or domain.ErrNotFound.
func (s *Store) Download(ctx context.Context, id int64) (Download, error) {
	found, err := s.downloads(ctx, `WHERE d.id = ?`, id)
	if err != nil {
		return Download{}, err
	}
	if len(found) == 0 {
		return Download{}, domain.ErrNotFound
	}
	return found[0], nil
}

// Downloads returns the active downloads and the newest others.
func (s *Store) Downloads(ctx context.Context, limit int) ([]Download, error) {
	return s.downloads(ctx, `ORDER BY d.state IN `+activeStates+` DESC, d.id DESC LIMIT ?`, limit)
}

// ActiveDownloads returns the downloads that are still going on.
func (s *Store) ActiveDownloads(ctx context.Context) ([]Download, error) {
	return s.downloads(ctx, `WHERE d.state IN `+activeStates+` ORDER BY d.id`)
}

// DownloadsOf returns the downloads of one title, newest first.
func (s *Store) DownloadsOf(ctx context.Context, kind string, tmdbID int64) ([]Download, error) {
	return s.downloads(ctx, `WHERE `+ofTitle("d")+`ORDER BY d.id DESC LIMIT 200`, kind, tmdbID)
}

// DownloadsByIdentity returns the downloads of releases, newest first.
func (s *Store) DownloadsByIdentity(ctx context.Context, identities []string) ([]Download, error) {
	raw, err := json.Marshal(append([]string{}, identities...))
	if err != nil {
		return nil, err
	}
	return s.downloads(ctx, `WHERE d.identity IN (SELECT value FROM json_each(?)) ORDER BY d.id DESC`, string(raw))
}

// DownloadsByJob returns the downloads of jobs of SABnzbd.
func (s *Store) DownloadsByJob(ctx context.Context, jobs []string) ([]Download, error) {
	raw, err := json.Marshal(append([]string{}, jobs...))
	if err != nil {
		return nil, err
	}
	return s.downloads(ctx, `WHERE d.job <> '' AND d.job IN (SELECT value FROM json_each(?)) ORDER BY d.id DESC`, string(raw))
}

// DownloadJobs returns the downloads of all jobs SABnzbd was given.
func (s *Store) DownloadJobs(ctx context.Context) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT job, id FROM downloads WHERE job <> ''`)
	if err != nil {
		return nil, fmt.Errorf("store: read jobs: %w", err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var job string
		var id int64
		if err := rows.Scan(&job, &id); err != nil {
			return nil, fmt.Errorf("store: read jobs: %w", err)
		}
		out[job] = id
	}
	return out, rows.Err()
}

// DownloadChange says what is different about a download. Empty fields stay as they
// are, except for Problem and Message, which describe the new state.
type DownloadChange struct {
	State     domain.DownloadState
	Problem   string
	Message   string
	Job       string
	Category  string
	KnownJobs []string
	Percent   int // -1 to keep it
	Storage   string
	Checks    int // -1 to keep it
	Submitted bool
}

// MoveDownload changes a download if it is in one of the given states, and reports
// whether it was. Once the hand-over is over, the NZB file is deleted.
func (s *Store) MoveDownload(ctx context.Context, id int64, from []domain.DownloadState, c DownloadChange) (moved bool, err error) {
	states, err := json.Marshal(from)
	if err != nil {
		return false, err
	}
	var known any
	if c.KnownJobs != nil {
		raw, err := json.Marshal(c.KnownJobs)
		if err != nil {
			return false, err
		}
		known = string(raw)
	}
	now := stamp(time.Now())
	defer s.loads.Add(1)
	err = s.tx(ctx, func(q querier) error {
		var submitted, finished any
		if c.Submitted {
			submitted = now
		}
		if !c.State.Active() {
			finished = now
		}
		res, err := q.ExecContext(ctx, `UPDATE downloads SET state = ?1, problem = ?2, message = ?3, job = CASE ?4 WHEN '' THEN job ELSE ?4 END, category = CASE ?5 WHEN '' THEN category ELSE ?5 END,
            known_jobs = COALESCE(?6, known_jobs), percent = CASE ?7 WHEN -1 THEN percent ELSE ?7 END, storage = CASE ?8 WHEN '' THEN storage ELSE ?8 END,
            checks = CASE ?9 WHEN -1 THEN checks ELSE ?9 END, submitted_at = COALESCE(?10, submitted_at), finished_at = ?11, updated_at = ?12
            WHERE id = ?13 AND state IN (SELECT value FROM json_each(?14))`,
			c.State, c.Problem, c.Message, c.Job, c.Category, known, c.Percent, c.Storage, c.Checks, submitted, finished, now, id, string(states))
		if err != nil {
			return fmt.Errorf("store: save download: %w", duplicate(err))
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		moved = true
		if c.State.Submitted() || !c.State.Active() {
			if _, err := q.ExecContext(ctx, `DELETE FROM download_files WHERE download_id = ?`, id); err != nil {
				return fmt.Errorf("store: remove NZB file: %w", err)
			}
		}
		return nil
	})
	return moved, err
}

// SaveNZB keeps an NZB file until it is handed over.
func (s *Store) SaveNZB(ctx context.Context, id int64, data []byte) error {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO download_files(download_id, data) VALUES(?, ?) ON CONFLICT(download_id) DO UPDATE SET data = excluded.data`, id, data); err != nil {
		return fmt.Errorf("store: save NZB file: %w", err)
	}
	return nil
}

// NZB returns a stored NZB file, or nil.
func (s *Store) NZB(ctx context.Context, id int64) ([]byte, error) {
	var data []byte
	err := s.db.QueryRowContext(ctx, `SELECT data FROM download_files WHERE download_id = ?`, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: read NZB file: %w", err)
	}
	return data, nil
}

// Removal is what somebody was shown before deleting.
type Removal struct {
	ID        string
	Actor     string
	Items     json.RawMessage
	CreatedAt time.Time
}

// AddRemoval stores a preview.
func (s *Store) AddRemoval(ctx context.Context, r Removal) error {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO removals(id, actor, items, created_at) VALUES(?, ?, ?, ?)`, r.ID, r.Actor, string(r.Items), stamp(r.CreatedAt)); err != nil {
		return fmt.Errorf("store: save removal: %w", err)
	}
	return nil
}

// Removal returns a preview of the same actor that was not used yet and is not older
// than since, or domain.ErrNotFound.
func (s *Store) Removal(ctx context.Context, id, actor string, since time.Time) (Removal, error) {
	r := Removal{ID: id, Actor: actor}
	var items, created string
	err := s.db.QueryRowContext(ctx, `SELECT items, created_at FROM removals WHERE id = ? AND actor = ? AND used_at IS NULL AND created_at >= ?`, id, actor, stamp(since)).Scan(&items, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return r, domain.ErrNotFound
	}
	if err != nil {
		return r, fmt.Errorf("store: read removal: %w", err)
	}
	r.Items = json.RawMessage(items)
	r.CreatedAt, _ = time.Parse(expiryLayout, created)
	return r, nil
}

// UseRemoval marks a preview as used and reports whether it was free.
func (s *Store) UseRemoval(ctx context.Context, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE removals SET used_at = ? WHERE id = ? AND used_at IS NULL`, stamp(time.Now()), id)
	if err != nil {
		return false, fmt.Errorf("store: use removal: %w", err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// DownloadsVersion is different whenever something about downloads is, within this process.
func (s *Store) DownloadsVersion() uint64 { return s.loads.Load() }

// DownloadsSinceConcealed returns the oldest download only administrators may know about
// and everything after it, the oldest first, with as much as is needed to tell their
// files apart.
func (s *Store) DownloadsSinceConcealed(ctx context.Context) ([]Download, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, release, state, storage, concealed, created_at, COALESCE(finished_at, updated_at) FROM downloads WHERE id >= (SELECT MIN(id) FROM downloads WHERE concealed = 1) ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("store: concealed downloads: %w", err)
	}
	defer rows.Close()
	var out []Download
	for rows.Next() {
		var d Download
		var created, finished sql.NullString
		if err := rows.Scan(&d.ID, &d.Release, &d.State, &d.Storage, &d.Concealed, &created, &finished); err != nil {
			return nil, fmt.Errorf("store: concealed downloads: %w", err)
		}
		d.CreatedAt, d.FinishedAt = parseStamp(created), parseStamp(finished)
		out = append(out, d)
	}
	return out, rows.Err()
}
