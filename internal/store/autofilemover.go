package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
)

// AutoFileMover is what its database says about folders and settings. The key of the AI
// service is in there as well and is not read.
type AutoFileMover struct {
	Settings  map[string]string
	Notes     map[string]string // by path
	Sources   []string
	Libraries map[string]string // kind by path
}

const importMost = 8 << 20 // of everything together

// ReadAutoFileMover reads the content of a database of AutoFileMover, with what belongs
// to it but is still in the file next to it (-wal), if that is there.
func (s *Store) ReadAutoFileMover(ctx context.Context, data, wal []byte) (AutoFileMover, error) {
	out := AutoFileMover{Settings: map[string]string{}, Notes: map[string]string{}, Libraries: map[string]string{}}
	err := s.readForeign(ctx, bytes.NewReader(data), bytes.NewReader(wal), func(ctx context.Context, conn *sql.Conn) error {
		for _, table := range []string{"settings", "folder_notes", "sources", "libraries"} {
			if ok, err := foreignTable(ctx, conn, table); err != nil || !ok {
				return ErrForeign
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
		return errors.Join(
			pairs(`SELECT key, substr(value, 1, 20000) FROM settings WHERE key IN ('threshold', 'ignore_patterns', 'ai_context') LIMIT 10`, func(a, b string) { out.Settings[a] = b }),
			pairs(`SELECT substr(path, 1, 5000), substr(description, 1, 20000) FROM folder_notes LIMIT 10000`, func(a, b string) { out.Notes[a] = b }),
			pairs(`SELECT substr(path, 1, 5000), '' FROM sources LIMIT 1000`, func(a, _ string) { out.Sources = append(out.Sources, a) }),
			pairs(`SELECT substr(path, 1, 5000), substr(kind, 1, 100) FROM libraries LIMIT 1000`, func(a, b string) { out.Libraries[a] = b }),
		)
	})
	return out, err
}
