package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// SizePoint is how large a library was on a day.
type SizePoint struct {
	Place    string
	Day      string
	Bytes    int64
	Files    int64
	Imported bool
	Drive    string
	Free     sql.NullInt64
	Capacity sql.NullInt64
}

// SizePoints returns all measurements by place and day.
func (s *Store) SizePoints(ctx context.Context) (map[string][]SizePoint, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT place, day, bytes, files, imported, drive, free, capacity FROM size_points ORDER BY place, day`)
	if err != nil {
		return nil, fmt.Errorf("store: read sizes: %w", err)
	}
	defer rows.Close()
	out := map[string][]SizePoint{}
	for rows.Next() {
		var p SizePoint
		if err := rows.Scan(&p.Place, &p.Day, &p.Bytes, &p.Files, &p.Imported, &p.Drive, &p.Free, &p.Capacity); err != nil {
			return nil, fmt.Errorf("store: read sizes: %w", err)
		}
		out[p.Place] = append(out[p.Place], p)
	}
	return out, rows.Err()
}

// Measurement asks for the size of a media folder to be stored.
type Measurement struct {
	Folder   int64
	Place    string
	Day      string
	Drive    string        // empty if nobody could ask
	Free     sql.NullInt64 // empty if the drive does not say so reliably
	Capacity sql.NullInt64
}

// Measure adds up media folders and stores the sums; the last one of a day stays. Both happen at
// once, so that a folder that changes or is removed meanwhile leaves no wrong number. Folders
// that were not read completely are left out, and so are those nothing was ever found in: their
// drive may not be there yet, and everything on it would look new afterwards. What an earlier
// measurement of the day knows about the drive stays if this one could not ask.
func (s *Store) Measure(ctx context.Context, list []Measurement) error {
	return s.tx(ctx, func(q querier) error {
		for _, m := range list {
			if _, err := q.ExecContext(ctx, `INSERT INTO size_points(place, day, bytes, files, drive, free, capacity)
                SELECT d.path, ?3, COALESCE(SUM(f.size), 0), COUNT(f.id), ?4, ?5, ?6 FROM folders d LEFT JOIN files f ON f.folder_id = d.id AND f.state <> 'gone'
                WHERE d.id = ?1 AND d.path = ?2 AND d.problem = '' AND d.unfinished = 0 AND d.scanned_at IS NOT NULL
                    AND NOT EXISTS (SELECT 1 FROM files WHERE folder_id = d.id AND state = 'unconfirmed')
                    AND (EXISTS (SELECT 1 FROM files WHERE folder_id = d.id) OR (SELECT bytes FROM size_points WHERE place = d.path AND imported = 0 ORDER BY day DESC LIMIT 1) = 0)
                GROUP BY d.id
                ON CONFLICT(place, day) DO UPDATE SET bytes = excluded.bytes, files = excluded.files, imported = 0,
                    drive = CASE excluded.drive WHEN '' THEN drive ELSE excluded.drive END, free = CASE excluded.drive WHEN '' THEN free ELSE excluded.free END, capacity = CASE excluded.drive WHEN '' THEN capacity ELSE excluded.capacity END`,
				m.Folder, m.Place, m.Day, m.Drive, m.Free, m.Capacity); err != nil {
				return fmt.Errorf("store: measure folder: %w", err)
			}
		}
		return nil
	})
}

// SaveSizes stores measurements from elsewhere as if they were from here.
func (s *Store) SaveSizes(ctx context.Context, points []SizePoint) error {
	return s.tx(ctx, func(q querier) error {
		for _, p := range points {
			if _, err := q.ExecContext(ctx, `INSERT INTO size_points(place, day, bytes, files, drive, free, capacity) VALUES(?, ?, ?, ?, ?, ?, ?)
                ON CONFLICT(place, day) DO UPDATE SET bytes = excluded.bytes, files = excluded.files, imported = 0, drive = excluded.drive, free = excluded.free, capacity = excluded.capacity`,
				p.Place, p.Day, p.Bytes, p.Files, p.Drive, p.Free, p.Capacity); err != nil {
				return fmt.Errorf("store: save sizes: %w", err)
			}
		}
		return nil
	})
}

// DropSizes forgets measurements of a place.
func (s *Store) DropSizes(ctx context.Context, place string, days []string) error {
	return s.tx(ctx, func(q querier) error {
		for _, day := range days {
			if _, err := q.ExecContext(ctx, `DELETE FROM size_points WHERE place = ? AND day = ?`, place, day); err != nil {
				return fmt.Errorf("store: drop sizes: %w", err)
			}
		}
		return nil
	})
}

// Stored is what is in a media folder as far as it is known.
type Stored struct {
	Bytes int64
	Files int64
}

// FolderSize adds up the files of a media folder.
func (s *Store) FolderSize(ctx context.Context, folder int64) (Stored, error) {
	var v Stored
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(size), 0), COUNT(*) FROM files WHERE folder_id = ? AND state <> 'gone'`, folder).Scan(&v.Bytes, &v.Files); err != nil {
		return v, fmt.Errorf("store: add up folder: %w", err)
	}
	return v, nil
}

