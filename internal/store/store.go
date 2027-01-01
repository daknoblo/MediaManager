// Package store implements SQLite-backed persistence for scan runs and the
// gaps ("findings") discovered when comparing Jellyfin against TMDB.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/daknoblo/MediaManager/internal/media"
	_ "modernc.org/sqlite" // pure-Go SQLite driver (registered as "sqlite")
)

const timeLayout = time.RFC3339Nano

// Store wraps a SQLite database connection.
type Store struct {
	db   *sql.DB
	path string
	// inventory changes whenever a saved inventory or the virtual collection does.
	inventory atomic.Uint64
	// files changes whenever media folders or what is known about files does.
	files atomic.Uint64
	loads atomic.Uint64 // the same for downloads
}

// InventoryVersion identifies the state of the saved inventories within this
// process, so that readers can keep what they derived from it.
func (s *Store) InventoryVersion() uint64 { return s.inventory.Load() }

// Open opens (creating if needed) the SQLite database at path, applies pending
// migrations, and returns a ready-to-use Store.
func Open(path string) (*Store, error) {
	// synchronous(NORMAL) is the recommended durability level for WAL: it is
	// crash-safe and avoids an fsync per transaction. The negative cache_size is
	// a KiB budget (8 MiB), which keeps memory bounded regardless of page size.
	dsn := fmt.Sprintf("file:%s?"+
		"_pragma=busy_timeout(5000)"+
		"&_pragma=journal_mode(WAL)"+
		"&_pragma=synchronous(NORMAL)"+
		"&_pragma=foreign_keys(ON)"+
		"&_pragma=secure_delete(ON)"+ // a deleted history must not stay in the file
		"&_pragma=cache_size(-8000)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open: %w", err)
	}
	// SQLite: serialise access through a single connection to avoid lock
	// contention; keep it alive so the pragmas are not re-applied per query.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxIdleTime(0)
	db.SetConnMaxLifetime(0)
	s := &Store{db: db, path: path}
	migrations, err := loadMigrations(migrationsFS)
	if err == nil {
		err = s.migrate(migrations)
	}
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Path returns the database file path.
func (s *Store) Path() string { return s.path }

// Close releases the database connection.
func (s *Store) Close() error { return s.db.Close() }

// --- Key/value helpers ---

// SetKV stores or updates a key/value pair.
func (s *Store) SetKV(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `
        INSERT INTO kv(key, value, updated_at) VALUES(?, ?, ?)
        ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, value, time.Now().UTC().Format(timeLayout))
	if err != nil {
		return fmt.Errorf("store: set kv: %w", err)
	}
	return nil
}

// GetKV returns the value for key and whether it was found.
func (s *Store) GetKV(ctx context.Context, key string) (string, bool, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM kv WHERE key = ?`, key).Scan(&v)
	switch err {
	case nil:
		return v, true, nil
	case sql.ErrNoRows:
		return "", false, nil
	default:
		return "", false, fmt.Errorf("store: get kv: %w", err)
	}
}

// --- TMDB response cache ---

// TMDBCacheGet returns the cached payload for key, nil if there is none, and
// whether it is still fresh. A hit marks the entry as recently used, at most
// once a day, so the nightly cleanup can remove entries nothing asks for.
func (s *Store) TMDBCacheGet(ctx context.Context, key string) (payload []byte, fresh bool, err error) {
	var expires sql.NullString
	now := time.Now()
	err = s.db.QueryRowContext(ctx, `SELECT payload, expires_at FROM tmdb_cache WHERE cache_key = ?`, key).Scan(&payload, &expires)
	switch err {
	case nil:
		_, _ = s.db.ExecContext(ctx,
			`UPDATE tmdb_cache SET last_used_at = ? WHERE cache_key = ? AND (last_used_at IS NULL OR last_used_at < ?)`,
			now.UTC().Format(timeLayout), key, now.UTC().Add(-24*time.Hour).Format(timeLayout))
		return payload, now.Before(parseStamp(expires)), nil
	case sql.ErrNoRows:
		return nil, false, nil
	default:
		return nil, false, fmt.Errorf("store: tmdb cache get: %w", err)
	}
}

// TMDBCacheEntry reads a payload with its age, without marking it as used.
func (s *Store) TMDBCacheEntry(ctx context.Context, key string) (payload []byte, fetched time.Time, err error) {
	var at string
	err = s.db.QueryRowContext(ctx, `SELECT payload, fetched_at FROM tmdb_cache WHERE cache_key = ?`, key).Scan(&payload, &at)
	if err == sql.ErrNoRows {
		return nil, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("store: tmdb cache entry: %w", err)
	}
	fetched, _ = time.Parse(timeLayout, at)
	return payload, fetched, nil
}

