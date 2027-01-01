package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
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
	// Only what is not there can be wished for, and only by those who may.
	settings := f.cfg.Get()
	settings.TMDB.APIKey = "fixture"
	if err := f.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	fakeTMDB(t, map[string]string{
		"/search/movie": `{"results":[{"id":7,"title":"Secret favourite","release_date":"2001-02-03"}]}`,
		"/search/multi": `{"results":[{"id":42,"media_type":"tv","name":"Owned series","first_air_date":"2020-02-03"},{"id":7,"media_type":"movie","title":"Secret favourite","release_date":"2001-02-03"}]}`,
		"/search/tv":    `{"results":[{"id":42,"name":"Owned series","first_air_date":"2020-02-03"}]}`,
	})
	for account, want := range map[string]int{who: 1, "bob@example.com": 0} {
		body := f.send("GET", "/search?q=secret", account, nil).Body.String()
		if !strings.Contains(body, "Secret favourite") || strings.Count(body, "btn-wish") != want {
			t.Errorf("%s: %d buttons, want %d", account, strings.Count(body, "btn-wish"), want)
		}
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
	if body := f.send("GET", "/wishes?state=fulfilled", "erin@example.com", nil).Body.String(); strings.Count(body, "Something new") == 0 {
		t.Error("whoever decides does not find it any more")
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
	if w := f.send("POST", "/versions/ask", testAdmin, url.Values{"title": {"movie:1"}, "group": {"x"}}); !strings.Contains(w.Header().Get("Location"), "title=movie%3A1") {
		t.Errorf("asking leaves the title: %s", w.Header().Get("Location"))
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
	if w := f.send("GET", "/intake/compare", "viewer@example.com", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), entry) {
		t.Errorf("the address answers %d, or the menu does not show where one is", w.Code)
	}
	// What was decided about hidden files gives nothing away, also if they became hidden later.
	st := testStore(f.Server)
	folders, err := st.Folders(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	decide := func(source, target string, concealed bool) {
		t.Helper()
		if err := st.SaveDecisions(t.Context(), []store.SortDecision{{FolderID: folders[0].ID, Item: source, Source: source, Size: 1, ModTime: 1, Action: "move", Target: target, Concealed: concealed}}); err != nil {
			t.Fatal(err)
		}
	}
	decide("loading/a.mkv", "Kino/a.mkv", true)
	decide("loading/b.mkv", "Tresor/b.mkv", false)
	if offered() {
		t.Error("the menu tells that there is something hidden")
	}
	if !strings.Contains(f.send("GET", "/logs", testAdmin, nil).Body.String(), entry) {
		t.Error("missing for the administrator")
	}
	decide("loading/c.mkv", "Kino/c.mkv", false)
	if !offered() {
		t.Error("missing although there is something to compare")
	}
}

// It is looked at once and only while nothing is reset.
func TestWishesAreLookedAfter(t *testing.T) {
	f, _ := historyFixture(t)
	knownTitle(t, f.Server, media.Title{Kind: media.MediaMovie, TMDBID: 8, Name: "Something new", ReleaseDate: "2010-02-03"})
	f.account(t, "carol@example.com", domain.Wish)
	f.send("POST", "/wishes", "carol@example.com", url.Values{"kind": {"movie"}, "id": {"8"}})
	f.arrives(t, "8")
	run := func(patience time.Duration) int {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); f.wishes.Run(ctx, f.cfg.Gate()) }()
		defer func() { cancel(); <-done }()
		for end := time.Now().Add(patience); ; time.Sleep(5 * time.Millisecond) {
			list, err := testStore(f.Server).AllWishes(t.Context(), domain.WishFulfilled, 9)
			if err != nil {
				t.Fatal(err)
			}
			if len(list) > 0 || time.Now().After(end) {
				return len(list)
			}
		}
	}
	lease, err := f.cfg.Gate().TryReset()
	if err != nil {
		t.Fatal(err)
	}
	if n := run(100 * time.Millisecond); n != 0 {
		t.Error("a wish changed during a reset")
	}
	lease.Finish(0, 0, false)
	if n := run(10 * time.Second); n != 1 {
		t.Errorf("%d wishes have come true", n)
	}
}

// The list for everybody is loaded again by itself, with the same buttons.
func TestSuggestionsKeepTheirWishButtons(t *testing.T) {
	f := newAccessFixture(t)
	old := http.DefaultTransport
	http.DefaultTransport = suggestionCacheTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"results":[{"id":900,"title":"Cached recommendation","name":"Cached recommendation"}]}`)), Request: r}, nil
	})
	defer func() { http.DefaultTransport = old }()
	f.suggest.Generate()
	waitSuggestionRefresh(t, f.suggest)
	f.account(t, "carol@example.com", domain.Wish)
	asPart := func(r *http.Request) { r.Header.Set("HX-Request", "true") }
	for _, page := range []*httptest.ResponseRecorder{
		f.send("GET", "/suggestions", "carol@example.com", nil),
		f.send("GET", "/partials/suggestions", "carol@example.com", nil, asPart),
		f.send("POST", "/suggestions/generate", "carol@example.com", url.Values{}, asPart),
	} {
		body := page.Body.String()
		if !strings.Contains(body, "btn-wish") {
			t.Errorf("%d: no button to wish", page.Code)
		}
		// A movie and a series can have the same number.
		card := func(path string) string {
			_, rest, _ := strings.Cut(body, `href="`+path+`"`)
			_, rest, _ = strings.Cut(rest, `class="suggestion-actions`)
			part, _, _ := strings.Cut(rest, `class="suggestion-actions`)
			return part
		}
		if c := card("/title/tv/900"); !strings.Contains(c, `href="/title/tv/900#wish"`) || !strings.Contains(c, `name="kind" value="tv"`) || strings.Contains(c, `action="/wishes"`) {
			t.Errorf("series: %s", c)
		}
		if c := card("/title/movie/900"); !strings.Contains(c, `action="/wishes"`) || !strings.Contains(c, `name="kind" value="movie"`) {
			t.Errorf("movie: %s", c)
		}
	}
	waitSuggestionRefresh(t, f.suggest)
}

// Nobody reads that a title is there and the wish for it still open.
func TestAWishIsNeverOpenOnceItsTitleIsThere(t *testing.T) {
	f := newFilesFixture(t)
	f.account(t, "wisher@example.com", domain.Wish)
	if w := f.send("POST", "/wishes", "wisher@example.com", url.Values{"kind": {"movie"}, "id": {"5"}}); w.Header().Get("Location") != "/title/movie/5?wish=created" {
		t.Fatalf("%d %s", w.Code, w.Header().Get("Location"))
	}
	st := testStore(f.Server)
	open := func() int {
		n, err := st.CountOpenWishes(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	f.put(t, "Kino/Glass Lantern (2003)/Glass.Lantern.2003.mkv", 70)
	if err := f.files.Scan(t.Context(), domain.SystemActor(), 0); err != nil {
		t.Fatal(err)
	}
	f.work(t)
	if open() != 1 {
		t.Fatal("it was settled before anybody looked")
	}
	f.send("GET", "/wishes", "wisher@example.com", nil)
	if open() != 0 {
		t.Error("the wish is still open")
	}
}
