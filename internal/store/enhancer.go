package store

import (
	"cmp"
	"context"
	"database/sql"
	"io"
	"math"
	"slices"
	"time"
)

// Enhancer is what the database of enhancer says about sizes and gained space. It also has
// addresses, keys, orders and ratings, which are not read.
type Enhancer struct {
	Folders []EnhancerFolder
	// Broken are measurements without a usable time or size.
	Broken int
}

// EnhancerFolder is a library of enhancer.
type EnhancerFolder struct {
	ID    int64
	Name  string
	Path  string // below the directory enhancer has its libraries in
	Sizes []EnhancerSize
	Saved []EnhancerSaving
}

// EnhancerSize is the last measurement of a day.
type EnhancerSize struct {
	At    time.Time
	Bytes int64
	Files int64
}

// EnhancerSaving is a file somebody has replaced or deleted and confirmed.
type EnhancerSaving struct {
	Path    string // below the folder
	Size    int64  // of the file that is gone
	Gained  int64  // less the size of the new one
	Instead int64  // library of the new one, which can be another or 0 if it is not known
	At      time.Time
}

const (
	enhancerFolders = 200
	enhancerScans   = 3_000_000
	enhancerDays    = 400_000
	enhancerSavings = 200_000
	enhancerText    = 16 << 20 // of all names together
	mostBytes       = 1 << 53  // of one library, and of all that was gained
)

// EnhancerSince is the earliest time a measurement can have.
var EnhancerSince = time.Date(2015, 1, 1, 0, 0, 0, 0, time.UTC)

// ReadEnhancer reads sizes and gained space from a copy of the database of enhancer. day says
// to which day a moment belongs; of several measurements only the last of a day is kept.
func (s *Store) ReadEnhancer(ctx context.Context, data, wal io.Reader, now time.Time, day func(time.Time) string) (Enhancer, error) {
	var out Enhancer
	err := s.readForeign(ctx, data, wal, func(ctx context.Context, conn *sql.Conn) error {
		for _, table := range []string{"folders", "snapshots", "media", "schedule"} {
			if ok, err := foreignTable(ctx, conn, table); err != nil || !ok {
				return ErrForeign
			}
		}
		at := map[int64]int{}
		each := func(query string, read func(*sql.Rows) error) error {
			rows, err := conn.QueryContext(ctx, query)
			if err != nil {
				return ErrForeign
			}
			defer rows.Close()
			for rows.Next() {
				if read(rows) != nil {
					return ErrForeign
				}
			}
			if rows.Err() != nil {
				return ErrForeign
			}
			return nil
		}
		// Nothing is sorted by SQLite: what is prepared for that fills the disk.
		if err := each(`SELECT id, substr(name, 1, 300), substr(path, 1, 2000) FROM folders LIMIT 201`, func(rows *sql.Rows) error {
			var f EnhancerFolder
			if err := rows.Scan(&f.ID, &f.Name, &f.Path); err != nil || len(out.Folders) == enhancerFolders {
				return ErrForeign
			}
			out.Folders = append(out.Folders, f)
			return nil
		}); err != nil {
			return err
		}
		slices.SortFunc(out.Folders, func(a, b EnhancerFolder) int { return cmp.Compare(a.ID, b.ID) })
		for i, f := range out.Folders {
			at[f.ID] = i
		}
		moment := func(text string) (time.Time, bool) {
			t, err := time.Parse(time.RFC3339, text)
			return t, err == nil && !t.Before(EnhancerSince) && !t.After(now.Add(24*time.Hour))
		}
		sized := func(v sql.NullFloat64) (int64, bool) {
			return int64(v.Float64), v.Valid && v.Float64 >= 0 && v.Float64 <= mostBytes && v.Float64 == math.Trunc(v.Float64)
		}
		type key struct {
			folder int
			day    string
		}
		last := map[key]int{}
		scans := 0
		if err := each(`SELECT folder_id, substr(at, 1, 40), `+enhancerNumber("Bytes")+`, `+enhancerNumber("Count")+` FROM snapshots`, func(rows *sql.Rows) error {
			var folder int64
			var stamp string
			var size, count any
			if scans++; scans > enhancerScans {
				return ErrForeign
			}
			if err := rows.Scan(&folder, &stamp, &size, &count); err != nil {
				return err
			}
			i, known := at[folder]
			if !known {
				return nil // the folder was removed
			}
			t, ok := moment(stamp)
			bytes, fine := sized(floatOf(size))
			if !ok || !fine {
				out.Broken++
				return nil
			}
			files, fine := sized(floatOf(count))
			if !fine {
				files = 0
			}
			f := &out.Folders[i]
			v := EnhancerSize{At: t, Bytes: bytes, Files: files}
			k := key{i, day(t)}
			if n, ok := last[k]; !ok {
				if len(last) == enhancerDays {
					return ErrForeign
				}
				last[k] = len(f.Sizes)
				f.Sizes = append(f.Sizes, v)
			} else if !t.Before(f.Sizes[n].At) {
				f.Sizes[n] = v
			}
			return nil
		}); err != nil {
			return err
		}
		// A file that was replaced can have been deleted as a version as well. It is gone only once,
		// and the replacement knows what came instead.
		type file struct {
			folder, size int64
			path         string
		}
		gone := map[file]bool{}
		events, text, total := 0, 0, int64(0)
		gained := func(table, query string) error {
			// Early versions did not have these tables.
			if ok, err := foreignTable(ctx, conn, table); err != nil {
				return ErrForeign
			} else if !ok {
				return nil
			}
			return each(query, func(rows *sql.Rows) error {
				var folder int64
				var path, stamp string
				var before, after any
				var instead sql.NullInt64
				if err := rows.Scan(&folder, &path, &before, &after, &instead, &stamp); err != nil {
					return err
				}
				events++
				text += len(path)
				if events > enhancerSavings || text > enhancerText {
					return ErrForeign
				}
				i, known := at[folder]
				if !known {
					return nil
				}
				t, ok := moment(stamp)
				old, fine := sized(floatOf(before))
				now, fits := sized(floatOf(after))
				if !ok || !fine || !fits || old == 0 {
					out.Broken++
					return nil
				}
				if total += max(old, now); total > mostBytes {
					return ErrForeign
				}
				if f := (file{folder, old, path}); gone[f] {
					return nil
				} else {
					gone[f] = true
				}
				out.Folders[i].Saved = append(out.Folders[i].Saved, EnhancerSaving{Path: path, Size: old, Gained: old - now, Instead: instead.Int64, At: t})
				return nil
			})
		}
		if err := gained("replacements", `SELECT original_folder, substr(original_path, 1, 5000), original_size, new_size, new_folder, substr(at, 1, 40) FROM replacements`); err != nil {
			return err
		}
		return gained("variant_removals", `SELECT folder_id, substr(path, 1, 5000), size, 0, folder_id, substr(at, 1, 40) FROM variant_removals`)
	})
	return out, err
}

// enhancerNumber reads a number out of a summary, and nothing else: a text could be huge.
func enhancerNumber(name string) string {
	return `CASE WHEN json_valid(summary) THEN CASE WHEN json_type(summary, '$.` + name + `') IN ('integer', 'real') THEN json_extract(summary, '$.` + name + `') END END`
}

// floatOf accepts numbers only: a prepared file can have anything in any column.
func floatOf(v any) sql.NullFloat64 {
	switch n := v.(type) {
	case int64:
		return sql.NullFloat64{Float64: float64(n), Valid: true}
	case float64:
		return sql.NullFloat64{Float64: n, Valid: true}
	}
	return sql.NullFloat64{}
}
