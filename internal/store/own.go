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
	"github.com/daknoblo/MediaManager/internal/naming"
)

const ownColumns = `o.id, o.kind, o.docs, o.name, o.year, COALESCE(t.kind, ''), COALESCE(t.tmdb_id, 0), COALESCE(t.name, ''), COALESCE(t.year, 0)`

const ownFrom = ` FROM own_titles o LEFT JOIN titles t ON t.id = o.title_id `

// scanOwn returns a title TMDB does not know, or the one it was connected with.
func scanOwn(row rowScanner) (own, linked media.Title, err error) {
	var id int64
	err = row.Scan(&id, &own.Kind, &own.Docs, &own.Name, &own.Year, &linked.Kind, &linked.TMDBID, &linked.Name, &linked.Year)
	own.TMDBID = -id
	return own, linked, err
}

// AddOwnTitle stores a title TMDB does not know and returns it with its number.
// concealed is set if it is about something only administrators may know about.
func (s *Store) AddOwnTitle(ctx context.Context, t media.Title, concealed bool) (media.Title, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO own_titles(kind, docs, name, year, concealed, created_at) VALUES(?, ?, ?, ?, ?, ?)`, t.Kind, t.Docs, t.Name, t.Year, concealed, stamp(time.Now()))
	if err != nil {
		return t, fmt.Errorf("store: add own title: %w", err)
	}
	id, err := res.LastInsertId()
	t.TMDBID = -id
	return t, err
}

// OwnTitle returns a title by its negative number, or nil. If it was connected with a title of
// TMDB since, that one is returned.
func (s *Store) OwnTitle(ctx context.Context, id int64) (*media.Title, error) {
	own, linked, err := scanOwn(s.db.QueryRowContext(ctx, `SELECT `+ownColumns+ownFrom+`WHERE o.id = ?`, -id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: read own title: %w", err)
	}
	if linked.TMDBID > 0 {
		if full, err := s.Title(ctx, linked.Kind, linked.TMDBID, UseNone); err != nil || full != nil {
			return full, err
		}
		return &linked, nil
	}
	return &own, nil
}

// OwnTitle is a title TMDB does not know.
type OwnTitle struct {
	media.Title
	// Concealed is set if it was named for something only administrators may know about, and
	// nothing everybody may see has it.
	Concealed bool
}

// OwnTitles returns all titles TMDB does not know, without those that were connected.
func (s *Store) OwnTitles(ctx context.Context) ([]OwnTitle, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+ownColumns+`, o.concealed = 1 AND NOT EXISTS (SELECT 1 FROM files f JOIN folders d ON d.id = f.folder_id
        WHERE f.own_id = o.id AND f.state <> 'gone' AND d.admin_only = 0 AND d.role IN ('movies', 'series', 'docs'))`+ownFrom+`WHERE o.title_id IS NULL ORDER BY o.id`)
	if err != nil {
		return nil, fmt.Errorf("store: read own titles: %w", err)
	}
	defer rows.Close()
	var out []OwnTitle
	for rows.Next() {
		var concealed bool
		own, _, err := scanOwn(andMore{rows, &concealed})
		if err != nil {
			return nil, fmt.Errorf("store: read own titles: %w", err)
		}
		out = append(out, OwnTitle{own, concealed})
	}
	return out, rows.Err()
}

// OwnPlaces are directories and files that belong to titles a person has named. A file without
// a title belongs to none, whatever lies beside it.
type OwnPlaces map[string]media.Title

// OwnPlaces returns them with their titles, those of TMDB for the ones that were connected.
func (s *Store) OwnPlaces(ctx context.Context) (OwnPlaces, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+ownColumns+`, p.place`+ownFrom+`JOIN own_places p ON p.own_id = o.id`)
	if err != nil {
		return nil, fmt.Errorf("store: read own places: %w", err)
	}
	defer rows.Close()
	out := OwnPlaces{}
	for rows.Next() {
		var place string
		own, linked, err := scanOwn(andMore{rows, &place})
		if err != nil {
			return nil, fmt.Errorf("store: read own places: %w", err)
		}
		if linked.TMDBID > 0 {
			own = linked
		}
		out[place] = own
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	apart, err := s.db.QueryContext(ctx, `SELECT place FROM own_places WHERE own_id IS NULL`)
	if err != nil {
		return nil, fmt.Errorf("store: read own places: %w", err)
	}
	defer apart.Close()
	for apart.Next() {
		var place string
		if err := apart.Scan(&place); err != nil {
			return nil, fmt.Errorf("store: read own places: %w", err)
		}
		out[place] = media.Title{}
	}
	return out, apart.Err()
}

// andMore reads one more column than the scan it is passed to.
type andMore struct {
	row  rowScanner
	last any
}

func (p andMore) Scan(dest ...any) error { return p.row.Scan(append(dest, p.last)...) }

// Of returns the title a file below the root belongs to because of where it is, and the
// directory that says so. The directory is empty if only the file itself is known.
func (p OwnPlaces) Of(folder, file string) (title media.Title, dir string, ok bool) {
	if len(p) == 0 {
		return title, "", false
	}
	if t, known := p[placeKey(folder+"/"+file)]; known {
		return t, "", t.TMDBID != 0
	}
	return p.In(folder, file)
}

// In is the same for the directory of a file alone.
func (p OwnPlaces) In(folder, file string) (title media.Title, dir string, ok bool) {
	for _, kind := range []string{media.MediaSeries, media.MediaMovie} {
		if dir := naming.Place(kind, file); dir != "" {
			if t, ok := p[placeKey(folder+"/"+dir)]; ok {
				return t, dir, true
			}
		}
	}
	return title, "", false
}

// ownPlace is what of the path of a file stands for its title. A directory other titles lie in
// as well says nothing: that of a movie has to be called like it.
func ownPlace(t media.Title, file string) string {
	dir := naming.Place(t.Kind, file)
	if dir == "" {
		return file
	}
	if t.Kind == media.MediaMovie {
		if name, _ := naming.Title(dir[strings.LastIndexByte(dir, '/')+1:]); !naming.Same(name, t.Name) {
			return file
		}
	}
	return dir
}

// titleRef returns the two references of a file to its title. A title that was connected with
// one of TMDB in the meantime counts as that.
func titleRef(ctx context.Context, q querier, t media.Title) (title, own any, err error) {
	if !media.Own(t.TMDBID) {
		id, err := ensureTitle(ctx, q, t)
		return id, nil, err
	}
	var linked sql.NullInt64
	if err := q.QueryRowContext(ctx, `SELECT title_id FROM own_titles WHERE id = ?`, -t.TMDBID).Scan(&linked); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil, domain.ErrNotFound
		}
		return nil, nil, fmt.Errorf("store: find own title: %w", err)
	}
	if linked.Valid {
		return linked.Int64, nil, nil
	}
	return nil, -t.TMDBID, nil
}

// inPlace selects the files in a directory, ?1 the media folder and ?2 the directory below it.
const inPlace = `f.folder_id = ?1 AND substr(mm_place(f.path), 1, length(mm_place(?2)) + 1) = mm_place(?2) || '/'`

// settleOwn remembers where a file of such a title lies: its directory, or only the file if
// something else lies there as well.
func settleOwn(ctx context.Context, q querier, id int64) error {
	var t media.Title
	var own, folderID int64
	var folder, file string
	err := q.QueryRowContext(ctx, `SELECT o.id, o.kind, o.name, d.id, d.path, f.path FROM files f JOIN folders d ON d.id = f.folder_id JOIN own_titles o ON o.id = f.own_id
        WHERE f.id = ? AND d.role IN ('movies', 'series', 'docs')`, id).Scan(&own, &t.Kind, &t.Name, &folderID, &folder, &file)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("store: find own title: %w", err)
	}
	place := ownPlace(t, file)
	if place != file {
		var shared bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM files f WHERE `+inPlace+` AND f.state <> 'gone' AND (f.title_id IS NOT NULL OR f.own_id <> ?3))`, folderID, place, own).Scan(&shared); err != nil {
			return fmt.Errorf("store: find other titles: %w", err)
		}
		if shared {
			place = file
		} else if _, err := q.ExecContext(ctx, `DELETE FROM own_places WHERE place = ?`, placeKey(folder+"/"+file)); err != nil {
			return fmt.Errorf("store: remember place: %w", err)
		}
	}
	if _, err := q.ExecContext(ctx, `INSERT INTO own_places(place, own_id) VALUES(?, ?) ON CONFLICT(place) DO UPDATE SET own_id = excluded.own_id, doubt = 0`, placeKey(folder+"/"+place), own); err != nil {
		return fmt.Errorf("store: remember place: %w", err)
	}
	return nil
}