// ImportedSaving is space gained with another program.
type ImportedSaving struct {
	Key       string
	Place     string
	Instead   string // where the new file is
	Bytes     int64
	At        time.Time
	Concealed bool // only administrators may know
}

// ImportSizes stores measurements and gained space of another program, without what is there
// already. It returns how much was new.
func (s *Store) ImportSizes(ctx context.Context, points []SizePoint, savings []ImportedSaving) (days, events int, err error) {
	err = s.tx(ctx, func(q querier) error {
		count := func(res sql.Result, err error, n *int) error {
			if err != nil {
				return fmt.Errorf("store: import sizes: %w", err)
			}
			added, err := res.RowsAffected()
			*n += int(added)
			return err
		}
		for _, p := range points {
			// What was measured here in the meantime comes first.
			res, err := q.ExecContext(ctx, `INSERT INTO size_points(place, day, bytes, files, imported) SELECT ?1, ?2, ?3, ?4, 1
                WHERE NOT EXISTS (SELECT 1 FROM size_points WHERE place = ?1 AND imported = 0 AND day <= ?2) ON CONFLICT(place, day) DO NOTHING`, p.Place, p.Day, p.Bytes, p.Files)
			if err := count(res, err, &days); err != nil {
				return err
			}
		}
		for _, v := range savings {
			res, err := q.ExecContext(ctx, `INSERT INTO imported_savings(key, place, instead, bytes, at, concealed) VALUES(?, ?, ?, ?, ?, ?)
                ON CONFLICT(key) DO UPDATE SET place = excluded.place, instead = excluded.instead, bytes = excluded.bytes, at = excluded.at, concealed = max(concealed, excluded.concealed) WHERE excluded.at > at`, v.Key, v.Place, v.Instead, v.Bytes, stamp(v.At), v.Concealed)
			if err := count(res, err, &events); err != nil {
				return err
			}
		}
		return nil
	})
	return days, events, err
}

// ForgetImported removes everything that was taken over from another program.
func (s *Store) ForgetImported(ctx context.Context) error {
	return s.tx(ctx, func(q querier) error {
		if _, err := q.ExecContext(ctx, `DELETE FROM size_points WHERE imported = 1`); err != nil {
			return fmt.Errorf("store: forget sizes: %w", err)
		}
		if _, err := q.ExecContext(ctx, `DELETE FROM imported_savings`); err != nil {
			return fmt.Errorf("store: forget savings: %w", err)
		}
		return nil
	})
}

// Savings returns what was taken over already, by key.
func (s *Store) Savings(ctx context.Context) (map[string]ImportedSaving, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, bytes, at FROM imported_savings`)
	if err != nil {
		return nil, fmt.Errorf("store: read savings: %w", err)
	}
	defer rows.Close()
	out := map[string]ImportedSaving{}
	for rows.Next() {
		var v ImportedSaving
		var at sql.NullString
		if err := rows.Scan(&v.Key, &v.Bytes, &at); err != nil {
			return nil, fmt.Errorf("store: read savings: %w", err)
		}
		v.At = parseStamp(at)
		out[v.Key] = v
	}
	return out, rows.Err()
}

// Deleted is a file this application has deleted itself.
type Deleted struct {
	Path string // below the root
	Size int64
}

// DeletedFiles returns every file the journal says was deleted here.
func (s *Store) DeletedFiles(ctx context.Context) (map[Deleted]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT source, size FROM file_steps WHERE kind = 'delete' AND state = 'done'`)
	if err != nil {
		return nil, fmt.Errorf("store: read deleted files: %w", err)
	}
	defer rows.Close()
	out := map[Deleted]bool{}
	for rows.Next() {
		var v Deleted
		if err := rows.Scan(&v.Path, &v.Size); err != nil {
			return nil, fmt.Errorf("store: read deleted files: %w", err)
		}
		out[v] = true
	}
	return out, rows.Err()
}

// HasImported reports whether something was taken over from another program.
func (s *Store) HasImported(ctx context.Context) (bool, error) {
	var found bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM size_points WHERE imported = 1) OR EXISTS (SELECT 1 FROM imported_savings)`).Scan(&found); err != nil {
		return false, fmt.Errorf("store: read sizes: %w", err)
	}
	return found, nil
}
