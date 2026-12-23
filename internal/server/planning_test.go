package server

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/gaps"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/source"
	"github.com/daknoblo/MediaManager/internal/store"
)

// planningFixture has one owned series with a gap, and two people.
func planningFixture(t *testing.T) *accessFixture {
	t.Helper()
	fakeTMDB(t, map[string]string{"/movie/7": `{"id":7,"title":"Secret favourite","release_date":"2001-02-03"}`})
	f := newAccessFixture(t)
	st := testStore(f.Server)
	one := 1
	items := []media.Item{{ID: "audit/series", Type: media.Series, Name: "Owned series", ProductionYear: 2020, ProviderIDs: map[string]string{"Tmdb": "42"},
		Episodes: []media.Item{{ParentIndexNumber: &one, IndexNumber: &one}}}}
	auditSource(t, f.Server, items)
	c, err := source.Catalog(t.Context(), st, f.cfg.Get(), false, nil)
	if err != nil {
		t.Fatal(err)
	}
	result, err := gaps.New(c, &collectionTMDB{calls: map[int]int{}}, f.cfg.Get(), nil).Run(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	auditPublish(t, f.Server, c, result)
	knownTitle(t, f.Server, media.Title{Kind: media.MediaSeries, TMDBID: 42, Name: "Owned series", Seasons: []media.Season{{Number: 1, EpisodeCount: 2}}})
	knownTitle(t, f.Server, media.Title{Kind: media.MediaMovie, TMDBID: 7, Name: "Secret favourite", ReleaseDate: "2001-02-03"})
	f.account(t, "alice@example.com", f.roleID(t, "User"))
	f.account(t, "bob@example.com", f.roleID(t, "User"))
	return f
}

func TestPersonalListsStayPrivate(t *testing.T) {
	f := planningFixture(t)
	var logs bytes.Buffer
	f.log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	f.handler = f.Handler()
	form := url.Values{"kind": {"movie"}, "id": {"7"}, "status": {"watching"}}
	// Whoever sends the form, a foreign user ID in it means nothing.
	form.Set("user_id", strconv.FormatInt(f.admin.UserID, 10))
	if w := f.send("POST", "/watchlist?user=bob@example.com", "alice@example.com", form); w.Code != http.StatusSeeOther {
		t.Fatalf("status %d", w.Code)
	}
	f.send("GET", "/title/movie/7", "alice@example.com", nil)
	f.send("GET", "/title/movie/987654", "alice@example.com", nil)

	pages := []string{"/", "/watchlist", "/calendar", "/discover", "/library", "/collection", "/suggestions", "/profile"}
	for _, path := range pages {
		for _, other := range []string{"bob@example.com", testAdmin} {
			w := f.send("GET", path, other, nil)
			if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "Secret favourite") {
				t.Errorf("%s for %s: status %d, or it shows somebody else's title", path, other, w.Code)
			}
		}
	}
	if w := f.send("GET", "/watchlist", "alice@example.com", nil); !strings.Contains(w.Body.String(), "Secret favourite") {
		t.Error("the own list is empty")
	}
	for _, path := range []string{"/logs", "/partials/log", "/partials/activity", "/audit", "/export/sync", "/export/settings", "/users", "/gaps", "/stats"} {
		w := f.send("GET", path, testAdmin, nil)
		if body := w.Body.String(); w.Code != http.StatusOK || strings.Contains(body, "Secret favourite") || strings.Contains(body, "movie/7") {
			t.Errorf("%s shows administrators what somebody watches (status %d)", path, w.Code)
		}
	}
	for _, e := range f.audited(t) {
		if e.Action == "watchlist.update" && (e.ObjectID != "" || e.Detail != "" || e.ObjectType != "") {
			t.Errorf("the audit log names a title: %+v", e)
		}
	}
	if text := logs.String(); !strings.Contains(text, "/title/…") || strings.Contains(text, "Secret favourite") || strings.Contains(text, "movie/7") || strings.Contains(text, "987654") {
		t.Errorf("the log tells what somebody watches:\n%s", text)
	}
}

