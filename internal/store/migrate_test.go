package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// openAt builds a database that has applied only the migrations up to version.
func openAt(t *testing.T, path string, all []migration, version int) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	s := &Store{db: db, path: path}
	var upTo []migration
	for _, m := range all {
		if m.version <= version {
			upTo = append(upTo, m)
		}
	}
	if err := s.migrate(upTo); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestOpenUpgradesFromEveryVersionAndBacksUp(t *testing.T) {
	all, err := loadMigrations(migrationsFS)
	if err != nil {
		t.Fatal(err)
	}
	latest := all[len(all)-1].version
	for version := 1; version < latest; version++ {
		dir := t.TempDir()
		path := filepath.Join(dir, "mediamanager.db")
		openAt(t, path, all, version)
		s, err := Open(path)
		if err != nil {
			t.Fatalf("upgrade from %d: %v", version, err)
		}
		var got int
		if err := s.db.QueryRowContext(context.Background(), `SELECT MAX(version) FROM schema_migrations`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		_ = s.Close()
		if got != latest {
			t.Fatalf("upgrade from %d ended at %d, want %d", version, got, latest)
		}
		backups, err := filepath.Glob(filepath.Join(dir, "backup", "mediamanager-v*.db"))
		if err != nil || len(backups) != 1 {
			t.Fatalf("upgrade from %d: backups %v, %v", version, backups, err)
		}
	}
}

func TestOpenRejectsNewerDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mediamanager.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(context.Background(),
		`INSERT INTO schema_migrations(version, applied_at) VALUES(9999, 'x')`); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if _, err := Open(path); err == nil || !strings.Contains(err.Error(), "newer than this build") {
		t.Fatalf("newer database accepted: %v", err)
	}
}

func TestLoadMigrationsUsesFileNumbers(t *testing.T) {
	got, err := loadMigrations(fstest.MapFS{
		"migrations/0010_b.sql": {Data: []byte("b")},
		"migrations/0002_a.sql": {Data: []byte("a")},
	})
	if err != nil || len(got) != 2 || got[0].version != 2 || got[1].version != 10 {
		t.Fatalf("unexpected order %+v, %v", got, err)
	}
	if _, err := loadMigrations(fstest.MapFS{
		"migrations/0002_a.sql": {}, "migrations/2_b.sql": {},
	}); err == nil {
		t.Fatal("duplicate version accepted")
	}
}