// keepDoubt remembers a file of a connected title nobody has confirmed. In its new place it
// looks like any other of that title, even if everything about the files is forgotten.
func keepDoubt(ctx context.Context, q querier, id int64) error {
	if _, err := q.ExecContext(ctx, `INSERT INTO own_places(place, own_id, doubt) SELECT mm_place(d.path || '/' || f.path), o.id, 1 FROM files f JOIN folders d ON d.id = f.folder_id
        JOIN own_titles o ON o.title_id = f.title_id WHERE f.id = ? AND f.unsure = 1 AND f.match = 'manual' AND d.role IN ('movies', 'series', 'docs') ORDER BY o.id LIMIT 1
        ON CONFLICT(place) DO UPDATE SET own_id = excluded.own_id, doubt = 1`, id); err != nil {
		return fmt.Errorf("store: remember place: %w", err)
	}
	return nil
}

// NarrowOwnPlace keeps only single files of a directory in which other titles lie by now, so
// that those are found again if everything about the files is forgotten. All paths are below
// the root.
func (s *Store) NarrowOwnPlace(ctx context.Context, dir string, files []string) error {
	return s.tx(ctx, func(q querier) error {
		var own sql.NullInt64
		err := q.QueryRowContext(ctx, `DELETE FROM own_places WHERE place = ? RETURNING own_id`, placeKey(dir)).Scan(&own)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("store: narrow place: %w", err)
		}
		for _, at := range files {
			if _, err := q.ExecContext(ctx, `INSERT INTO own_places(place, own_id) VALUES(?, ?) ON CONFLICT(place) DO NOTHING`, placeKey(at), own); err != nil {
				return fmt.Errorf("store: narrow place: %w", err)
			}
		}
		return nil
	})
}

