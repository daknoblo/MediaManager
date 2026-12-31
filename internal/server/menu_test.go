package server

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

const watchURL = "https://media.example.com/web/#/details?id=1"

// arrives puts a movie on the media server.
func (f *accessFixture) arrives(t *testing.T, id string) {
	t.Helper()
	src, ok := f.cfg.Get().Source("audit")
	if !ok {
		src = auditSource(t, f.Server, nil)
	}
	item := media.Item{ID: "audit/" + id, Type: media.Movie, Name: "Movie " + id, ProviderIDs: map[string]string{"Tmdb": id},
		References: []media.Reference{{ID: src.ID, Type: media.Jellyfin, Name: "Secret server", LibraryID: "audit/lib", LibraryName: "Secret library", ItemID: id, URL: watchURL}}}
	if err := testStore(f.Server).SaveSourceAttempt(t.Context(), src.ID, src.Fingerprint(), &media.Snapshot{Libraries: []media.Library{{ID: "audit/lib", Name: "Secret library"}}, Items: []media.Item{item}}, ""); err != nil {
		t.Fatal(err)
	}
}

// Whoever may only wish starts at the own wishes, and wishes right from a card.
func TestAWisherFindsTheWay(t *testing.T) {
	f, _ := historyFixture(t)
	knownTitle(t, f.Server, media.Title{Kind: media.MediaMovie, TMDBID: 8, Name: "Something new", ReleaseDate: "2010-02-03"})
	const who = "carol@example.com"
	f.account(t, who, domain.Wish)
	if body := f.send("GET", "/", who, nil).Body.String(); !strings.Contains(body, `<a href="/wishes" class="nav-link area-tab"`) {
		t.Error("the tab does not lead to the wishes")
	}
	wish := url.Values{"kind": {"movie"}, "id": {"8"}}
	asCard := func(r *http.Request) { r.Header.Set("HX-Request", "true") }
	for range 2 { // asking again changes nothing
		if w := f.send("POST", "/wishes", who, wish, asCard); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), f.catalog.For("en").T("wish.wished")) {
			t.Errorf("%d %s", w.Code, w.Body.String())
		}
	}
	if list, err := testStore(f.Server).AllWishes(t.Context(), domain.WishOpen, 9); err != nil || len(list) != 1 {
		t.Errorf("%d wishes, %v", len(list), err)
	}
	if w := f.send("POST", "/wishes", "bob@example.com", wish, asCard); w.Code != http.StatusForbidden {
		t.Errorf("without the module: %d", w.Code)
	}
}

