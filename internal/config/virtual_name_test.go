package config

import (
	"testing"

	"github.com/daknoblo/MediaManager/internal/media"
)

func TestLegacyVirtualSourceNameUpdatesWithoutRenamingUserSources(t *testing.T) {
	dir := t.TempDir()
	m, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.AddSource(Source{ID: "real", Type: media.Jellyfin, Name: "Watch collection", Enabled: true, Jellyfin: JellyfinSettings{URL: "https://jf.example", APIKey: "fixture-key"}}); err != nil {
		t.Fatal(err)
	}
	data, err := m.ExportStored()
	if err != nil {
		t.Fatal(err)
	}
	disk := decodeExport(t, data)
	for i := range disk.Sources {
		if disk.Sources[i].ID == media.VirtualID {
			disk.Sources[i].Name = "Watch collection"
		}
	}
	overwriteStored(t, m, disk)
	for i := 0; i < 2; i++ {
		m, err = Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		v, ok := m.Get().Source(media.VirtualID)
		if !ok || v.Name != media.VirtualName || !v.Enabled || len(m.Get().Sources) != 2 {
			t.Fatalf("virtual source rename changed identity or count: %+v", v)
		}
		real, _ := m.Get().Source("real")
		if real.Name != "Watch collection" || real.Jellyfin.APIKey != "fixture-key" {
			t.Fatal("renaming the built-in collection affected a user source")
		}
	}
	data, err = m.ExportStored()
	if err != nil {
		t.Fatal(err)
	}
	disk = decodeExport(t, data)
	for _, src := range disk.Sources {
		if src.ID == media.VirtualID && src.Name != media.VirtualName {
			t.Fatal("configuration export retained the old built-in name")
		}
	}
}
