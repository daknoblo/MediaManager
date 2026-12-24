package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"modernc.org/sqlite"
)

// AutoFileMover is what its database says about folders and settings. The key of the AI
// service is in there as well and is not read.
type AutoFileMover struct {
	Settings  map[string]string
	Notes     map[string]string // by path
	Sources   []string
	Libraries map[string]string // kind by path
}

// ErrForeign reports a file that is no database of AutoFileMover.
var ErrForeign = errors.New("this is no database of AutoFileMover")

const (
	importLongest = 1 << 20 // of one value
	importMost    = 8 << 20 // of everything together
)

// ReadAutoFileMover reads the content of a database of AutoFileMover, with what belongs
// to it but is still in the file next to it (-wal), if that is there. SQLite only gets a
// private copy that is deleted afterwards, so the original stays as it is.
func (s *Store) ReadAutoFileMover(ctx context.Context, data, wal []byte) (AutoFileMover, error) {
	out := AutoFileMover{Settings: map[string]string{}, Notes: map[string]string{}, Libraries: map[string]string{}}
	if !bytes.HasPrefix(data, []byte("SQLite format 3\x00")) {
		return out, ErrForeign
	}
	dir, err := os.MkdirTemp(filepath.Dir(s.path), "import-")
	if err != nil {
		return out, fmt.Errorf("store: copy for import: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	file := filepath.Join(dir, "copy.db")
	query := "mode=ro&immutable=1"
	err = os.WriteFile(file, data, 0o600)
	if len(wal) > 0 {
		query = "mode=rw"
		err = errors.Join(err, os.WriteFile(file+"-wal", wal, 0o600))
	}
	if err != nil {
		return out, fmt.Errorf("store: copy for import: %w", err)
	}
	address := url.URL{Scheme: "file", Path: file, RawQuery: query + "&_pragma=query_only(1)&_pragma=trusted_schema(0)&_pragma=cell_size_check(1)"}
	db, err := sql.Open("sqlite", address.String())
	if err != nil {
		return out, fmt.Errorf("%w: %w", ErrForeign, err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	// The file can be prepared to be endless or huge.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := db.Conn(ctx)
	if err != nil {
		return out, fmt.Errorf("%w: %w", ErrForeign, err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := sqlite.Limit(conn, 0 /* SQLITE_LIMIT_LENGTH */, importLongest); err != nil {
		return out, fmt.Errorf("store: limit import: %w", err)
	}
	for _, table := range []string{"settings", "folder_notes", "sources", "libraries"} {
		var kind string
		if err := conn.QueryRowContext(ctx, `SELECT type FROM sqlite_schema WHERE name = ?`, table).Scan(&kind); err != nil || kind != "table" {
			return out, ErrForeign
		}
	}
	size := 0
	pairs := func(query string, add func(a, b string)) error {
		rows, err := conn.QueryContext(ctx, query)
		if err != nil {
			return ErrForeign
		}
		defer rows.Close()
		for rows.Next() {
			var a, b string
			if err := rows.Scan(&a, &b); err != nil {
				return ErrForeign
			}
			if size += len(a) + len(b); size > importMost {
				return ErrForeign
			}
			add(a, b)
		}
		if rows.Err() != nil {
			return ErrForeign
		}
		return nil
	}
	err = errors.Join(
		pairs(`SELECT key, substr(value, 1, 20000) FROM settings WHERE key IN ('threshold', 'ignore_patterns', 'ai_context') LIMIT 10`, func(a, b string) { out.Settings[a] = b }),
		pairs(`SELECT substr(path, 1, 5000), substr(description, 1, 20000) FROM folder_notes LIMIT 10000`, func(a, b string) { out.Notes[a] = b }),
		pairs(`SELECT substr(path, 1, 5000), '' FROM sources LIMIT 1000`, func(a, _ string) { out.Sources = append(out.Sources, a) }),
		pairs(`SELECT substr(path, 1, 5000), substr(kind, 1, 100) FROM libraries LIMIT 1000`, func(a, b string) { out.Libraries[a] = b }),
	)
	return out, err
}
