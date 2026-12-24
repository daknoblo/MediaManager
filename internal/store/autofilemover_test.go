package store

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The file is uploaded, so it can contain anything.
func TestPreparedDatabasesAreRefused(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "mediamanager.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	const rest = `CREATE TABLE sources(path TEXT); CREATE TABLE libraries(path TEXT, kind TEXT);`
	for name, c := range map[string]struct {
		schema string
		fine   bool
	}{
		"usual":    {`CREATE TABLE settings(key TEXT, value TEXT); INSERT INTO settings VALUES('threshold', '0.9'); CREATE TABLE folder_notes(path TEXT, description TEXT);` + rest, true},
		"no table": {`CREATE TABLE settings(key TEXT, value TEXT);`, false},
		"endless": {`CREATE VIEW settings AS WITH RECURSIVE x(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM x) SELECT 'threshold' AS key, n AS value FROM x;
			CREATE TABLE folder_notes(path TEXT, description TEXT);` + rest, false},
		"huge value": {`CREATE TABLE settings(key TEXT, value TEXT); CREATE TABLE folder_notes(n INTEGER, description TEXT, path TEXT AS (printf('%.*c', 100000000, 'x')));
			INSERT INTO folder_notes(n, description) VALUES(1, 'a'), (2, 'b');` + rest, false},
	} {
		file := filepath.Join(t.TempDir(), "copy.db")
		db, err := sql.Open("sqlite", "file:"+file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(c.schema); err != nil {
			t.Fatal(name, err)
		}
		_ = db.Close()
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		begin := time.Now()
		if _, err := st.ReadAutoFileMover(t.Context(), data, nil); (err == nil) != c.fine || (err != nil && !errors.Is(err, ErrForeign)) {
			t.Errorf("%s: %v", name, err)
		}
		if took := time.Since(begin); took > 5*time.Second {
			t.Errorf("%s: %s", name, took)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(st.path), "import-*")); len(left) != 0 {
		t.Error(left)
	}
}