func TestAnOpenWishComesTrue(t *testing.T) {
	f, _ := historyFixture(t)
	knownTitle(t, f.Server, media.Title{Kind: media.MediaMovie, TMDBID: 8, Name: "Something new", ReleaseDate: "2010-02-03"})
	const who = "carol@example.com"
	f.account(t, who, domain.Wish)
	f.account(t, "erin@example.com", domain.WishApprove)
	f.send("POST", "/wishes", who, url.Values{"kind": {"movie"}, "id": {"8"}})
	settle := func() {
		t.Helper()
		if err := f.wishes.Settle(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	settle()
	open := f.send("GET", "/wishes", "erin@example.com", nil).Body.String()
	id := regexp.MustCompile(`data-request="(\d+)"`).FindStringSubmatch(open)
	if id == nil {
		t.Fatal("the wish ended before the movie was there")
	}
	f.arrives(t, "8")
	settle()
	if body := f.send("GET", "/wishes", "erin@example.com", nil).Body.String(); strings.Contains(body, "data-request") {
		t.Error("somebody still has to decide")
	}
	if w := f.send("POST", "/wishes/"+id[1]+"/decide", "erin@example.com", url.Values{"decision": {"approve"}}); !strings.Contains(w.Header().Get("Location"), "wish-error=gone") {
		t.Errorf("decided afterwards: %s", w.Header().Get("Location"))
	}
	tr := f.catalog.For("en")
	if body := f.send("GET", "/", who, nil).Body.String(); !strings.Contains(body, tr.T("start.decisions.one")) {
		t.Error("the person is not told")
	}
	mine := f.send("GET", "/wishes", who, nil).Body.String()
	if !strings.Contains(mine, tr.T("wish.state.fulfilled")) {
		t.Error("the wish does not say that it came true")
	}
	// Where it can be watched is for everybody, on which server and in which library is not.
	for page, body := range map[string]string{"wishes": mine, "title": f.send("GET", "/title/movie/8", who, nil).Body.String()} {
		if !strings.Contains(body, `href="`+watchURL+`"`) || !strings.Contains(body, tr.T("title.openIn", "Jellyfin")) {
			t.Errorf("%s: no way to the media server", page)
		}
		if strings.Contains(body, "Secret") || strings.Contains(body, "Audit source") {
			t.Errorf("%s: names the server or the library", page)
		}
	}
}

// What only administrators know about neither ends a wish nor gets a link.
func TestHiddenFilesFulfilNoWish(t *testing.T) {
	f := newFilesFixture(t)
	const who = "carol@example.com"
	f.account(t, who, domain.Wish)
	for _, id := range []string{"4", "1"} { // only in the hidden folder, and in both
		w := f.send("POST", "/wishes", who, url.Values{"kind": {"movie"}, "id": {id}})
		if want := map[string]string{"4": "wish=created", "1": "wish-error=owned"}[id]; !strings.Contains(w.Header().Get("Location"), want) {
			t.Fatalf("%s: %s", id, w.Header().Get("Location"))
		}
	}
	if err := f.wishes.Settle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if list, err := testStore(f.Server).AllWishes(t.Context(), domain.WishOpen, 9); err != nil || len(list) != 1 {
		t.Errorf("%d open wishes, %v", len(list), err)
	}
	for _, id := range []string{"4", "1"} {
		if body := f.send("GET", "/title/movie/"+id, who, nil).Body.String(); strings.Contains(body, "data-watch-here") || strings.Contains(body, "/versions") {
			t.Errorf("%s: a link gives the file away", id)
		}
	}
}

func TestVersionsOfOneTitle(t *testing.T) {
	f := newFilesFixture(t)
	page := f.send("GET", "/title/movie/1", "viewer@example.com", nil).Body.String()
	link := regexp.MustCompile(`href="(/versions\?[^"]+)"[^>]*data-versions-link`).FindStringSubmatch(page)
	if link == nil {
		t.Fatal("the title page does not lead to its versions")
	}
	if body := f.send("GET", link[1], "viewer@example.com", nil).Body.String(); strings.Count(body, "data-group=") != 1 || !strings.Contains(body, "data-only-title") {
		t.Error("not exactly this title is shown")
	}
	// A title others must not know about looks like one with a single version.
	for _, title := range []string{"movie:4", "movie:99", "nonsense"} {
		w := f.send("GET", "/versions?title="+title, "viewer@example.com", nil)
		if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "Pale Horizon") {
			t.Errorf("%s: %d", title, w.Code)
		}
	}
}

// The trial run is in the menu while it is of use. Its page always answers.
func TestTheTrialRunLeavesTheMenu(t *testing.T) {
	f := newFilesFixture(t)
	const entry = `<a href="/intake/compare" class="nav-link`
	offered := func() bool {
		return strings.Contains(f.send("GET", "/logs", "viewer@example.com", nil).Body.String(), entry)
	}
	preview := func(on bool) {
		t.Helper()
		if _, err := f.cfg.UpdateGlobals(func(c *config.Settings) error { c.Safety.WhatIf = on; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	preview(true)
	if !offered() {
		t.Error("missing in the preview mode")
	}
	preview(false)
	if offered() {
		t.Error("offered although there is nothing to compare")
	}
	if w := f.send("GET", "/intake/compare", "viewer@example.com", nil); w.Code != http.StatusOK {
		t.Errorf("the address answers %d", w.Code)
	}
}
