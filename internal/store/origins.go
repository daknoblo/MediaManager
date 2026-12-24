package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"
	"modernc.org/sqlite"
)

func init() {
	sqlite.MustRegisterDeterministicScalarFunction("mm_place", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		at, _ := args[0].(string)
		return placeKey(at), nil
	})
}

// placeKey is the same for all spellings of a path a drive may take for one.
func placeKey(at string) string { return strings.ToLower(norm.NFC.String(at)) }

// mostPlaces bounds how many earlier places of a file are remembered. The first ones stay:
// they are the names it was given by whoever made it.
const mostPlaces = 20

type (
	placed struct {
		at   string
		size int64
	}
	content struct{ size, modTime int64 }
	named   struct {
		name string // without its directories
		size int64
	}
)

func base(at string) string { return at[strings.LastIndexByte(at, '/')+1:] }

// Origins says where files of the library came from.
type Origins struct {
	places   map[placed][]string
	contents map[content][]string
	names    map[named][]string
}

// Of returns the earlier paths of a file, all below the root. A file is
// also recognized by its size with its time or its name, so that nothing is forgotten if a
// whole media folder gets another path or is copied. Taking one for another by mistake only
// keeps files apart.
func (o Origins) Of(at string, size, modTime int64) []string {
	key := placeKey(at)
	var out []string
	add := func(places []string) {
		for _, p := range places {
			if !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	add(o.places[placed{key, size}])
	add(o.names[named{base(key), size}])
	if modTime != 0 {
		add(o.contents[content{size, modTime}])
	}
	return out
}

// Origins returns the earlier places of all files.
func (s *Store) Origins(ctx context.Context) (Origins, error) {
	out := Origins{map[placed][]string{}, map[content][]string{}, map[named][]string{}}
	rows, err := s.db.QueryContext(ctx, `SELECT path, size, mtime_ns, places FROM file_origins ORDER BY path`)
	if err != nil {
		return out, fmt.Errorf("store: read origins: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var at placed
		var modTime int64
		var raw []byte
		if err := rows.Scan(&at.at, &at.size, &modTime, &raw); err != nil {
			return out, fmt.Errorf("store: read origins: %w", err)
		}
		var places []string
		if err := json.Unmarshal(raw, &places); err != nil {
			return out, fmt.Errorf("store: read origins: %w", err)
		}
		out.places[at] = places
		n := named{base(at.at), at.size}
		out.names[n] = append(slices.Clip(out.names[n]), places...)
		if modTime != 0 {
			c := content{at.size, modTime}
			out.contents[c] = append(slices.Clip(out.contents[c]), places...)
		}
	}
	return out, rows.Err()
}

// cameFrom remembers that a file was somewhere else before, with all it was known by there.
func cameFrom(ctx context.Context, q querier, at string, size, modTime int64, before string) error {
	if placeKey(at) == placeKey(before) {
		return nil
	}
	known := func(at string) ([]string, error) {
		var raw []byte
		err := q.QueryRowContext(ctx, `SELECT places FROM file_origins WHERE path = ? AND size = ?`, placeKey(at), size).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("store: read origins: %w", err)
		}
		var places []string
		return places, json.Unmarshal(raw, &places)
	}
	places, err := known(before)
	if err != nil {
		return err
	}
	here, err := known(at)
	if err != nil {
		return err
	}
	for _, p := range append([]string{before}, here...) {
		if len(places) < mostPlaces && !slices.Contains(places, p) {
			places = append(places, p)
		}
	}
	raw, err := json.Marshal(places)
	if err != nil {
		return err
	}
	if _, err := q.ExecContext(ctx, `INSERT INTO file_origins(path, size, mtime_ns, places) VALUES(?, ?, ?, ?) ON CONFLICT(path, size) DO UPDATE SET mtime_ns = excluded.mtime_ns, places = excluded.places`, placeKey(at), size, modTime, string(raw)); err != nil {
		return fmt.Errorf("store: save origin: %w", err)
	}
	return nil
}

// CameFrom remembers where a file was before somebody else moved it.
func (s *Store) CameFrom(ctx context.Context, at string, size, modTime int64, before string) error {
	defer s.files.Add(1)
	return s.tx(ctx, func(q querier) error { return cameFrom(ctx, q, at, size, modTime, before) })
}

// inherit passes on what is remembered about the same content at other places: somebody
// renamed the file, or took it out of a download folder.
func inherit(ctx context.Context, q querier, folder string, f SeenFile) error {
	if f.Size == 0 {
		return nil
	}
	// Entries of download folders are known from the comparison, even if no scan has seen them.
	rows, err := q.QueryContext(ctx, `SELECT * FROM (SELECT d.path || '/' || f.path, d.role = 'download' FROM files f JOIN folders d ON d.id = f.folder_id WHERE f.size = ?1 AND f.mtime_ns = ?2 AND f.id <> ?3 ORDER BY f.id DESC LIMIT 20)
        UNION ALL SELECT * FROM (SELECT source, 1 FROM sort_decisions WHERE size = ?1 AND mtime_ns = ?2 ORDER BY id DESC LIMIT 20)`, f.Size, f.ModTime, f.ID)
	if err != nil {
		return fmt.Errorf("store: find earlier places: %w", err)
	}
	defer rows.Close()
	download := map[string]bool{}
	var before []string
	for rows.Next() {
		var at string
		var fresh bool
		if err := rows.Scan(&at, &fresh); err != nil {
			return fmt.Errorf("store: find earlier places: %w", err)
		}
		before, download[at] = append(before, at), fresh
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	// The same file at a place that is no media folder any more. Its time is another one if it
	// was copied.
	known, err := q.QueryContext(ctx, `SELECT path, mtime_ns FROM file_origins WHERE size = ?`, f.Size)
	if err != nil {
		return fmt.Errorf("store: find earlier places: %w", err)
	}
	defer known.Close()
	for known.Next() {
		var at string
		var modTime int64
		if err := known.Scan(&at, &modTime); err != nil {
			return fmt.Errorf("store: find earlier places: %w", err)
		}
		if modTime == f.ModTime || base(at) == base(placeKey(f.Path)) {
			before = append(before, at)
		}
	}
	if err := errors.Join(known.Err(), known.Close()); err != nil {
		return err
	}
	for _, at := range before {
		n := 0
		if !download[at] {
			// Only what came with it from a download counts. Whoever renames a file in the
			// library knows better than its old name.
			if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM file_origins WHERE path = ? AND size = ?`, placeKey(at), f.Size).Scan(&n); err != nil {
				return fmt.Errorf("store: find earlier places: %w", err)
			}
			if n == 0 {
				continue
			}
		}
		if err := cameFrom(ctx, q, folder+"/"+f.Path, f.Size, f.ModTime, at); err != nil {
			return err
		}
	}
	return nil
}
