package web

import (
	"bytes"
	"strings"
	"testing"

	"github.com/a-h/templ"
	"github.com/daknoblo/MediaManager/internal/i18n"
	"github.com/daknoblo/MediaManager/internal/media"
)

func TestStatsControlsPrecedeResults(t *testing.T) {
	tr := testTranslator(t)
	for _, tc := range []struct {
		card             templ.Component
		control, results string
	}{
		{ratedListLib("Library", nil, "Top", make([]StatsRated, 11), "", "Show"), "rated-limit", "rated-list"},
		{completionCard(tr, []StatsCompletion{{}}, 50), "rated-limit", "rated-list"},
		{seasonRatingCard(tr, []StatsSeasonRatings{{}}), "rated-limit", "rated-list"},
		{UpcomingContent(tr, StatsUpcoming{HasAny: true}), `id="upcoming-type"`, "grid-cols-2"},
	} {
		var b bytes.Buffer
		if err := tc.card.Render(testContext(), &b); err != nil {
			t.Fatal(err)
		}
		control, results := strings.Index(b.String(), tc.control), strings.Index(b.String(), tc.results)
		if control < 0 || control >= results {
			t.Errorf("%s must precede %s", tc.control, tc.results)
		}
	}
}

// A title that only lies in a media folder has no address on a media server.
func TestStatsLeadOutsideOnlyToWhatIsThere(t *testing.T) {
	item := (media.VirtualEntry{Type: media.Movie, TMDBID: 8, Title: "On the disk"}).Item()
	item.WatchOnly = false
	item.References = []media.Reference{{ID: media.Disk, Type: media.Disk, URL: "/title/movie/8"}}
	ctx := WithProvenance(testContext(), media.Catalog{Items: media.Merge([]media.Item{item})}, nil)
	var b bytes.Buffer
	if err := outside(WatchURL(media.Movie, 8), "").Render(ctx, &b); err != nil {
		t.Fatal(err)
	}
	if html := b.String(); !strings.Contains(html, `href="`+WatchURL(media.Movie, 8)+`"`) || !strings.Contains(html, `title="TMDB"`) {
		t.Error(html)
	}
}

func TestStatsTitlesAndUpcomingTilesDoNotRepeatSourceBadges(t *testing.T) {
	catalog, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	virtual := (media.VirtualEntry{Type: media.Series, TMDBID: 42, Title: "Example series"}).Item()
	real := virtual
	real.WatchOnly = false
	realURL := "https://media.example/web/#/details?id=series"
	real.References = []media.Reference{{ID: "server", Type: media.Jellyfin, Name: "Example server", URL: realURL}}
	for _, locale := range []string{"en", "de"} {
		tr := catalog.For(locale)
		ctx := WithProvenance(WithActionTranslator(testContext(), tr), media.Catalog{Items: media.Merge([]media.Item{real, virtual})}, nil)
		for _, component := range []templ.Component{
			titleLink(virtual.Name, WatchURL(media.Series, 42)),
			upcomingTile(UpcomingEntry{Title: virtual.Name, Link: WatchURL(media.Series, 42)}),
		} {
			var b bytes.Buffer
			if err := component.Render(ctx, &b); err != nil {
				t.Fatal(err)
			}
			html := b.String()
			if strings.Contains(html, "Example server") || strings.Contains(html, tr.T("sources.collection")) {
				t.Fatal("statistics still repeat source/virtual badges beside a title")
			}
			if strings.Count(html, `href="`+realURL+`"`) != 1 || !strings.Contains(html, virtual.Name) {
				t.Fatal("the actual title link was removed or duplicated")
			}
			if strings.Count(html, `href="/title/tv/42"`) != 1 {
				t.Fatal("the title does not lead to its page")
			}
		}
		var b bytes.Buffer
		if err := MediaSources(tr, WatchURL(media.Series, 42)).Render(ctx, &b); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(b.String(), "Example server") {
			t.Fatal("statistics cleanup changed source references on other pages")
		}
	}
}
