package config

import (
	"sync"
	"testing"
)

func TestSourceUpdatesAreTargetedAndRevisionChecked(t *testing.T) {
	m, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		if err := m.AddSource(Source{ID: id, Type: "jellyfin", Name: id, Enabled: true, Jellyfin: JellyfinSettings{URL: "https://" + id + ".example", APIKey: "key"}}); err != nil {
			t.Fatal(err)
		}
	}
	staleGlobals := m.Get()
	var wg sync.WaitGroup
	for _, id := range []string{"a", "b"} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			if err := m.UpdateSource(id, 1, func(s *Source) error { s.Name = id + " updated"; return nil }); err != nil {
				t.Error(err)
			}
		}(id)
	}
	wg.Wait()
	if _, err := m.UpdateGlobals(func(current *Settings) error {
		current.Locale = staleGlobals.Locale
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		src, _ := m.Get().Source(id)
		if src.Name != id+" updated" {
			t.Fatal("lost concurrent source edit")
		}
	}
	if err := m.UpdateSource("a", 1, func(s *Source) error { return nil }); err == nil {
		t.Fatal("stale source edit accepted")
	}
	if err := m.RemoveSource("virtual", 0); err == nil {
		t.Fatal("virtual collection deleted")
	}
	if err := m.UpdateSource("virtual", 0, func(s *Source) error { s.Enabled = false; return nil }); err == nil {
		t.Fatal("virtual collection disabled")
	}
	if err := m.UpdateSource("a", 2, func(s *Source) error { s.Jellyfin.URL = "https://other.example"; return nil }); err == nil {
		t.Fatal("key rebound to another server")
	}
}