// Occupied reports whether files of another title lie in a directory of a media folder.
func (s *Store) Occupied(ctx context.Context, folder int64, dir string, kind string, id int64) (bool, error) {
	var found bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM files f LEFT JOIN titles t ON t.id = f.title_id WHERE `+inPlace+` AND f.state <> 'gone' AND (f.title_id IS NOT NULL OR f.own_id IS NOT NULL)
        AND NOT (COALESCE(t.kind, ?3) = ?3 AND COALESCE(t.tmdb_id, -f.own_id) = ?4))`, folder, dir, kind, id).Scan(&found); err != nil {
		return false, fmt.Errorf("store: find other titles: %w", err)
	}
	return found, nil
}

// LinkOwnTitle connects a title a person has named with one of TMDB. All its files belong to
// that one from then on, wherever they are. None is moved.
// Which episodes they are is only as certain as the numbers somebody gave them without TMDB,
// so nothing is deleted because of them until each is confirmed.
func (s *Store) LinkOwnTitle(ctx context.Context, id int64, t media.Title) error {
	defer s.files.Add(1)
	return s.tx(ctx, func(q querier) error {
		title, err := ensureTitle(ctx, q, t)
		if err != nil {
			return err
		}
		// What was done about something hidden must not show at a title everybody can see.
		var hidden bool
		if err := q.QueryRowContext(ctx, `SELECT NOT EXISTS (SELECT 1 FROM files f JOIN folders d ON d.id = f.folder_id
            WHERE f.own_id = ? AND f.state <> 'gone' AND d.admin_only = 0 AND d.role IN ('movies', 'series', 'docs'))`, -id).Scan(&hidden); err != nil {
			return fmt.Errorf("store: connect title: %w", err)
		}
		res, err := q.ExecContext(ctx, `UPDATE own_titles SET title_id = ? WHERE id = ? AND title_id IS NULL`, title, -id)
		if err != nil {
			return fmt.Errorf("store: connect title: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return errors.Join(domain.ErrNotFound, err)
		}
		// A file of a series nobody has given an episode stays unclear.
		numbers := `, match = CASE WHEN COALESCE(json_array_length(episodes), 0) = 0 THEN match ELSE 'manual' END, reason = CASE WHEN COALESCE(json_array_length(episodes), 0) = 0 THEN reason ELSE '' END`
		if t.Kind == media.MediaMovie {
			numbers = `, season = 0, episodes = '[]', match = 'manual', reason = ''`
		}
		if _, err := q.ExecContext(ctx, `UPDATE files SET title_id = ?, own_id = NULL, settled = path, unsure = 1`+numbers+` WHERE own_id = ?`, title, -id); err != nil {
			return fmt.Errorf("store: connect files: %w", err)
		}
		// What was searched for and loaded belongs to the title of TMDB now, and so does the term,
		// unless that title has one.
		for _, sql := range []string{`UPDATE searches SET title_id = ?1, own_id = NULL, concealed = MAX(concealed, ?3), unsure = 1 WHERE own_id = ?2`, `UPDATE downloads SET title_id = ?1, own_id = NULL, concealed = MAX(concealed, ?3), unsure = 1 WHERE own_id = ?2`} {
			if _, err := q.ExecContext(ctx, sql, title, -id, hidden); err != nil {
				return fmt.Errorf("store: connect searches: %w", err)
			}
		}
		for _, concealed := range []bool{true, false} {
			if _, err := q.ExecContext(ctx, `UPDATE OR IGNORE search_terms SET kind = ?, tmdb_id = ?, concealed = ? WHERE tmdb_id = ? AND concealed = ?`, t.Kind, t.TMDBID, concealed || hidden, id, concealed); err != nil {
				return fmt.Errorf("store: connect term: %w", err)
			}
		}
		if _, err := q.ExecContext(ctx, `DELETE FROM search_terms WHERE tmdb_id = ?`, id); err != nil {
			return fmt.Errorf("store: connect term: %w", err)
		}
		// Who wanted to keep it still does.
		if _, err := q.ExecContext(ctx, `UPDATE OR IGNORE kept_titles SET kind = ?, tmdb_id = ? WHERE tmdb_id = ?`, t.Kind, t.TMDBID, id); err != nil {
			return fmt.Errorf("store: connect title: %w", err)
		}
		return nil
	})
}

// LinkedPlaces returns the places of titles that turned out to be a title of TMDB.
func (s *Store) LinkedPlaces(ctx context.Context, kind string, tmdbID int64) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT p.place FROM own_places p JOIN own_titles o ON o.id = p.own_id JOIN titles t ON t.id = o.title_id WHERE t.kind = ? AND t.tmdb_id = ? AND p.doubt = 0 ORDER BY p.place`, kind, tmdbID)
	if err != nil {
		return nil, fmt.Errorf("store: read places: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var place string
		if err := rows.Scan(&place); err != nil {
			return nil, fmt.Errorf("store: read places: %w", err)
		}
		out = append(out, place)
	}
	return out, rows.Err()
}

