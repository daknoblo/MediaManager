package library

import (
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/media"
)

func TestCollectionOwnershipRequiresVerifiedCurrentInventory(t *testing.T) {
	now := time.Date(2026, 9, 16, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		change func(*media.ScanRun, *media.ScanRun)
		want   string
	}{
		{"complete", func(_, _ *media.ScanRun) {}, media.OwnershipComplete},
		{"missing episode", func(r, _ *media.ScanRun) { r.Media[0].LibraryAvailability.Complete = false }, media.OwnershipPartial},
		{"no released episodes", func(r, _ *media.ScanRun) { r.Media[0].LibraryAvailability.ReleasedEpisodes = 0 }, media.OwnershipUnverified},
		{"legacy assessment", func(r, _ *media.ScanRun) { r.Media[0].LibraryAvailability = nil }, media.OwnershipUnverified},
		{"legacy run", func(r, _ *media.ScanRun) { r.Metadata.Basis = "" }, media.OwnershipUnverified},
		{"pending", func(r, _ *media.ScanRun) { r.Metadata.Pending = true }, media.OwnershipUnverified},
		{"metadata failed", func(r, _ *media.ScanRun) { r.Media[0].MetadataUnavailable = true }, media.OwnershipUnverified},
		{"warning about another title", func(r, _ *media.ScanRun) { r.Metadata.Warnings = []string{"unresolved"} }, media.OwnershipComplete},
		{"uncertain", func(r, _ *media.ScanRun) { r.Media[0].Unconfirmed = true }, media.OwnershipUnverified},
		{"stale source", func(r, _ *media.ScanRun) { r.Media[0].References[0].Stale = true }, media.OwnershipUnverified},
		{"specials changed", func(r, _ *media.ScanRun) { r.Media[0].LibraryAvailability.IncludeSpecials = true }, media.OwnershipUnverified},
		{"latest failed", func(_, latest *media.ScanRun) { latest.ID++; latest.Status = media.StatusError }, media.OwnershipUnverified},
		{"latest running", func(_, latest *media.ScanRun) { latest.ID++; latest.Status = media.StatusRunning }, media.OwnershipUnverified},
		{"virtual only", func(r, _ *media.ScanRun) { r.Media[0].WatchOnly = true }, ""},
		{"no real reference", func(r, _ *media.ScanRun) { r.Media[0].References[0].Type = media.Virtual }, ""},
		{"new episode due", func(r, _ *media.ScanRun) {
			r.Upcoming = []media.UpcomingItem{{Kind: media.UpcomingEpisode, TMDBID: 42, ReleaseDate: "2026-09-16"}}
		}, media.OwnershipUnverified},
		{"future episode", func(r, _ *media.ScanRun) {
			r.Upcoming = []media.UpcomingItem{{Kind: media.UpcomingEpisode, TMDBID: 42, ReleaseDate: "2026-09-17"}}
		}, media.OwnershipComplete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			finished := now.Add(-time.Hour)
			run := &media.ScanRun{ID: 1, Status: media.StatusSuccess, FinishedAt: &finished, Metadata: media.RunMetadata{Basis: "owned-v1"}, Media: []media.MediaStat{{
				Type: media.MediaSeries, TMDBID: 42,
				Provenance:          media.Provenance{References: []media.Reference{{ID: "real", Type: media.Jellyfin}}},
				LibraryAvailability: &media.LibraryAvailability{Complete: true, ReleasedEpisodes: 3},
			}}}
			latest := *run
			tc.change(run, &latest)
			entries := []media.VirtualEntry{{Type: media.Series, TMDBID: 42}, {Type: media.Movie, TMDBID: 42}}
			got := collectionOwnership(entries, run, &latest, false, false, now)
			if got[media.Key(media.Series, 42)] != tc.want || got[media.Key(media.Movie, 42)] != "" {
				t.Fatalf("unexpected ownership: %+v, want %s for series only", got, tc.want)
			}
			if tc.want == media.OwnershipComplete && collectionOwnership(entries, run, &latest, false, true, now)[media.Key(media.Series, 42)] != media.OwnershipUnverified {
				t.Fatal("active recomputation should not confirm completeness")
			}
		})
	}
}

func TestHiddenMediaFoldersLoseTheirNameInOldResults(t *testing.T) {
	refs := []media.Reference{{ID: media.Virtual}, {LibraryID: "disk/2", LibraryName: "open"}}
	for _, c := range []struct {
		id, name string
		refs     []media.Reference
		want     string
	}{{"disk/1", "secret", refs, "open"}, {"disk/2", "open", refs, "open"}, {"disk/1", "secret", refs[:1], ""}, {"home/1", "Movies", refs, "Movies"}} {
		if _, got := currentLibrary(c.id, c.name, c.refs); got != c.want {
			t.Errorf("%s: %q, want %q", c.id, got, c.want)
		}
	}
}
