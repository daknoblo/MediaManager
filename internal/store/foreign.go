package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"modernc.org/sqlite"
)

// ErrForeign reports a file that is no database of the program it should be from.
var ErrForeign = errors.New("this is no database of that program")

const (
	foreignLongest = 1 << 20 // of one value
	foreignTime    = 30 * time.Second
)

// readForeign opens a database of another program, with what belongs to it but is still in the
// file next to it (-wal), if that is not empty. SQLite only gets a private copy that is deleted
// afterwards, so the original stays as it is. Whoever reads must not trust anything in it.
func (s *Store) readForeign(ctx context.Context, data, wal io.Reader, read func(context.Context, *sql.Conn) error) error {
	magic := make([]byte, 16)
	if _, err := io.ReadFull(data, magic); err != nil || string(magic) != "SQLite format 3\x00" {
		return ErrForeign
	}
	dir, err := os.MkdirTemp(filepath.Dir(s.path), "import-")
	if err != nil {
		return fmt.Errorf("store: copy for import: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	file := filepath.Join(dir, "copy.db")
	query := "mode=ro&immutable=1"
	if _, err := writeCopy(file, io.MultiReader(bytes.NewReader(magic), data)); err != nil {
		return err
	}
	if n, err := writeCopy(file+"-wal", wal); err != nil {
		return err
	} else if n > 0 {
		query = "mode=rw"
	} else if err := os.Remove(file + "-wal"); err != nil {
		return fmt.Errorf("store: copy for import: %w", err)
	}
	address := url.URL{Scheme: "file", Path: file, RawQuery: query + "&_pragma=query_only(1)&_pragma=trusted_schema(0)&_pragma=cell_size_check(1)"}
	db, err := sql.Open("sqlite", address.String())
	if err != nil {
		return fmt.Errorf("%w: %w", ErrForeign, err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	// The file can be prepared to be endless or huge.
	ctx, cancel := context.WithTimeout(ctx, foreignTime)
	defer cancel()
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrForeign, err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := sqlite.Limit(conn, 0 /* SQLITE_LIMIT_LENGTH */, foreignLongest); err != nil {
		return fmt.Errorf("store: limit import: %w", err)
	}
	return read(ctx, conn)
}

func writeCopy(path string, from io.Reader) (int64, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, fmt.Errorf("store: copy for import: %w", err)
	}
	n, err := io.Copy(f, from)
	if err = errors.Join(err, f.Close()); err != nil {
		return 0, fmt.Errorf("store: copy for import: %w", err)
	}
	return n, nil
}

// foreignTable reports whether there is a real table of that name. A view could do anything, and so
// could a virtual table or a computed column, which makes much out of a small file.
func foreignTable(ctx context.Context, conn *sql.Conn, name string) (bool, error) {
	var stored bool
	err := conn.QueryRowContext(ctx, `SELECT type = 'table' AND rootpage > 0 FROM sqlite_schema WHERE name = ?`, name).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || !stored {
		return false, errors.Join(ErrForeign, err)
	}
	rows, err := conn.QueryContext(ctx, `PRAGMA table_xinfo(`+name+`)`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var column, kind, standard any
		var at, required, key, hidden int
		if err := rows.Scan(&at, &column, &kind, &required, &standard, &key, &hidden); err != nil {
			return false, err
		}
		if hidden != 0 {
			return false, ErrForeign
		}
	}
	return true, rows.Err()
}
