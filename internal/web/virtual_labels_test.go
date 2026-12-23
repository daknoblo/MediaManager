package web

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/a-h/templ"
	"github.com/daknoblo/MediaManager/internal/i18n"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
)

func TestVirtualLabelsReplaceRedundantWatchOnlyHint(t *testing.T) {
	catalog, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, locale := range []string{"en", "de"} {
		tr := catalog.For(locale)
		for _, kind := range []string{media.Movie, media.Series} {
			item := (store.VirtualEntry{Type: kind, TMDBID: 42, Title: "Virtual title"}).Item()
			ctx := WithProvenance(context.Background(), media.Catalog{Items: []media.Item{item}}, nil)
			link := WatchURL(kind, 42)
			row := FindingRow{Title: item.Name, FindingMetadata: FindingMetadata{TMDBLink: link}, LibraryID: media.VirtualID, LibraryReferences: item.References}
			for _, component := range []templ.Component{
				FindingsTable(tr, []FindingRow{row}, SortTitle, DirAsc, DataReady),
				MediaSources(tr, link),
			} {
				var b bytes.Buffer
				if err := component.Render(ctx, &b); err != nil {
					t.Fatal(err)
				}
				html := b.String()
				if strings.Contains(html, tr.T("sources.watchOnly")) {
					t.Fatalf("%s %s repeats the watch-only hint next to the virtual label", locale, kind)
				}
				if !strings.Contains(html, tr.T("sources.collection")) {
					t.Fatalf("%s %s lost virtual collection label", locale, kind)
				}
				for _, forbidden := range []string{"/collection/add", "/collection/remove", tr.T("sources.unwatch"), tr.T("sources.watch")} {
					if strings.Contains(html, forbidden) {
						t.Fatalf("%s %s offers a collection action outside the collection page: %s", locale, kind, forbidden)
					}
				}
			}
		}
	}
}
