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

type origin struct {
	size   int64
	places []string
}

// Origins says where files of the library came from.
type Origins map[string]origin

// Of returns the earlier paths of a file, all below the root.
func (o Origins) Of(at string, size int64) []string {
	if v, ok := o[placeKey(at)]; ok && v.size == size {
		return v.places
	}
	return nil
}

// Origins returns the earlier places of all files.
func (s *Store) Origins(ctx context.Context) (Origins, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT path, size, places FROM file_origins`)
	if err != nil {
		return nil, fmt.Errorf("store: read origins: %w", err)
	}
	defer rows.Close()
	out := Origins{}
	for rows.Next() {
		var at string
		var v origin
		var places []byte
		if err := rows.Scan(&at, &v.size, &places); err != nil {
			return nil, fmt.Errorf("store: read origins: %w", err)
		}
		if err := json.Unmarshal(places, &v.places); err != nil {
			return nil, fmt.Errorf("store: read origins: %w", err)
		}
		out[at] = v
	}
	return out, rows.Err()
}

// cameFrom remembers that a file was somewhere else before, with all it was known by there.
func cameFrom(ctx context.Context, q querier, at string, size int64, before string) error {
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
	if _, err := q.ExecContext(ctx, `INSERT INTO file_origins(path, size, places) VALUES(?, ?, ?) ON CONFLICT(path) DO UPDATE SET size = excluded.size, places = excluded.places`, placeKey(at), size, string(raw)); err != nil {
		return fmt.Errorf("store: save origin: %w", err)
	}
	return nil
}

// CameFrom remembers where a file was before somebody else moved it.
func (s *Store) CameFrom(ctx context.Context, at string, size int64, before string) error {
	defer s.files.Add(1)
	return s.tx(ctx, func(q querier) error { return cameFrom(ctx, q, at, size, before) })
}

// inherit passes on what is remembered about the same content at other places: somebody
// renamed the file, or took it out of a download folder.
func inherit(ctx context.Context, q querier, folder string, f SeenFile) error {
	if f.Size == 0 {
		return nil
	}
	rows, err := q.QueryContext(ctx, `SELECT d.path || '/' || f.path, d.role = 'download' FROM files f JOIN folders d ON d.id = f.folder_id WHERE f.size = ? AND f.mtime_ns = ? AND f.id <> ? ORDER BY f.id DESC LIMIT 20`, f.Size, f.ModTime, f.ID)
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
		if err := cameFrom(ctx, q, folder+"/"+f.Path, f.Size, at); err != nil {
			return err
		}
	}
	return nil
}
