package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

// FilesVersion identifies the state of folders and files within this process, so
// that readers can keep what they derived from them.
func (s *Store) FilesVersion() uint64 { return s.files.Load() }

const folderColumns = `id, path, role, admin_only, created_at, scanned_at, attempted_at, problem`

func scanFolder(row rowScanner) (domain.Folder, error) {
	var f domain.Folder
	var created, scanned, attempted sql.NullString
	err := row.Scan(&f.ID, &f.Path, &f.Role, &f.AdminOnly, &created, &scanned, &attempted, &f.Problem)
	f.CreatedAt, f.ScannedAt, f.AttemptedAt = parseStamp(created), parseStamp(scanned), parseStamp(attempted)
	return f, err
}

// Folders returns the media folders in the order of their paths.
func (s *Store) Folders(ctx context.Context) ([]domain.Folder, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+folderColumns+` FROM folders ORDER BY path`)
	if err != nil {
		return nil, fmt.Errorf("store: read folders: %w", err)
	}
	defer rows.Close()
	var out []domain.Folder
	for rows.Next() {
		f, err := scanFolder(rows)
		if err != nil {
			return nil, fmt.Errorf("store: read folders: %w", err)
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// Folder returns one media folder, or nil.
func (s *Store) Folder(ctx context.Context, id int64) (*domain.Folder, error) {
	f, err := scanFolder(s.db.QueryRowContext(ctx, `SELECT `+folderColumns+` FROM folders WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: read folder: %w", err)
	}
	return &f, nil
}

// AddFolder stores a media folder if check accepts it next to the existing ones.
func (s *Store) AddFolder(ctx context.Context, f domain.Folder, check func([]domain.Folder) error) (int64, error) {
	defer s.files.Add(1)
	var id int64
	err := s.tx(ctx, func(q querier) error {
		rows, err := q.QueryContext(ctx, `SELECT `+folderColumns+` FROM folders`)
		if err != nil {
			return fmt.Errorf("store: read folders: %w", err)
		}
		defer rows.Close()
		var known []domain.Folder
		for rows.Next() {
			k, err := scanFolder(rows)
			if err != nil {
				return fmt.Errorf("store: read folders: %w", err)
			}
			known = append(known, k)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		if err := check(known); err != nil {
			return err
		}
		res, err := q.ExecContext(ctx, `INSERT INTO folders(path, role, admin_only, created_at) VALUES(?, ?, ?, ?)`, f.Path, f.Role, f.AdminOnly, stamp(time.Now()))
		if err != nil {
			return fmt.Errorf("store: add folder: %w", duplicate(err))
		}
		id, err = res.LastInsertId()
		return err
	})
	return id, err
}

// UpdateFolder changes what a folder is for and who may see it. With another role
// its files are read anew; in a folder for other files nothing stays assigned.
func (s *Store) UpdateFolder(ctx context.Context, id int64, role domain.FolderRole, adminOnly bool) error {
	defer s.files.Add(1)
	return s.tx(ctx, func(q querier) error {
		var old domain.FolderRole
		if err := q.QueryRowContext(ctx, `SELECT role FROM folders WHERE id = ?`, id).Scan(&old); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("store: read folder: %w", err)
		}
		if _, err := q.ExecContext(ctx, `UPDATE folders SET role = ?, admin_only = ? WHERE id = ?`, role, adminOnly, id); err != nil {
			return fmt.Errorf("store: change folder: %w", err)
		}
		if old == role {
			return nil
		}
		query := `UPDATE files SET parser = 0 WHERE folder_id = ?`
		if role == domain.RoleOther {
			query = `UPDATE files SET parser = 0, parsed = '{}', match = 'none', reason = '', title_id = NULL, own_id = NULL, season = 0, episodes = '[]' WHERE folder_id = ?`
		}
		if _, err := q.ExecContext(ctx, query, id); err != nil {
			return fmt.Errorf("store: change files of folder: %w", err)
		}
		return nil
	})
}

// RemoveFolder forgets a folder with everything known about its files. The files
// themselves are not touched.
func (s *Store) RemoveFolder(ctx context.Context, id int64) error {
	defer s.files.Add(1)
	return s.tx(ctx, func(q querier) error {
		var path string
		var hidden bool
		if err := q.QueryRowContext(ctx, `SELECT path, admin_only FROM folders WHERE id = ?`, id).Scan(&path, &hidden); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("store: read folder: %w", err)
		}
		if hidden {
			// Without the folder nobody knows any more that this was hidden.
			if _, err := q.ExecContext(ctx, `UPDATE file_plans AS p SET concealed = 1 WHERE `+concealedPlan); err != nil {
				return fmt.Errorf("store: conceal plans: %w", err)
			}
			if _, err := q.ExecContext(ctx, `UPDATE sort_decisions SET concealed = 1 WHERE mm_inside(source, ?1) OR mm_inside(target, ?1) OR mm_inside(found, ?1)`, path); err != nil {
				return fmt.Errorf("store: conceal decisions: %w", err)
			}
			// Without the folder nobody would know that its notes are for administrators.
			if _, err := q.ExecContext(ctx, `DELETE FROM folder_notes WHERE mm_inside(path || '/', ?1)`, path); err != nil {
				return fmt.Errorf("store: remove notes: %w", err)
			}
			if _, err := q.ExecContext(ctx, `DELETE FROM size_points WHERE place = ?`, path); err != nil {
				return fmt.Errorf("store: remove sizes: %w", err)
			}
			if _, err := q.ExecContext(ctx, `UPDATE imported_savings SET concealed = 1 WHERE place = ?1 OR instead = ?1`, path); err != nil {
				return fmt.Errorf("store: conceal savings: %w", err)
			}
		}
		// Nothing is to go there any more.
		if _, err := q.ExecContext(ctx, `UPDATE intake_items SET proposal = '{}', signature = CASE WHEN state IN ('done', 'kept') THEN signature ELSE '' END, state = CASE WHEN state IN ('review', 'certain') THEN 'waiting' ELSE state END
            WHERE EXISTS (SELECT 1 FROM json_each(proposal, '$.files') f WHERE mm_inside(json_extract(f.value, '$.target'), ?1))`, path); err != nil {
			return fmt.Errorf("store: forget targets: %w", err)
		}
		if _, err := q.ExecContext(ctx, `DELETE FROM folders WHERE id = ?`, id); err != nil {
			return fmt.Errorf("store: remove folder: %w", err)
		}
		return nil
	})
}

// KnownFile is what a scan has to know about a file it saw before.
type KnownFile struct {
	ID      int64
	Path    string
	Size    int64
	ModTime int64
	State   string
	Parser  int
}

// States of a stored file.
const (
	FilePresent     = "present"
	FileUnconfirmed = "unconfirmed"
	FileGone        = "gone"
)

// KnownFiles returns the stored files of a folder by path, also those that are
// gone.
func (s *Store) KnownFiles(ctx context.Context, folder int64) (map[string]KnownFile, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, path, size, mtime_ns, state, parser FROM files WHERE folder_id = ?`, folder)
	if err != nil {
		return nil, fmt.Errorf("store: read files: %w", err)
	}
	defer rows.Close()
	out := map[string]KnownFile{}
	for rows.Next() {
		var k KnownFile
		if err := rows.Scan(&k.ID, &k.Path, &k.Size, &k.ModTime, &k.State, &k.Parser); err != nil {
			return nil, fmt.Errorf("store: read files: %w", err)
		}
		out[k.Path] = k
	}
	return out, rows.Err()
}

// SeenFile is a file a scan came across.
type SeenFile struct {
	ID      int64 // 0 if it is new
	Path    string
	Size    int64
	ModTime int64
	Changed bool             // the content is different from what is stored
	Name    *domain.FileName // nil if the stored reading is current
}

// SaveSeen stores files a scan found. A new file with size, time and name of a
// known one was moved or copied: it does not have to be examined again.
func (s *Store) SaveSeen(ctx context.Context, folder domain.Folder, parser int, files []SeenFile) error {
	if len(files) == 0 {
		return nil
	}
	defer s.files.Add(1)
	now := stamp(time.Now())
	return s.tx(ctx, func(q querier) error {
		for _, f := range files {
			fresh := f.ID == 0 || f.Changed
			if f.ID == 0 {
				// It may have been sorted in since the scan began.
				if err := q.QueryRowContext(ctx, `INSERT INTO files(folder_id, path, size, mtime_ns, first_seen, last_seen) VALUES(?, ?, ?, ?, ?, ?)
                    ON CONFLICT(folder_id, path) DO UPDATE SET state = 'present', last_seen = excluded.last_seen,
                        first_seen = CASE WHEN state = 'gone' OR size <> excluded.size OR mtime_ns <> excluded.mtime_ns THEN excluded.first_seen ELSE first_seen END,
                        size = excluded.size, mtime_ns = excluded.mtime_ns RETURNING id`,
					folder.ID, f.Path, f.Size, f.ModTime, now, now).Scan(&f.ID); err != nil {
					return fmt.Errorf("store: save file: %w", err)
				}
			} else {
				query := `UPDATE files SET state = 'present', last_seen = ?1, size = ?2, mtime_ns = ?3 WHERE id = ?4`
				if f.Changed {
					// Something else at the same place has not been there for long.
					query = `UPDATE files SET state = 'present', last_seen = ?1, first_seen = ?1, size = ?2, mtime_ns = ?3, probe = '', probe_error = '', technical = '{}' WHERE id = ?4`
				}
				if _, err := q.ExecContext(ctx, query, now, f.Size, f.ModTime, f.ID); err != nil {
					return fmt.Errorf("store: save file: %w", err)
				}
			}
			if f.Name != nil {
				if err := saveName(ctx, q, f.ID, *f.Name, parser); err != nil {
					return err
				}
			}
			if fresh {
				if err := adopt(ctx, q, folder, f); err != nil {
					return err
				}
				if folder.Role != domain.RoleDownload {
					if err := inherit(ctx, q, folder.Path, f); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
}

// saveName stores what a name says. Decisions of a person stay.
func saveName(ctx context.Context, q querier, id int64, name domain.FileName, parser int) error {
	parsed, err := json.Marshal(name)
	if err != nil {
		return err
	}
	episodes, err := json.Marshal(append([]int{}, name.Episodes...))
	if err != nil {
		return err
	}
	match := domain.FileNew
	if !name.Kind.Main() {
		match = domain.FileUnneeded
	}
	if _, err := q.ExecContext(ctx, `UPDATE files SET parsed = ?1, parser = ?2,
            season = CASE WHEN match = 'manual' THEN season ELSE ?3 END, episodes = CASE WHEN match = 'manual' THEN episodes ELSE ?4 END,
            title_id = CASE WHEN match = 'manual' THEN title_id ELSE NULL END, own_id = CASE WHEN match = 'manual' THEN own_id ELSE NULL END, reason = CASE WHEN match IN ('manual', 'ignored') OR (match = 'review' AND reason = 'moved') THEN reason ELSE '' END,
            match = CASE WHEN match IN ('manual', 'ignored') OR (match = 'review' AND reason = 'moved') THEN match ELSE ?5 END WHERE id = ?6`,
		string(parsed), parser, max(name.Season, 0), string(episodes), match, id); err != nil {
		return fmt.Errorf("store: save name of file: %w", err)
	}
	return nil
}

// adopt takes over what is known about another file with the same content. What a person has
// decided only counts as long as the name says the same as before: whoever puts an episode
// into another season knows something else about it.
func adopt(ctx context.Context, q querier, folder domain.Folder, f SeenFile) error {
	if f.Size == 0 {
		return nil
	}
	rows, err := q.QueryContext(ctx, `SELECT id, path, CASE WHEN match = 'review' AND reason = 'moved' THEN 'asked' ELSE match END, mtime_ns = ?2 FROM files WHERE size = ?1 AND id <> ?3 AND (mtime_ns = ?2 OR match IN ('manual', 'ignored') OR (match = 'review' AND reason = 'moved')) ORDER BY mtime_ns = ?2 DESC, id DESC LIMIT 200`, f.Size, f.ModTime, f.ID)
	if err != nil {
		return fmt.Errorf("store: find moved file: %w", err)
	}
	defer rows.Close()
	var twin int64
	var match domain.FileMatch
	decided := false
	const asked = domain.FileMatch("asked") // somebody was to say which file it is and has not yet
	for rows.Next() {
		var id int64
		var name string
		var m domain.FileMatch
		var same bool
		if err := rows.Scan(&id, &name, &m, &same); err != nil {
			return fmt.Errorf("store: find moved file: %w", err)
		}
		switch {
		case path.Base(name) != path.Base(f.Path):
		case !same, m == asked && twin == 0:
			decided = true
		case twin == 0:
			twin, match = id, m
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	if twin == 0 || (decided && match != domain.FileManual && match != domain.FileIgnored) {
		// The same name and size, but another time: a copy of a file a person has decided about,
		// or just one that looks alike. Somebody has to say which.
		if decided && folder.Role.Library() {
			if _, err := q.ExecContext(ctx, `UPDATE files SET match = 'review', reason = 'moved' WHERE id = ? AND match = 'new'`, f.ID); err != nil {
				return fmt.Errorf("store: ask about a moved file: %w", err)
			}
		}
		if twin == 0 {
			return nil
		}
	}
	if _, err := q.ExecContext(ctx, `UPDATE files SET (probe, probe_error, probe_version, technical) = (SELECT probe, probe_error, probe_version, technical FROM files WHERE id = ?) WHERE id = ? AND probe = ''`, twin, f.ID); err != nil {
		return fmt.Errorf("store: adopt technical data: %w", err)
	}
	// A guess stays one, whatever the new place is called: it can be named after the guess.
	if _, err := q.ExecContext(ctx, `UPDATE files SET unsure = 1 WHERE id = ? AND EXISTS (SELECT 1 FROM files WHERE id = ? AND unsure = 1)`, f.ID, twin); err != nil {
		return fmt.Errorf("store: adopt a guess: %w", err)
	}
	keep := match == domain.FileIgnored
	if match == domain.FileManual {
		if keep, err = agrees(ctx, q, twin, f.ID); err != nil {
			return err
		}
	}
	if folder.Role != domain.RoleOther && keep {
		if _, err := q.ExecContext(ctx, `UPDATE files SET (match, reason, title_id, own_id, season, episodes, settled) = (SELECT match, reason, title_id, own_id, season, episodes, settled FROM files WHERE id = ?) WHERE id = ? AND match <> 'manual'`, twin, f.ID); err != nil {
			return fmt.Errorf("store: adopt assignment: %w", err)
		}
	}
	return nil
}

// agrees reports whether the name of a file still fits what a person has said about it at its
// old place. A directory that only got a tag or a season of what was decided says nothing new.
func agrees(ctx context.Context, q querier, old, fresh int64) (bool, error) {
	var season int
	var title int64
	var before, after []byte
	if err := q.QueryRowContext(ctx, `SELECT f.season, COALESCE(t.tmdb_id, 0), f.parsed, (SELECT parsed FROM files WHERE id = ?) FROM files f LEFT JOIN titles t ON t.id = f.title_id WHERE f.id = ?`, fresh, old).Scan(&season, &title, &before, &after); err != nil {
		return false, fmt.Errorf("store: compare names: %w", err)
	}
	var was, is domain.FileName
	if err := errors.Join(json.Unmarshal(before, &was), json.Unmarshal(after, &is)); err != nil {
		return false, fmt.Errorf("store: compare names: %w", err)
	}
	return slices.Equal(was.Episodes, is.Episodes) && (is.Season == was.Season || is.Season < 0 || is.Season == season) &&
		(is.TMDBID == 0 || is.TMDBID == was.TMDBID || is.TMDBID == title), nil
}

// MovedFile is a file that was brought to another place.
type MovedFile struct {
	From, To       int64 // folders
	Source, Target string
	Size, ModTime  int64
	Name           domain.FileName
	Parser         int
	Title          *media.Title // nil if nothing is known
	Season         int
	Episodes       []int
	Match          domain.FileMatch
	Unsure         bool
	Tech           *domain.Technical // nil if it was not examined
	Probe          int               // version that examined it
}

// FileMoved keeps what is known about a file when it gets another place.
func (s *Store) FileMoved(ctx context.Context, m MovedFile) error {
	defer s.files.Add(1)
	now := stamp(time.Now())
	return s.tx(ctx, func(q querier) error {
		var id int64
		err := q.QueryRowContext(ctx, `SELECT id FROM files WHERE folder_id = ? AND path = ?`, m.To, m.Target).Scan(&id)
		switch {
		case err == nil:
			// Something of this name was there earlier.
			if _, err := q.ExecContext(ctx, `UPDATE files SET state = 'gone', last_seen = ? WHERE folder_id = ? AND path = ?`, now, m.From, m.Source); err != nil {
				return fmt.Errorf("store: move file: %w", err)
			}
			if _, err := q.ExecContext(ctx, `UPDATE files SET probe = '', probe_error = '', technical = '{}', match = 'new' WHERE id = ? AND (size <> ? OR mtime_ns <> ?)`, id, m.Size, m.ModTime); err != nil {
				return fmt.Errorf("store: move file: %w", err)
			}
			if _, err := q.ExecContext(ctx, `UPDATE files SET (probe, probe_error, probe_version, technical) = (SELECT probe, probe_error, probe_version, technical FROM files o WHERE o.folder_id = ?1 AND o.path = ?2)
                WHERE id = ?3 AND probe = '' AND EXISTS (SELECT 1 FROM files o WHERE o.folder_id = ?1 AND o.path = ?2 AND o.size = ?4 AND o.probe = 'ok')`, m.From, m.Source, id, m.Size); err != nil {
				return fmt.Errorf("store: move file: %w", err)
			}
		case errors.Is(err, sql.ErrNoRows):
			err = q.QueryRowContext(ctx, `UPDATE files SET folder_id = ?, path = ? WHERE folder_id = ? AND path = ? RETURNING id`, m.To, m.Target, m.From, m.Source).Scan(&id)
			if errors.Is(err, sql.ErrNoRows) {
				err = q.QueryRowContext(ctx, `INSERT INTO files(folder_id, path, size, mtime_ns, first_seen, last_seen) VALUES(?, ?, ?, ?, ?, ?) RETURNING id`, m.To, m.Target, m.Size, m.ModTime, now, now).Scan(&id)
			}
			if err != nil {
				return fmt.Errorf("store: move file: %w", err)
			}
		default:
			return fmt.Errorf("store: move file: %w", err)
		}
		if _, err := q.ExecContext(ctx, `UPDATE files SET state = 'present', last_seen = ?, size = ?, mtime_ns = ? WHERE id = ?`, now, m.Size, m.ModTime, id); err != nil {
			return fmt.Errorf("store: move file: %w", err)
		}
		if err := saveName(ctx, q, id, m.Name, m.Parser); err != nil {
			return err
		}
		if err := adopt(ctx, q, domain.Folder{ID: m.To}, SeenFile{ID: id, Path: m.Target, Size: m.Size, ModTime: m.ModTime}); err != nil {
			return err
		}
		if m.Tech != nil {
			tech, err := json.Marshal(m.Tech)
			if err != nil {
				return err
			}
			if _, err := q.ExecContext(ctx, `UPDATE files SET probe = 'ok', probe_error = '', probe_version = ?, technical = ? WHERE id = ?`, m.Probe, string(tech), id); err != nil {
				return fmt.Errorf("store: move file: %w", err)
			}
		}
		if m.Title == nil {
			return nil
		}
		title, own, err := titleRef(ctx, q, *m.Title)
		if err != nil {
			return err
		}
		if media.Own(m.Title.TMDBID) && own == nil {
			m.Unsure = true // it was connected with a title of TMDB since the plan was made
		}
		episodes, err := json.Marshal(append([]int{}, m.Episodes...))
		if err != nil {
			return err
		}
		settled := ""
		if m.Match == domain.FileManual {
			settled = m.Target // whoever chose the title has seen where it goes
		}
		if _, err := q.ExecContext(ctx, `UPDATE files SET match = ?, reason = '', title_id = ?, own_id = ?, season = ?, episodes = ?, settled = ?, unsure = ? WHERE id = ?`, m.Match, title, own, m.Season, string(episodes), settled, m.Unsure, id); err != nil {
			return fmt.Errorf("store: move file: %w", err)
		}
		if err := keepDoubt(ctx, q, id); err != nil {
			return err
		}
		return settleOwn(ctx, q, id)
	})
}

// FileGone records that a file was deleted.
func (s *Store) FileGone(ctx context.Context, folder int64, path string) error {
	defer s.files.Add(1)
	if _, err := s.db.ExecContext(ctx, `UPDATE files SET state = 'gone', last_seen = ? WHERE folder_id = ? AND path = ?`, stamp(time.Now()), folder, path); err != nil {
		return fmt.Errorf("store: forget file: %w", err)
	}
	return nil
}

// BeginScan notes that the files of a folder are being listed, until ConcludeScan.
func (s *Store) BeginScan(ctx context.Context, folder int64) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE folders SET unfinished = 1 WHERE id = ?`, folder); err != nil {
		return fmt.Errorf("store: begin scan: %w", err)
	}
	return nil
}

// ConcludeScan records what a scan says about files it did not come across, and
// how it went. Only a complete scan moves the date of the folder.
func (s *Store) ConcludeScan(ctx context.Context, folder int64, gone, doubtful []int64, problem string) error {
	defer s.files.Add(1)
	now := stamp(time.Now())
	return s.tx(ctx, func(q querier) error {
		for state, ids := range map[string][]int64{FileGone: gone, FileUnconfirmed: doubtful} {
			list, err := json.Marshal(append([]int64{}, ids...))
			if err != nil {
				return err
			}
			if _, err := q.ExecContext(ctx, `UPDATE files SET state = ?1, last_seen = CASE WHEN ?1 = 'gone' THEN ?4 ELSE last_seen END
                WHERE folder_id = ?2 AND state <> 'gone' AND id IN (SELECT value FROM json_each(?3))`, state, folder, string(list), now); err != nil {
				return fmt.Errorf("store: mark missing files: %w", err)
			}
		}
		if _, err := q.ExecContext(ctx, `UPDATE folders SET attempted_at = ?1, problem = ?2, unfinished = 0, scanned_at = CASE WHEN ?2 = '' THEN ?1 ELSE scanned_at END WHERE id = ?3`, now, problem, folder); err != nil {
			return fmt.Errorf("store: conclude scan: %w", err)
		}
		return nil
	})
}

// DropUnconfirmed forgets files of a folder nobody could confirm, because a person
// knows that they are gone. It returns how many there were.
func (s *Store) DropUnconfirmed(ctx context.Context, folder int64) (int, error) {
	defer s.files.Add(1)
	n := 0
	err := s.tx(ctx, func(q querier) error {
		res, err := q.ExecContext(ctx, `UPDATE files SET state = 'gone', last_seen = ? WHERE folder_id = ? AND state = 'unconfirmed'`, stamp(time.Now()), folder)
		if err != nil {
			return fmt.Errorf("store: forget files: %w", err)
		}
		dropped, err := res.RowsAffected()
		if err != nil {
			return err
		}
		n = int(dropped)
		_, err = q.ExecContext(ctx, `UPDATE folders SET problem = '' WHERE id = ?`, folder)
		return err
	})
	return n, err
}

// PurgeGone deletes what is known about files that have been gone since cutoff,
// and old answers of the language model.
func (s *Store) PurgeGone(ctx context.Context, cutoff time.Time) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM files WHERE state = 'gone' AND last_seen < ?`, stamp(cutoff)); err != nil {
		return fmt.Errorf("store: delete gone files: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM quality_advice WHERE created_at < ?`, stamp(cutoff.AddDate(-1, 0, 0))); err != nil {
		return fmt.Errorf("store: delete old answers: %w", err)
	}
	return purgeOwn(ctx, s.db, cutoff)
}

// Unexamined is a file whose technical data is missing or outdated.
type Unexamined struct {
	ID      int64
	Path    string
	Size    int64
	ModTime int64
}

// Unexamined returns the files of a folder that have to be examined.
func (s *Store) Unexamined(ctx context.Context, folder int64, version int) ([]Unexamined, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, path, size, mtime_ns FROM files WHERE folder_id = ? AND state = 'present' AND (probe IN ('', 'retry') OR probe_version < ?) ORDER BY id`, folder, version)
	if err != nil {
		return nil, fmt.Errorf("store: find unexamined files: %w", err)
	}
	defer rows.Close()
	var out []Unexamined
	for rows.Next() {
		var u Unexamined
		if err := rows.Scan(&u.ID, &u.Path, &u.Size, &u.ModTime); err != nil {
			return nil, fmt.Errorf("store: find unexamined files: %w", err)
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// SaveTechnical stores the result of an examination, unless the file has changed
// in the meantime.
func (s *Store) SaveTechnical(ctx context.Context, u Unexamined, state domain.ProbeState, reason string, version int, tech domain.Technical) error {
	defer s.files.Add(1)
	data, err := json.Marshal(tech)
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE files SET probe = ?, probe_error = ?, probe_version = ?, technical = ? WHERE id = ? AND size = ? AND mtime_ns = ?`,
		state, reason, version, string(data), u.ID, u.Size, u.ModTime); err != nil {
		return fmt.Errorf("store: save technical data: %w", err)
	}
	return nil
}

const fileColumns = `f.id, f.folder_id, d.path, d.role, d.admin_only, f.path, f.size, f.mtime_ns, f.first_seen, f.last_seen, f.state = 'present', f.parser, f.parsed, f.match, f.reason,
    COALESCE(t.kind, o.kind, ''), COALESCE(t.tmdb_id, -o.id, 0), COALESCE(t.name, o.name, ''), COALESCE(t.year, o.year, 0), COALESCE(t.name_original, ''), COALESCE(t.poster, ''), COALESCE(t.runtime, 0), f.season, f.episodes, f.probe, f.probe_error, f.technical, f.settled, f.unsure`

const fileFrom = ` FROM files f JOIN folders d ON d.id = f.folder_id LEFT JOIN titles t ON t.id = f.title_id LEFT JOIN own_titles o ON o.id = f.own_id WHERE f.state <> 'gone' `

func scanFile(row rowScanner) (*domain.File, error) {
	var f domain.File
	var modified int64
	var first, last sql.NullString
	var parsed, episodes, technical []byte
	if err := row.Scan(&f.ID, &f.FolderID, &f.Folder, &f.Role, &f.AdminOnly, &f.Path, &f.Size, &modified, &first, &last, &f.Confirmed, &f.Parser, &parsed, &f.Match, &f.Reason,
		&f.TitleKind, &f.TMDBID, &f.TitleName, &f.TitleYear, &f.TitleOriginal, &f.Poster, &f.Runtime, &f.Season, &episodes, &f.Probe, &f.ProbeError, &technical, &f.Settled, &f.Unsure); err != nil {
		return nil, err
	}
	f.ModTime, f.FirstSeen, f.LastSeen = time.Unix(0, modified), parseStamp(first), parseStamp(last)
	return &f, errors.Join(json.Unmarshal(parsed, &f.Name), json.Unmarshal(episodes, &f.Episodes), json.Unmarshal(technical, &f.Tech))
}

func (s *Store) readFiles(ctx context.Context, where string, args ...any) ([]*domain.File, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+fileColumns+fileFrom+where, args...)
	if err != nil {
		return nil, fmt.Errorf("store: read files: %w", err)
	}
	defer rows.Close()
	var out []*domain.File
	for rows.Next() {
		f, err := scanFile(rows)
		if err != nil {
			return nil, fmt.Errorf("store: read files: %w", err)
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// Files returns all files that are not gone, also those only administrators may
// see: callers have to filter them.
func (s *Store) Files(ctx context.Context) ([]*domain.File, error) {
	files, err := s.readFiles(ctx, `ORDER BY d.path, f.path`)
	if err != nil {
		return nil, err
	}
	return s.withOrigins(ctx, files)
}

func (s *Store) withOrigins(ctx context.Context, files []*domain.File) ([]*domain.File, error) {
	origins, err := s.Origins(ctx)
	if err != nil || len(origins.places) == 0 {
		return files, err
	}
	folders, err := s.Folders(ctx)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		for _, at := range origins.Of(f.Folder+"/"+f.Path, f.Size, f.ModTime.UnixNano()) {
			// That a download folder is called like a year says nothing about what is in it.
			for _, d := range folders {
				if len(at) > len(d.Path) && at[len(d.Path)] == '/' && placeKey(at[:len(d.Path)]) == placeKey(d.Path) {
					at = at[len(d.Path)+1:]
					break
				}
			}
			f.Origins = append(f.Origins, at)
		}
	}
	return files, nil
}

// FileAt returns what is known about the file at a place below the root, or nil.
func (s *Store) FileAt(ctx context.Context, at string) (*domain.File, error) {
	files, err := s.readFiles(ctx, `AND f.path = substr(?1, length(d.path) + 2) AND ?1 = d.path || '/' || f.path`, at)
	if err != nil || len(files) == 0 {
		return nil, err
	}
	if files, err = s.withOrigins(ctx, files[:1]); err != nil {
		return nil, err
	}
	return files[0], nil
}

// UnsureFiles returns the files of a folder whose title is the best known one of several.
func (s *Store) UnsureFiles(ctx context.Context, folder int64) ([]*domain.File, error) {
	files, err := s.readFiles(ctx, `AND f.unsure = 1 AND f.match = 'found' AND f.folder_id = ? ORDER BY f.path`, folder)
	if err != nil || len(files) == 0 {
		return nil, err
	}
	return s.withOrigins(ctx, files)
}

// Reassure notes that the titles of these files are certain.
func (s *Store) Reassure(ctx context.Context, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	defer s.files.Add(1)
	list, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE files SET unsure = 0 WHERE match = 'found' AND id IN (SELECT value FROM json_each(?))`, string(list)); err != nil {
		return fmt.Errorf("store: note certain titles: %w", err)
	}
	return nil
}

// waiting are files without a title. Those nothing fitting was found for because of the year
// belong to them: whoever named another title may have been corrected since.
const waiting = `(match = 'new' OR (match = 'review' AND reason = 'otherYear'))`

// UnmatchedFiles returns the files of a folder that wait for a title.
func (s *Store) UnmatchedFiles(ctx context.Context, folder int64) ([]*domain.File, error) {
	files, err := s.readFiles(ctx, `AND f.id IN (SELECT id FROM files WHERE `+waiting+`) AND d.role <> 'other' AND f.folder_id = ? ORDER BY f.path`, folder)
	if err != nil || len(files) == 0 {
		return nil, err
	}
	return s.withOrigins(ctx, files)
}

// AssignFound assigns files automatically. With a reason a person has to look at
// them, even if the title is known. Files a person has decided about in the
// meantime stay as they are.
func (s *Store) AssignFound(ctx context.Context, ids []int64, title *media.Title, reason string) error {
	defer s.files.Add(1)
	list, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	return s.tx(ctx, func(q querier) error {
		var target, own any
		state, unsure := domain.FileReview, title != nil && reason == domain.DoubtPopular
		if unsure {
			reason = ""
		}
		if title != nil {
			var err error
			if target, own, err = titleRef(ctx, q, *title); err != nil {
				return err
			}
			switch reason {
			case "":
				state = domain.FileFound
			case domain.DoubtConnected:
				state, unsure, reason = domain.FileManual, true, ""
			}
		}
		if _, err := q.ExecContext(ctx, `UPDATE files SET match = ?1, settled = CASE ?1 WHEN 'manual' THEN path ELSE settled END, reason = ?, title_id = ?, own_id = ?, unsure = MAX(unsure, ?) WHERE `+waiting+` AND id IN (SELECT value FROM json_each(?))
            AND folder_id IN (SELECT id FROM folders WHERE role <> 'other')`, state, reason, target, own, unsure, string(list)); err != nil {
			return fmt.Errorf("store: assign files: %w", err)
		}
		return nil
	})
}

// Assignment is what a person says a file is. Without a title it is none.
type Assignment struct {
	FileID   int64
	Season   int
	Episodes []int
}

// AssignFiles records decisions of a person.
func (s *Store) AssignFiles(ctx context.Context, title *media.Title, files []Assignment) error {
	defer s.files.Add(1)
	return s.tx(ctx, func(q querier) error {
		var target, own any
		state := domain.FileIgnored
		if title != nil {
			var err error
			if target, own, err = titleRef(ctx, q, *title); err != nil {
				return err
			}
			state = domain.FileManual
		}
		for _, a := range files {
			episodes, err := json.Marshal(append([]int{}, a.Episodes...))
			if err != nil {
				return err
			}
			if _, err := q.ExecContext(ctx, `UPDATE files SET match = ?, reason = '', title_id = ?, own_id = ?, season = ?, episodes = ?, settled = path, unsure = 0 WHERE id = ? AND folder_id IN (SELECT id FROM folders WHERE role <> 'other')`,
				state, target, own, a.Season, string(episodes), a.FileID); err != nil {
				return fmt.Errorf("store: assign file: %w", err)
			}
			if err := settleOwn(ctx, q, a.FileID); err != nil {
				return err
			}
		}
		return nil
	})
}

// ForgetAssignment has files looked at again as if nobody had decided.
func (s *Store) ForgetAssignment(ctx context.Context, ids []int64) error {
	defer s.files.Add(1)
	list, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	// The next scan reads the name again.
	if _, err := s.db.ExecContext(ctx, `UPDATE files SET match = 'new', reason = '', title_id = NULL, own_id = NULL, parser = 0, settled = '', unsure = 0 WHERE id IN (SELECT value FROM json_each(?))
        AND folder_id IN (SELECT id FROM folders WHERE role <> 'other')`, string(list)); err != nil {
		return fmt.Errorf("store: forget assignment: %w", err)
	}
	return nil
}

// ForgetPlace has the file at a place below the root looked at again as if nobody had decided.
func (s *Store) ForgetPlace(ctx context.Context, at string) error {
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT f.id FROM files f JOIN folders d ON d.id = f.folder_id WHERE d.path || '/' || f.path = ?`, at).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("store: forget assignment: %w", err)
	}
	return s.ForgetAssignment(ctx, []int64{id})
}

// ForgetFound has automatic assignments looked for again. Nothing else about the files
// changes, and those of a person stay.
func (s *Store) ForgetFound(ctx context.Context, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	defer s.files.Add(1)
	list, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE files SET match = 'new', reason = '', title_id = NULL, own_id = NULL WHERE match IN ('found', 'review') AND id IN (SELECT value FROM json_each(?))`, string(list)); err != nil {
		return fmt.Errorf("store: forget assignment: %w", err)
	}
	return nil
}

// RetryDoubtful has files looked at again that TMDB or ffprobe could not explain.
func (s *Store) RetryDoubtful(ctx context.Context, folder int64) error {
	defer s.files.Add(1)
	if _, err := s.db.ExecContext(ctx, `UPDATE files SET match = CASE WHEN match = 'review' AND reason IN ('unknown', 'ambiguous') THEN 'new' ELSE match END,
        probe = CASE WHEN probe = 'failed' THEN '' ELSE probe END WHERE folder_id = ?`, folder); err != nil {
		return fmt.Errorf("store: retry files: %w", err)
	}
	return nil
}

// InventorySetting returns a stored value, or an empty string.
func (s *Store) InventorySetting(ctx context.Context, key string) (string, error) {
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM inventory_settings WHERE key = ?`, key).Scan(&value)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("store: read inventory setting: %w", err)
	}
	return value, nil
}

// SetInventorySetting stores a value.
func (s *Store) SetInventorySetting(ctx context.Context, key, value string) error {
	defer s.files.Add(1)
	if _, err := s.db.ExecContext(ctx, `INSERT INTO inventory_settings(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value); err != nil {
		return fmt.Errorf("store: save inventory setting: %w", err)
	}
	return nil
}

// Advice is the answer of a language model about versions of a title.
type Advice struct {
	State  string // "asked", "done" or "failed"
	FileID int64  // 0 if it has no preference
	Reason string
	At     time.Time
}

// States of an advice.
const (
	AdviceAsked  = "asked"
	AdviceDone   = "done"
	AdviceFailed = "failed"
)

// Advice returns the answers for some questions by signature.
func (s *Store) Advice(ctx context.Context, signatures []string) (map[string]Advice, error) {
	list, err := json.Marshal(append([]string{}, signatures...))
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT signature, state, file_id, reason, created_at FROM quality_advice WHERE signature IN (SELECT value FROM json_each(?))`, string(list))
	if err != nil {
		return nil, fmt.Errorf("store: read answers: %w", err)
	}
	defer rows.Close()
	out := map[string]Advice{}
	for rows.Next() {
		var signature string
		var a Advice
		var at sql.NullString
		if err := rows.Scan(&signature, &a.State, &a.FileID, &a.Reason, &at); err != nil {
			return nil, fmt.Errorf("store: read answers: %w", err)
		}
		a.At = parseStamp(at)
		out[signature] = a
	}
	return out, rows.Err()
}

// SaveAdvice stores the state of a question.
func (s *Store) SaveAdvice(ctx context.Context, signature string, a Advice) error {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO quality_advice(signature, state, file_id, reason, created_at) VALUES(?, ?, ?, ?, ?)
        ON CONFLICT(signature) DO UPDATE SET state = excluded.state, file_id = excluded.file_id, reason = excluded.reason, created_at = excluded.created_at`,
		signature, a.State, a.FileID, a.Reason, stamp(time.Now())); err != nil {
		return fmt.Errorf("store: save answer: %w", err)
	}
	return nil
}
