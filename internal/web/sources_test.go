package web

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/i18n"
	"github.com/daknoblo/MediaManager/internal/media"
)

func TestSourceRemovalSharesActionRowAndRequiresConfirmation(t *testing.T) {
	cat, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, locale := range []string{"en", "de"} {
		var b bytes.Buffer
		d := SourcesData{Layout: Layout{T: cat.For(locale)}, Sources: []config.Source{
			config.VirtualSource(),
			{ID: "test-source", Type: media.Jellyfin, Name: "Test", Revision: 2},
		}}
		if err := Sources(d).Render(testContext(), &b); err != nil {
			t.Fatal(err)
		}
		html := b.String()
		start := strings.Index(html, `class="source-actions `)
		if start < 0 {
			t.Fatal("action row missing")
		}
		end := strings.Index(html[start:], "</details>")
		if end < 0 {
			t.Fatal("removal not inside action row")
		}
		row := html[start : start+end]
		for _, part := range []string{"/sources/test-source/libraries", "/sources/test-source/test", `class="ml-auto max-w-full text-right"`, `class="btn-danger cursor-pointer"`, `name="confirm"`, `required`, "/sources/test-source/remove"} {
			if !strings.Contains(row, part) {
				t.Fatalf("action row missing %s", part)
			}
		}
		if strings.Contains(html, "/sources/virtual/remove") {
			t.Fatal("virtual source has removal action")
		}
	}
}

func TestSourceBadgesUseCurrentMembershipAndSafeLinks(t *testing.T) {
	cat, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	v := media.VirtualEntry{Type: media.Movie, TMDBID: 1, Title: "Film"}.Item()
	real := v
	real.WatchOnly = false
	real.References = []media.Reference{{ID: "one", Type: media.Jellyfin, Name: "Server one", URL: "https://one.example/web/#/details?id=same"}}
	ctx := WithProvenance(testContext(), media.Catalog{Items: media.Merge([]media.Item{real, v})}, nil)
	for _, locale := range []string{"en", "de"} {
		var b bytes.Buffer
		if err := MediaSources(cat.For(locale), WatchURL(media.Movie, 1)).Render(ctx, &b); err != nil {
			t.Fatal(err)
		}
		html := b.String()
		if !strings.Contains(html, `aria-label="Server one"`) || !strings.Contains(html, cat.For(locale).T("sources.collection")) || !strings.Contains(html, "https://one.example") {
			t.Fatalf("missing instance references: %s", html)
		}
		if strings.Contains(html, "/collection/add") || strings.Contains(html, "/collection/remove") {
			t.Fatal("source references must not offer collection mutations")
		}
	}
	run := &media.ScanRun{Media: []media.MediaStat{{Type: media.MediaMovie, TMDBID: 1, Provenance: media.Provenance{References: real.References}}}}
	ctx = WithProvenance(testContext(), media.Catalog{Items: []media.Item{v}}, run)
	if got := MediaHref(ctx, real.References[0].URL); got != WatchURL(media.Movie, 1) {
		t.Fatal("removed source still linked")
	}
	ctx = WithProvenance(testContext(), media.Catalog{}, run)
	if Target(ctx, WatchURL(media.Movie, 1)).Watching {
		t.Fatal("removed virtual membership leaked")
	}
	if Target(ctx, "https://www.themoviedb.org/collection/1").ID != 0 {
		t.Fatal("collection offered movie watch action")
	}
}

func TestWatchOnlyExcludedFromOwnedStatsAndIncludedInRetrospective(t *testing.T) {
	cat, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	run := &media.ScanRun{Metadata: media.RunMetadata{Basis: "owned-v1"}, ItemsScanned: 1, Libraries: []media.LibrarySummary{{ID: "a", Total: 1, Scanned: 1}, {ID: media.VirtualID, Total: 1, Scanned: 1}}, Media: []media.MediaStat{
		{Type: media.MediaMovie, Title: "Owned", Runtime: 90, Rating: 8, TMDBID: 1, LibraryID: "a"},
		{Type: media.MediaMovie, Title: "Watched", Runtime: 999, Rating: 9, TMDBID: 2, LibraryID: media.VirtualID, Provenance: media.Provenance{WatchOnly: true}},
	}}
	f := media.Finding{Kind: media.KindMissingMovie, MediaType: media.MediaMovie, Title: "Watched", TMDBID: 2, Provenance: media.Provenance{WatchOnly: true}, Details: `{"releaseDate":"2026-01-01"}`}
	sd := BuildStats(cat.For("en"), StatsInput{Run: run, Findings: []media.Finding{f}})
	if sd.MoviesScanned != 1 || sd.TrackingTitles != 1 || sd.TrackingMissing != 1 || len(sd.LongestMovies) != 1 || sd.LongestMovies[0].Title != "Owned" || sd.TotalGaps != 0 {
		t.Fatalf("watch-only polluted ownership: %+v", sd)
	}
	items, _ := pastItemsFromFindings([]media.Finding{f})
	up := buildUpcoming(cat.For("en"), items, time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), NormalizeUpcomingQuery("past", "all", "all"))
	if up.Movies != 1 {
		t.Fatal("standalone movie missing from retrospective")
	}
}