func TestMembersLearnOnlyWhetherATitleIsOwned(t *testing.T) {
	f := planningFixture(t)
	list, err := f.library.Titles(t.Context(), f.admin, library.ListQuery{Query: "OWNED"})
	if err != nil || list.Total != 1 || list.Titles[0].State != media.OwnershipPartial {
		t.Errorf("administrators see the state: %+v, %v", list, err)
	}
	bob, err := testStore(f.Server).UserByEmail(t.Context(), "bob@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if list, err = f.library.Titles(t.Context(), domain.UserActor(bob), library.ListQuery{}); err != nil || len(list.Titles) != 1 || list.Total != 0 || list.Pages != 0 {
		t.Errorf("others see the size of the library: %+v, %v", list, err)
	}
	if list, err = f.library.Titles(t.Context(), domain.UserActor(bob), library.ListQuery{Page: 900}); err != nil || len(list.Titles) != 0 || list.Query.Page != 900 {
		t.Errorf("a page beyond the end reveals the last one: %+v, %v", list, err)
	}
	if _, err := f.library.Track(t.Context(), f.admin, media.Series, 42); err != nil {
		t.Fatal(err)
	}
	secrets := []string{"Audit source", "jellyfin", "data-library-state", "link-jellyfin", "data-collection-ownership", "1 of 2", f.catalog.For("en").T("sources.updating"), f.catalog.For("en").T("library.total", 1), ">Gaps<"}
	seen := false
	for _, secret := range secrets {
		seen = seen || strings.Contains(f.send("GET", "/title/tv/42", testAdmin, nil).Body.String(), secret)
	}
	if !seen {
		t.Fatal("the fixture shows administrators nothing worth hiding")
	}
	for path, want := range map[string]string{
		"/title/tv/42":   `data-owned="true"`,
		"/title/movie/7": `data-owned="false"`,
		"/library":       "Owned series",
		"/collection":    f.catalog.For("en").T("title.owned"),
	} {
		body := f.send("GET", path, "bob@example.com", nil).Body.String()
		if !strings.Contains(body, want) {
			t.Errorf("%s does not tell whether the title is owned", path)
		}
		for _, secret := range secrets {
			if strings.Contains(body, secret) {
				t.Errorf("%s reveals %q", path, secret)
			}
		}
	}
	if w := f.send("GET", "/gaps", "bob@example.com", nil); w.Code != http.StatusForbidden {
		t.Errorf("gaps: %d", w.Code)
	}
	if w := f.send("POST", "/providers/8/group", "bob@example.com", url.Values{"group": {"x"}}); w.Code != http.StatusForbidden {
		t.Errorf("shared grouping: %d", w.Code)
	}
}

func TestStatusChangesWorkWithAndWithoutScripts(t *testing.T) {
	f := planningFixture(t)
	form := url.Values{"kind": {"tv"}, "id": {"42"}, "status": {"planned"}, "control": {"quick"}}
	w := f.send("POST", "/watchlist", "bob@example.com", form, func(r *http.Request) {
		r.Header.Set("Referer", "https://media.example.com/discover?f=1&genre=18&page=3")
	})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/discover?f=1&genre=18&page=3" {
		t.Fatalf("plain form: %d %s", w.Code, w.Header().Get("Location"))
	}
	htmx := func(r *http.Request) { r.Header.Set("HX-Request", "true") }
	w = f.send("POST", "/watchlist", "bob@example.com", form, htmx)
	if body := w.Body.String(); w.Code != http.StatusOK || strings.Contains(body, "<html") || !strings.Contains(body, `href="/title/tv/42"`) {
		t.Fatalf("fragment: %d %s", w.Code, body)
	}
	form.Set("status", "nonsense")
	if w = f.send("POST", "/watchlist", "bob@example.com", form, htmx); !strings.Contains(w.Body.String(), `role="alert"`) {
		t.Fatalf("failure is silent: %s", w.Body.String())
	}
	if w = f.send("POST", "/watchlist", "bob@example.com", form); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid status: %d", w.Code)
	}
}

func TestReturnPathStaysOnThisSite(t *testing.T) {
	f := planningFixture(t)
	for referer, want := range map[string]string{
		"https://media.example.com/title/tv/42?season=1":         "/title/tv/42",
		"https://media.example.com/title/tv/42/../../evil":       "/",
		"https://media.example.com//evil.example.com":            "/",
		"https://evil.example.com/watchlist":                     "/",
		"https://media.example.com/watchlist?status=planned":     "/watchlist?status=planned",
		"https://media.example.com/watchlist?x=%0d%0aSet-Cookie": "/watchlist?x=%0D%0ASet-Cookie",
		"javascript:alert(1)":                                    "/",
	} {
		w := f.send("POST", "/watchlist", "bob@example.com", url.Values{"kind": {"tv"}, "id": {"42"}, "status": {"planned"}},
			func(r *http.Request) { r.Header.Set("Referer", referer) })
		if got := w.Header().Get("Location"); w.Code != http.StatusSeeOther || got != want {
			t.Errorf("%s leads to %q, want %q (status %d)", referer, got, want, w.Code)
		}
	}
}

func TestFactoryResetKeepsAccountsAndTheirLists(t *testing.T) {
	f := planningFixture(t)
	f.send("POST", "/watchlist", "alice@example.com", url.Values{"kind": {"movie"}, "id": {"7"}, "status": {"planned"}})
	if _, err := f.library.Track(t.Context(), f.admin, media.Series, 42); err != nil {
		t.Fatal(err)
	}
	st := testStore(f.Server)
	if _, err := st.ResetData(t.Context(), store.ResetFactory); err != nil {
		t.Fatal(err)
	}
	if w := f.send("GET", "/watchlist", "alice@example.com", nil); !strings.Contains(w.Body.String(), "Secret favourite") {
		t.Error("the reset deleted a personal list")
	}
	if entries, _, err := st.VirtualEntries(t.Context()); err != nil || len(entries) != 0 {
		t.Errorf("shared collection after the reset: %+v, %v", entries, err)
	}
	if got, err := st.Title(t.Context(), media.MediaSeries, 42, store.UseNone); err != nil || got != nil {
		t.Errorf("metadata after the reset: %+v, %v", got, err)
	}
}
