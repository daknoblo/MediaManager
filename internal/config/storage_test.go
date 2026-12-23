package config

import (
	"encoding/json"
	"testing"
)

// overwriteStored replaces the persisted settings with an edited export, as an
// older build or a manual edit would leave them.
func overwriteStored(t *testing.T, m *Manager, st stored) {
	t.Helper()
	if err := m.persist(st); err != nil {
		t.Fatal(err)
	}
}

func readStoredSettings(t *testing.T, m *Manager) stored {
	t.Helper()
	st, ok, err := m.readStored()
	if err != nil || !ok {
		t.Fatalf("stored settings unavailable: %v", err)
	}
	return st
}

func decodeExport(t *testing.T, data []byte) stored {
	t.Helper()
	var st stored
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatal(err)
	}
	return st
}