// LeaveOwn notes that files do not belong to a title any more that TMDB does not know, although
// others in the same directory may. Once the title has no file left, its places are forgotten:
// what appears there later is something else.
func (s *Store) LeaveOwn(ctx context.Context, id int64, files []int64) error {
	list, err := json.Marshal(append([]int64{}, files...))
	if err != nil {
		return err
	}
	return s.tx(ctx, func(q querier) error {
		if _, err := q.ExecContext(ctx, `INSERT INTO own_places(place, own_id) SELECT mm_place(d.path || '/' || f.path), NULL FROM files f JOIN folders d ON d.id = f.folder_id
            WHERE f.id IN (SELECT value FROM json_each(?1)) AND f.own_id IS NULL AND d.role IN ('movies', 'series', 'docs') ON CONFLICT(place) DO UPDATE SET own_id = NULL`, string(list)); err != nil {
			return fmt.Errorf("store: forget places: %w", err)
		}
		if _, err := q.ExecContext(ctx, `DELETE FROM own_places WHERE own_id = ?1 AND NOT EXISTS (SELECT 1 FROM files WHERE own_id = ?1 AND state <> 'gone')`, -id); err != nil {
			return fmt.Errorf("store: forget places: %w", err)
		}
		return nil
	})
}

// OwnFile is where a file with a title TMDB does not know lies.
type OwnFile struct {
	Folder string `json:"folder"`
	Path   string `json:"path"` // below the folder
	// Twin is set if another media folder has a file at the same place.
	Twin bool `json:"twin,omitempty"`
}

