package server

import (
	"github.com/daknoblo/MediaManager/internal/config"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

// A title TMDB does not know has a page for everybody, without anything that needs TMDB.
func TestTitlesTMDBDoesNotKnow(t *testing.T) {
	f := newFilesFixture(t)
	f.account(t, "plain@example.com", domain.Wish)
	f.account(t, "sorter@example.com", domain.LibraryView, domain.Sort, domain.Download)
	page := f.send("GET", "/files/review", "sorter@example.com", nil).Body.String()
	link := regexp.MustCompile(`href="(/files/\d+)/assign"`).FindStringSubmatch(page)
	if link == nil {
		t.Fatal("no unclear file")
	}
	if body := f.send("GET", link[1]+"/assign", "sorter@example.com", nil).Body.String(); !strings.Contains(body, "data-own-form") {
		t.Error("the page offers no name of one's own")
	}
	name := url.Values{"kind": {"docs"}, "title": {"Nobody <b>knows</b> me"}, "year": {"1999"}, "season": {"1"}, "episodes": {""}}
	if w := f.send("POST", link[1]+"/name", "viewer@example.com", name); w.Code != http.StatusForbidden {
		t.Errorf("without the module: %d", w.Code)
	}
	for _, bad := range []url.Values{{"kind": {"docs"}}, {"kind": {"x"}, "title": {"A"}}, {"kind": {"movie"}, "title": {"A"}, "year": {"x"}}} {
		if w := f.send("POST", link[1]+"/name", "sorter@example.com", bad); !strings.Contains(w.Header().Get("Location"), "error=invalid") {
			t.Errorf("%v: %s", bad, w.Header().Get("Location"))
		}
	}
	if w := f.send("POST", link[1]+"/name", "sorter@example.com", name); w.Header().Get("Location") != link[1]+"?done=named" {
		t.Fatalf("%d %s", w.Code, w.Header().Get("Location"))
	}
	list := f.send("GET", "/library", "plain@example.com", nil).Body.String()
	own := regexp.MustCompile(`href="(/title/own/\d+)"`).FindStringSubmatch(list)
	if own == nil || !strings.Contains(list, "data-own") || strings.Contains(list, "<b>knows") {
		t.Fatal("the title is missing in the list, or not escaped")
	}
	for who, sees := range map[string]bool{"plain@example.com": false, "viewer@example.com": true, "sorter@example.com": true, testAdmin: true} {
		w := f.send("GET", own[1], who, nil)
		body := w.Body.String()
		if w.Code != http.StatusOK || !strings.Contains(body, "data-own") || strings.Contains(body, "Niemand kennt mich") != sees {
			t.Errorf("%s: %d, files %v", who, w.Code, !sees)
		}
		for _, no := range []string{`action="/releases"`, `action="/wishes"`, `action="/watchlist"`, "themoviedb.org"} {
			if strings.Contains(body, no) {
				t.Errorf("%s: %s", who, no)
			}
		}
		if strings.Contains(body, own[1]+"/link") || strings.Contains(body, `id="link"`) != (who == "sorter@example.com" || who == testAdmin) {
			t.Errorf("%s: connecting is offered to the wrong people", who)
		}
	}
	// No number of it reaches anything that asks TMDB.
	id := strings.TrimPrefix(own[1], "/title/own/")
	for _, path := range []string{"/title/movie/-" + id, "/title/own/99", "/title/own/-" + id, "/title/own/x"} {
		if w := f.send("GET", path, testAdmin, nil); w.Code == http.StatusOK {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	if w := f.send("POST", "/releases", "sorter@example.com", url.Values{"kind": {"movie"}, "id": {"-" + id}, "purpose": {"missing"}}); strings.HasPrefix(w.Header().Get("Location"), "/releases/") {
		t.Error("releases of it are looked for")
	}
	if w := f.send("POST", "/wishes", "plain@example.com", url.Values{"kind": {"movie"}, "id": {"-" + id}}); w.Code != http.StatusBadRequest {
		t.Errorf("a wish for it: %d", w.Code)
	}
	// Connecting it with a title of TMDB.
	if body := f.send("GET", own[1]+"?kind=movie&q=Glass+Lantern", "sorter@example.com", nil).Body.String(); !strings.Contains(body, `value="movie:5"`) {
		t.Error("nothing to connect it with")
	}
	if w := f.send("POST", own[1]+"/link", "viewer@example.com", url.Values{"title": {"movie:5"}}); w.Code != http.StatusForbidden {
		t.Errorf("connected without the module: %d", w.Code)
	}
	if w := f.send("POST", own[1]+"/link", "sorter@example.com", url.Values{"title": {"movie:5"}}); w.Header().Get("Location") != media.TitlePath(media.MediaMovie, 5)+"?linked=1" {
		t.Fatalf("%d %s", w.Code, w.Header().Get("Location"))
	}
	if w := f.send("GET", own[1], "plain@example.com", nil); w.Header().Get("Location") != "/title/movie/5" {
		t.Errorf("the old address: %d %s", w.Code, w.Header().Get("Location"))
	}
	for who, sees := range map[string]bool{"sorter@example.com": true, "viewer@example.com": false} {
		if body := f.send("GET", "/title/movie/5", who, nil).Body.String(); strings.Contains(body, "data-rename") != sees {
			t.Errorf("%s: offer to rename: want %v", who, sees)
		}
	}
	if w := f.send("POST", "/title/movie/5/folder", "viewer@example.com", nil); w.Code != http.StatusForbidden {
		t.Errorf("renamed without the module: %d", w.Code)
	}
	if w := f.send("POST", "/title/movie/5/folder", "sorter@example.com", nil); !strings.HasPrefix(w.Header().Get("Location"), "/plans/") {
		t.Errorf("%d %s", w.Code, w.Header().Get("Location"))
	}
}

// The form sends back what it has shown, for the entry and for the others of the same title.
func TestSeveralEntriesAreSortedByHand(t *testing.T) {
	f := newIntakeFixture(t)
	if _, err := f.cfg.UpdateGlobals(func(c *config.Settings) error { c.Safety = config.SafetySettings{}; return nil }); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"1", "2", "3"} {
		f.put(t, "Eingang/Stille \"Fluesse\" "+n+".mkv", 40)
	}
	f.look(t)
	first := f.itemOf(t, `Stille "Fluesse" 1`)
	folders, err := testStore(f.Server).Folders(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"kind": {"docs"}, "title": {"Stille Fluesse"}}
	for _, v := range folders {
		if v.Path == "Kino" {
			form.Set("folder", strconv.FormatInt(v.ID, 10))
		}
	}
	for _, n := range []string{"2", "3"} {
		form.Add("also", strings.TrimPrefix(f.itemOf(t, `Stille "Fluesse" `+n), "/intake/"))
	}
	if w := f.send("POST", first+"/name", "sorter@example.com", form); !strings.HasSuffix(w.Header().Get("Location"), "done=named") {
		t.Fatalf("%d %s", w.Code, w.Header().Get("Location"))
	}
	order := choices(t, f.send("GET", first, "sorter@example.com", nil).Body.String())
	if len(order["also"]) != 2 {
		t.Fatalf("%v", order)
	}
	// One of them would go elsewhere by now: it stays, and somebody is told.
	for i, v := range order["also"] {
		if strings.Contains(v, "3.mkv") {
			order["also"][i] = strings.Replace(v, "Kino/", "Elsewhere/", 1)
		}
	}
	w := f.send("POST", first+"/sort", "sorter@example.com", order)
	if !strings.Contains(w.Header().Get("Location"), "error=again") {
		t.Errorf("%d %s", w.Code, w.Header().Get("Location"))
	}
	f.work(t)
	for n, moved := range map[string]bool{"1": true, "2": true, "3": false} {
		name := `Stille "Fluesse" ` + n + ".mkv"
		_, err := os.Stat(filepath.Join(f.files.Root(), "Kino/Stille Fluesse/Season 01", name))
		_, stays := os.Stat(filepath.Join(f.files.Root(), "Eingang", name))
		if (err == nil) != moved || (stays == nil) == moved {
			t.Errorf("%s: %v, %v", name, err, stays)
		}
	}
	if w := f.send("GET", w.Header().Get("Location"), "sorter@example.com", nil); !strings.Contains(w.Body.String(), "At least one further entry") && !strings.Contains(w.Body.String(), "Mindestens ein weiterer Eintrag") {
		t.Error("the message is missing")
	}
}