// Combinations of filters are endless, so only the latest offers are kept.
const maxOffers = 2000

// TMDBCachePut stores or replaces the payload for key.
func (s *Store) TMDBCachePut(ctx context.Context, key string, payload []byte, ttl time.Duration) error {
	at := time.Now()
	now := at.UTC().Format(timeLayout)
	_, err := s.db.ExecContext(ctx, `
        INSERT INTO tmdb_cache(cache_key, payload, fetched_at, last_used_at, expires_at) VALUES(?, ?, ?, ?, ?)
        ON CONFLICT(cache_key) DO UPDATE SET payload = excluded.payload, fetched_at = excluded.fetched_at,
            last_used_at = excluded.last_used_at, expires_at = excluded.expires_at`,
		key, string(payload), now, now, stamp(at.Add(ttl)))
	if err != nil {
		return fmt.Errorf("store: tmdb cache put: %w", err)
	}
	if strings.HasPrefix(key, "/discover/") {
		return s.trimOffers(ctx, maxOffers)
	}
	return nil
}

func (s *Store) trimOffers(ctx context.Context, keep int) error {
	const offers = `FROM tmdb_cache WHERE cache_key >= '/discover/' AND cache_key < '/discover0'`
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) `+offers).Scan(&n)
	if err == nil && n > keep {
		// The saved times have no fixed length, so they cannot be compared as text.
		_, err = s.db.ExecContext(ctx, `DELETE FROM tmdb_cache WHERE cache_key IN (SELECT cache_key `+offers+` ORDER BY strftime('%Y-%m-%dT%H:%M:%f', fetched_at) DESC, rowid DESC LIMIT -1 OFFSET ?)`, keep*9/10)
	}
	if err != nil {
		return fmt.Errorf("store: trim cached offers: %w", err)
	}
	return nil
}

// TMDBCacheCount returns the number of cached TMDB entries.
func (s *Store) TMDBCacheCount(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM tmdb_cache`).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: tmdb cache count: %w", err)
	}
	return n, nil
}

// TMDBCachePrune deletes entries nobody asked for since cutoff and returns the
// number removed.
func (s *Store) TMDBCachePrune(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM tmdb_cache WHERE last_used_at IS NOT NULL AND last_used_at < ?`,
		cutoff.UTC().Format(timeLayout))
	if err != nil {
		return 0, fmt.Errorf("store: tmdb cache prune: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// --- Scan runs ---

// StartScanRun inserts a new run in the "running" state and returns its ID.
func (s *Store) StartScanRun(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO scan_runs(started_at, status) VALUES(?, ?)`,
		time.Now().UTC().Format(timeLayout), media.StatusRunning)
	if err != nil {
		return 0, fmt.Errorf("store: start scan run: %w", err)
	}
	return res.LastInsertId()
}

// FinishScanRun marks a run as completed (success or error) with summary counts.
func (s *Store) FinishScanRun(ctx context.Context, id int64, status, errMsg string, libs, items, missing int, summaries []media.LibrarySummary, titles []media.MediaStat, upcoming []media.UpcomingItem) error {
	var libsJSON, mediaJSON, upcomingJSON any
	if len(summaries) > 0 {
		if b, err := json.Marshal(summaries); err == nil {
			libsJSON = string(b)
		}
	}
	if len(titles) > 0 {
		if b, err := json.Marshal(titles); err == nil {
			mediaJSON = string(b)
		}
	}
	if len(upcoming) > 0 {
		if b, err := json.Marshal(upcoming); err == nil {
			upcomingJSON = string(b)
		}
	}
	_, err := s.db.ExecContext(ctx, `
        UPDATE scan_runs
        SET finished_at = ?, status = ?, error = ?, libraries_scanned = ?, items_scanned = ?, missing_count = ?, libraries_json = ?, media_json = ?, upcoming_json = ?
        WHERE id = ?`,
		time.Now().UTC().Format(timeLayout), status, nullString(errMsg), libs, items, missing, libsJSON, mediaJSON, upcomingJSON, id)
	if err != nil {
		return fmt.Errorf("store: finish scan run: %w", err)
	}
	return nil
}