// OwnFiles returns the files with a title TMDB does not know, as far as everybody may know
// about them.
func (s *Store) OwnFiles(ctx context.Context) ([]OwnFile, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT d.path, f.path, EXISTS (SELECT 1 FROM files o WHERE o.path = f.path AND o.folder_id <> f.folder_id AND o.state <> 'gone') FROM files f JOIN folders d ON d.id = f.folder_id
        WHERE f.own_id IS NOT NULL AND f.state <> 'gone' AND d.admin_only = 0 AND d.role IN ('movies', 'series', 'docs') ORDER BY d.path, f.path`)
	if err != nil {
		return nil, fmt.Errorf("store: read own files: %w", err)
	}
	defer rows.Close()
	var out []OwnFile
	for rows.Next() {
		var f OwnFile
		if err := rows.Scan(&f.Folder, &f.Path, &f.Twin); err != nil {
			return nil, fmt.Errorf("store: read own files: %w", err)
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

const settingOwnFiles = "ownFiles"

// NoteOwnFiles remembers which files have such a title. It reports whether that is different
// from before: media servers call them something else, and that does not count.
func (s *Store) NoteOwnFiles(ctx context.Context) (bool, error) {
	files, err := s.OwnFiles(ctx)
	if err != nil {
		return false, err
	}
	raw, err := json.Marshal(append([]OwnFile{}, files...))
	if err != nil {
		return false, err
	}
	before, err := s.InventorySetting(ctx, settingOwnFiles)
	if err != nil || before == string(raw) || (before == "" && len(files) == 0) {
		return false, err
	}
	if err := s.SetInventorySetting(ctx, settingOwnFiles, string(raw)); err != nil {
		return false, err
	}
	s.inventory.Add(1)
	return true, nil
}

// purgeOwn deletes titles nobody needs: named once, but nothing was ever sorted in.
func purgeOwn(ctx context.Context, q querier, cutoff time.Time) error {
	if _, err := q.ExecContext(ctx, `DELETE FROM own_titles WHERE title_id IS NULL AND created_at < ? AND NOT EXISTS (SELECT 1 FROM files WHERE own_id = own_titles.id)
        AND NOT EXISTS (SELECT 1 FROM own_places WHERE own_id = own_titles.id) AND NOT EXISTS (SELECT 1 FROM intake_items WHERE json_extract(choice, '$.tmdbId') = -own_titles.id AND state <> 'gone')
        AND NOT EXISTS (SELECT 1 FROM searches WHERE own_id = own_titles.id) AND NOT EXISTS (SELECT 1 FROM downloads WHERE own_id = own_titles.id)`, stamp(cutoff)); err != nil {
		return fmt.Errorf("store: delete unused titles: %w", err)
	}
	if _, err := q.ExecContext(ctx, `DELETE FROM search_terms WHERE tmdb_id < 0 AND NOT EXISTS (SELECT 1 FROM own_titles WHERE id = -search_terms.tmdb_id)`); err != nil {
		return fmt.Errorf("store: delete unused terms: %w", err)
	}
	return nil
}
