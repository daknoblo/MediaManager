// Package storetest gives tests databases that are already migrated. Running all migrations
// takes longer than most tests, so that is done once for each test binary.
package storetest

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/daknoblo/MediaManager/internal/store"
)

var blank = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "mm-blank-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	at := filepath.Join(dir, "db")
	st, err := store.Open(at)
	if err != nil {
		return nil, err
	}
	if err := st.Close(); err != nil {
		return nil, err
	}
	return os.ReadFile(at)
})

// At puts an empty database there, for store.Open, and returns the path.
func At(t testing.TB, elem ...string) string {
	t.Helper()
	raw, err := blank()
	if err != nil {
		t.Fatal(err)
	}
	at := filepath.Join(elem...)
	if err := os.MkdirAll(filepath.Dir(at), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return at
}

// Dir returns a new directory for config.Load with an empty database.
func Dir(t testing.TB) string {
	t.Helper()
	dir := t.TempDir()
	At(t, dir, "mediamanager.db")
	return dir
}
