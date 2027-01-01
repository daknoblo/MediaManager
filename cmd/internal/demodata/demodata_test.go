package demodata

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/source"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/store/storetest"
)

func TestSeedCreatesPersistedOfflineDataset(t *testing.T) {
	dir := storetest.Dir(t)
	path := filepath.Join(dir, "mediamanager.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	ctx := context.Background()
	if err := Seed(ctx, st, path, ""); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	settings := cfg.Get()
	if settings.Scan.RunOnStart || settings.Scan.IntervalMinutes != 0 || len(settings.Sources) != 3 {
		t.Fatal("offline fixture must not automatically contact media servers")
	}
	catalog, err := source.Catalog(ctx, st, settings, false, nil)
	if err != nil || len(catalog.Warnings) != 0 || len(catalog.Items) != len(seriesTitles)+len(movieTitles)+3 {
		t.Fatalf("seed catalog is inconsistent: %d items, %v", len(catalog.Items), err)
	}
	entries, revision, err := st.VirtualEntries(ctx)
	if err != nil || len(entries) != 3 {
		t.Fatal("seed virtual membership missing")
	}
	run, err := st.LatestSuccessfulRun(ctx)
	if err != nil || run == nil || len(run.Media) != len(catalog.Items)-1 || // one is only in a media folder
		run.Metadata.Revision != revision || run.Metadata.SourcesToken != settings.SourcesToken() {
		t.Fatalf("seed scan publication inconsistent: %v", err)
	}
	for _, item := range catalog.Items {
		if item.WatchOnly && (len(item.References) != 1 || item.References[0].Type != media.Virtual) {
			t.Fatal("watch-only fixture invented a real owner")
		}
	}
	if findings, err := st.FindingsForRun(ctx, run.ID); err != nil || len(findings) == 0 {
		t.Fatal("seed did not persist findings")
	}
	for email, want := range map[string]int{"admin@example.com": 3, "user@example.com": 6, "curator@example.com": 0} {
		u, err := st.UserByEmail(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		if list, err := st.UserTitles(ctx, u.ID); err != nil || len(list) != want {
			t.Fatalf("list of %s: %d titles, %v", email, len(list), err)
		}
	}
	for email, want := range map[string][2]int{"user@example.com": {4, 3}, "admin@example.com": {0, 1}} {
		u, err := st.UserByEmail(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		_, seen, err := st.HistoryPage(ctx, u.ID, "", "", 1, 0)
		_, unclear, unclearErr := st.ReviewClusters(ctx, u.ID, 1, 0)
		if err != nil || unclearErr != nil || [2]int{seen, unclear} != want {
			t.Fatalf("history of %s: %d titles, %d unclear, %v, %v", email, seen, unclear, err, unclearErr)
		}
	}
	if open, err := st.CountOpenWishes(ctx); err != nil || open != 2 {
		t.Fatalf("%d open wishes, %v", open, err)
	}
	if len(run.Upcoming) == 0 {
		t.Fatal("seed has no release examples")
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := Seed(ctx, st, path, ""); err == nil {
		t.Fatal("seed ignored a database error")
	}
}