// AddFindings bulk-inserts findings for a scan run within a transaction.
func (s *Store) AddFindings(ctx context.Context, runID int64, fs []media.Finding) error {
	if len(fs) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin findings tx: %w", err)
	}
	stmt, err := tx.PrepareContext(ctx, `
        INSERT INTO findings(scan_run_id, kind, media_type, library_id, library_name,
            title, tmdb_id, jellyfin_id, season_number, summary, details, created_at)
        VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("store: prepare findings: %w", err)
	}
	defer stmt.Close()
	now := time.Now().UTC().Format(timeLayout)
	for _, f := range fs {
		if _, err := stmt.ExecContext(ctx, runID, f.Kind, f.MediaType, f.LibraryID,
			f.LibraryName, f.Title, nullInt64(f.TMDBID), nullString(f.JellyfinID),
			nullIntPtr(f.SeasonNumber), f.Summary, nullString(f.Details), now); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("store: insert finding: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit findings: %w", err)
	}
	return nil
}

// LatestRun returns the most recent scan run regardless of status.
func (s *Store) LatestRun(ctx context.Context) (*media.ScanRun, error) {
	return s.queryRun(ctx, `SELECT id, started_at, finished_at, status, error,
        libraries_scanned, items_scanned, missing_count, libraries_json, media_json, upcoming_json, metadata_json
        FROM scan_runs ORDER BY id DESC LIMIT 1`)
}

// LatestSuccessfulRun returns the most recent successfully completed run.
func (s *Store) LatestSuccessfulRun(ctx context.Context) (*media.ScanRun, error) {
	return s.queryRun(ctx, `SELECT id, started_at, finished_at, status, error,
        libraries_scanned, items_scanned, missing_count, libraries_json, media_json, upcoming_json, metadata_json
        FROM scan_runs WHERE status = 'success' ORDER BY id DESC LIMIT 1`)
}

func (s *Store) queryRun(ctx context.Context, query string, args ...any) (*media.ScanRun, error) {
	row := s.db.QueryRowContext(ctx, query, args...)
	run, err := scanRunRow(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: query run: %w", err)
	}
	return run, nil
}

// FindingsForRun returns all findings for a given run, ordered by title.
func (s *Store) FindingsForRun(ctx context.Context, runID int64) ([]media.Finding, error) {
	rows, err := s.db.QueryContext(ctx, `
        SELECT id, scan_run_id, kind, media_type, library_id, library_name, title,
            tmdb_id, jellyfin_id, season_number, summary, details, created_at, provenance_json
        FROM findings WHERE scan_run_id = ?
        ORDER BY media_type, title, season_number`, runID)
	if err != nil {
		return nil, fmt.Errorf("store: query findings: %w", err)
	}
	defer rows.Close()

	var out []media.Finding
	for rows.Next() {
		var (
			f          media.Finding
			tmdbID     sql.NullInt64
			jellyfin   sql.NullString
			details    sql.NullString
			season     sql.NullInt64
			createdAt  string
			provenance sql.NullString
		)
		if err := rows.Scan(&f.ID, &f.ScanRunID, &f.Kind, &f.MediaType, &f.LibraryID,
			&f.LibraryName, &f.Title, &tmdbID, &jellyfin, &season, &f.Summary,
			&details, &createdAt, &provenance); err != nil {
			return nil, fmt.Errorf("store: scan finding: %w", err)
		}
		if tmdbID.Valid {
			f.TMDBID = tmdbID.Int64
		}
		if jellyfin.Valid {
			f.JellyfinID = jellyfin.String
		}
		if details.Valid {
			f.Details = details.String
		}
		if provenance.Valid {
			if err := json.Unmarshal([]byte(provenance.String), &f.Provenance); err != nil {
				return nil, err
			}
		}
		if season.Valid {
			n := int(season.Int64)
			f.SeasonNumber = &n
		}
		if t, perr := time.Parse(timeLayout, createdAt); perr == nil {
			f.CreatedAt = t
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// growthRuns selects the newest qualifying refresh of each day, so frequent
// scheduled scans neither crowd out older days nor grow without bound.
const growthRuns = `
        SELECT MAX(id) AS id FROM scan_runs
        WHERE status = 'success' AND finished_at IS NOT NULL
          AND json_extract(metadata_json, '$.basis') = 'owned-v1'
          AND json_extract(metadata_json, '$.mode') = 'refresh'
          AND COALESCE(json_extract(metadata_json, '$.inventoryIncomplete'), 0) = 0
        GROUP BY substr(finished_at, 1, 10)
        ORDER BY id DESC LIMIT ?`

// SuccessfulRunTotals returns the daily totals of up to limit days, oldest
// first.
func (s *Store) SuccessfulRunTotals(ctx context.Context, limit int) ([]media.RunTotals, error) {
	rows, err := s.db.QueryContext(ctx, `
        SELECT finished_at, items_scanned, missing_count
        FROM scan_runs WHERE id IN (`+growthRuns+`) ORDER BY id DESC`, limit)
	if err != nil {
		return nil, fmt.Errorf("store: run totals: %w", err)
	}
	defer rows.Close()
	var out []media.RunTotals
	for rows.Next() {
		var (
			finished string
			rt       media.RunTotals
		)
		if err := rows.Scan(&finished, &rt.ItemsScanned, &rt.MissingCount); err != nil {
			return nil, fmt.Errorf("store: run totals row: %w", err)
		}
		if ts, perr := time.Parse(timeLayout, finished); perr == nil {
			rt.FinishedAt = ts
		}
		out = append(out, rt)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.Reverse(out)
	return out, nil
}

// RecentRuns returns up to limit recent runs, newest first.
func (s *Store) RecentRuns(ctx context.Context, limit int) ([]media.ScanRun, error) {
	rows, err := s.db.QueryContext(ctx, `
        SELECT id, started_at, finished_at, status, error,
            libraries_scanned, items_scanned, missing_count, libraries_json, media_json, upcoming_json, metadata_json
        FROM scan_runs ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("store: recent runs: %w", err)
	}
	defer rows.Close()
	var out []media.ScanRun
	for rows.Next() {
		run, err := scanRunRow(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan run row: %w", err)
		}
		out = append(out, *run)
	}
	return out, rows.Err()
}

