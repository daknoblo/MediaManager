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

// SaveSizes stores what was measured now. The last measurement of a day stays.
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

// Stored is what is in a media folder as far as it is known. Sure is set if the last reading was
// complete and nothing is in doubt.
type Stored struct {
	Bytes int64
	Files int64
	Sure  bool
}

// FolderSize adds up the files of a media folder.
func (s *Store) FolderSize(ctx context.Context, folder int64) (Stored, error) {
	var v Stored
	var doubt int
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(size), 0), COUNT(*), COALESCE(SUM(state = 'unconfirmed'), 0) FROM files WHERE folder_id = ? AND state <> 'gone'`, folder).Scan(&v.Bytes, &v.Files, &doubt); err != nil {
		return v, fmt.Errorf("store: add up folder: %w", err)
	}
	v.Sure = doubt == 0
	return v, nil
}

// ImportedSaving is space gained with another program.
type ImportedSaving struct {
	Key   string
	Place string
	Bytes int64
	At    time.Time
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
			res, err := q.ExecContext(ctx, `INSERT INTO imported_savings(key, place, bytes, at) VALUES(?, ?, ?, ?) ON CONFLICT(key) DO NOTHING`, v.Key, v.Place, v.Bytes, stamp(v.At))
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

// SavingKeys returns the events that were taken over already.
func (s *Store) SavingKeys(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key FROM imported_savings`)
	if err != nil {
		return nil, fmt.Errorf("store: read savings: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, fmt.Errorf("store: read savings: %w", err)
		}
		out[key] = true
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