// ExportSyncState builds an exportable snapshot of the latest successful run.
func (s *Store) ExportSyncState(ctx context.Context) (media.SyncState, error) {
	state := media.SyncState{GeneratedAt: time.Now().UTC()}
	entries, revision, err := s.VirtualEntries(ctx)
	if err != nil {
		return state, err
	}
	state.WatchCollection, state.VirtualRevision = entries, revision
	run, err := s.LatestSuccessfulRun(ctx)
	if err != nil {
		return state, err
	}
	state.Run = run
	if run != nil {
		fs, ferr := s.FindingsForRun(ctx, run.ID)
		if ferr != nil {
			return state, ferr
		}
		state.Findings = fs
	}
	return state, nil
}

// PruneRuns bounds recent result snapshots and the daily refresh history
// independently. Recomputations cannot evict the growth measurement baseline.
func (s *Store) PruneRuns(ctx context.Context, keep int) error {
	if keep < 1 {
		keep = 1
	}
	_, err := s.db.ExecContext(ctx, `
        DELETE FROM scan_runs WHERE id NOT IN (
            SELECT id FROM scan_runs ORDER BY id DESC LIMIT ?
        ) AND id NOT IN (`+growthRuns+`)`, keep, keep)
	if err != nil {
		return fmt.Errorf("store: prune runs: %w", err)
	}
	return nil
}

// rowScanner abstracts *sql.Row and *sql.Rows for shared scanning.
type rowScanner interface {
	Scan(dest ...any) error
}

func scanRunRow(row rowScanner) (*media.ScanRun, error) {
	var (
		run           media.ScanRun
		startedAt     string
		finishedAt    sql.NullString
		errMsg        sql.NullString
		librariesJSON sql.NullString
		mediaJSON     sql.NullString
		upcomingJSON  sql.NullString
		metadataJSON  sql.NullString
	)
	if err := row.Scan(&run.ID, &startedAt, &finishedAt, &run.Status, &errMsg,
		&run.LibrariesScanned, &run.ItemsScanned, &run.MissingCount, &librariesJSON, &mediaJSON, &upcomingJSON, &metadataJSON); err != nil {
		return nil, err
	}
	if t, err := time.Parse(timeLayout, startedAt); err == nil {
		run.StartedAt = t
	}
	if finishedAt.Valid {
		if t, err := time.Parse(timeLayout, finishedAt.String); err == nil {
			run.FinishedAt = &t
		}
	}
	if errMsg.Valid {
		run.Error = errMsg.String
	}
	if metadataJSON.Valid {
		if err := json.Unmarshal([]byte(metadataJSON.String), &run.Metadata); err != nil {
			return nil, err
		}
	}
	if librariesJSON.Valid && librariesJSON.String != "" {
		_ = json.Unmarshal([]byte(librariesJSON.String), &run.Libraries)
	}
	if mediaJSON.Valid && mediaJSON.String != "" {
		_ = json.Unmarshal([]byte(mediaJSON.String), &run.Media)
	}
	if upcomingJSON.Valid && upcomingJSON.String != "" {
		_ = json.Unmarshal([]byte(upcomingJSON.String), &run.Upcoming)
	}
	return &run, nil
}

func nullString(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func nullInt64(v int64) any {
	if v == 0 {
		return nil
	}
	return v
}

func nullIntPtr(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}
