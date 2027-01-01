//go:build unix

package server

import (
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

var (
	foundHit = regexp.MustCompile(`data-found-title="([^"]+)" data-hit="([a-z]+)" data-next="([a-z]+)"`)
	changing = regexp.MustCompile(`name="mutation[^>]*>|data-mutation-epoch="[^"]*"`)
)

// finds returns what somebody gets on the page: titles with their state and the next step.
func (f *downloadsFixture) finds(t *testing.T, query, who string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, m := range foundHit.FindAllStringSubmatch(f.page(t, "/search?"+url.Values{"q": {query}}.Encode(), who), -1) {
		out[m[1]] = m[2] + " " + m[3]
	}
	return out
}

// seen is everything the search says to somebody, without what differs every time.
func (f *downloadsFixture) seen(t *testing.T, query, who string) string {
	t.Helper()
	q := "?" + url.Values{"q": {query}}.Encode()
	all := ""
	for _, page := range []string{"/search", "/partials/search", "/partials/search/more"} {
		all += f.page(t, page+q, who)
	}
	return changing.ReplaceAllString(all, "")
}

func TestOneSearchOverAllTitles(t *testing.T) {
	f := newDownloadsFixture(t)
	st := testStore(f.Server)
	if err := st.MutateVirtual(t.Context(), media.VirtualEntry{Type: media.Series, TMDBID: 11, Title: "Häuser am Hafen"}, false); err != nil {
		t.Fatal(err)
	}
	f.account(t, "loader@example.com", domain.LibraryView, domain.Download)
	f.account(t, "viewer@example.com", domain.LibraryView)
	f.account(t, "wisher@example.com", domain.Wish)
	f.account(t, "plain@example.com")
	for who, want := range map[string][2]string{
		testAdmin: {"wanted search", "none search"}, "loader@example.com": {"wanted search", "none search"}, "viewer@example.com": {"wanted open", "none open"},
		"wisher@example.com": {"wanted wish", "none wish"}, "plain@example.com": {"wanted open", "none open"},
	} {
		for _, query := range []string{"haeuser am hafen", "Häuser Hafn", "hafen s02e05"} {
			if got := f.finds(t, query, who); got["series:11"] != want[0] {
				t.Errorf("%s, %q: %v", who, query, got)
			}
		}
		if got := f.finds(t, "glasshouse", who); len(got) != 2 || got["movie:7"] != want[1] {
			t.Errorf("%s: %v", who, got)
		}
		if got := f.finds(t, "hafen s02e05", who); got["movie:7"] != "" {
			t.Errorf("%s: a movie has no episodes: %v", who, got)
		}
	}
	// The own ones come first, in the page and while somebody types.
	html := f.page(t, "/search?q=ha", testAdmin)
	if strings.Index(html, "series:11") > strings.Index(html, "series:42") || !strings.Contains(html, `value="ha"`) {
		t.Error("the order, or the field is empty")
	}
	if html := f.page(t, "/partials/search?q=hafen", "viewer@example.com"); !strings.Contains(html, `role="option"`) || strings.Contains(html, "<html") || strings.Contains(html, "Glasshouse") {
		t.Error(html)
	}
	if html := f.page(t, "/partials/search/more?q=ha", testAdmin); strings.Contains(html, "Harbour Lights") {
		t.Error("TMDB is asked for two letters")
	}
	for _, query := range []string{"", "%20", "%00", strings.Repeat("x", 5000), "%22%3E%3Cscript%3Ealert(1)%3C/script%3E", "%ff%fe"} {
		html := f.page(t, "/search?q="+query, "plain@example.com")
		if strings.Contains(html, "<script>alert") {
			t.Errorf("%.20q is not escaped", query)
		}
	}
	// What was the search of the page Discover is this one now.
	if w := f.send("GET", "/discover?f=1&q=glass+house&kind=movie", "plain@example.com", nil); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/search?q=glass+house" {
		t.Errorf("%d %s", w.Code, w.Header().Get("Location"))
	}
	if html := f.page(t, "/discover", "plain@example.com"); strings.Contains(html, `action="/discover" role="search"`) {
		t.Error("there are two searches for the same")
	}
	if w := f.send("GET", "/search?q=glass", "nobody@example.com", nil); w.Code == http.StatusOK && strings.Contains(w.Body.String(), "data-found-title") {
		t.Error("an account that waits finds something")
	}
}

// Whatever only administrators or other people may know about changes nothing for anybody else:
// neither results nor their number, order or next step.
func TestTheSearchGivesNothingAway(t *testing.T) {
	f := newDownloadsFixture(t)
	f.prow.Set(func() { f.prow.Indexers[0].Named = []string{"Glasshouse.2015.2160p.WEB.x265-GRP"} })
	people := map[string][]domain.Permission{"loader": {domain.LibraryView, domain.Download}, "viewer": {domain.LibraryView}, "wisher": {domain.Wish}, "plain": nil}
	for name, modules := range people {
		f.account(t, name+"@example.com", modules...)
	}
	f.account(t, "other@example.com", domain.Wish)
	queries := []string{"glasshouse", "glass", "glashous", "glasshouse 2015", "tresor", "harbour"}
	before := map[string]string{}
	for name := range people {
		for _, q := range queries {
			before[name+q] = f.seen(t, q, name+"@example.com")
		}
	}
	same := func(when string, except ...string) {
		t.Helper()
		for name := range people {
			for _, q := range queries {
				if len(except) > 0 && except[0] == name {
					continue
				}
				if got := f.seen(t, q, name+"@example.com"); got != before[name+q] {
					t.Errorf("%s: %s learns something by looking for %q", when, name, q)
				}
			}
		}
	}
	f.hiddenGlasshouse(t, 9e9)
	if got := f.finds(t, "glashous", testAdmin); got["movie:7"] != "there open" {
		t.Errorf("administrators find it: %v", got)
	}
	same("a hidden file")
	w := f.send("POST", "/releases", testAdmin, url.Values{"kind": {"movie"}, "id": {"7"}, "purpose": {"better"}, "term": {"Secret Words"}, "keep": {"1"}})
	f.runTasks(t, testAdmin, w.Header().Get("Location"), "data-release=")
	if got := f.finds(t, "glasshouse", testAdmin); !strings.HasSuffix(got["movie:7"], "follow") {
		t.Errorf("for administrators it is on its way: %v", got)
	}
	same("a concealed search")
	if html := f.page(t, "/title/movie/7", "loader@example.com"); strings.Contains(html, "Secret Words") {
		t.Error("the title page tells the term")
	}
	if w := f.send("POST", "/wishes", "other@example.com", url.Values{"kind": {"tv"}, "id": {"42"}}); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	same("a wish of somebody else")
	if got := f.finds(t, "harbour", "other@example.com"); got["series:42"] != "none open" && got["series:42"] != "none follow" {
		t.Errorf("the own wish: %v", got)
	}
}

func TestChangingTheSearchTerm(t *testing.T) {
	f := newDownloadsFixture(t)
	f.prow.Set(func() { f.prow.Indexers[0].Named = []string{"House.of.Glass.1080p.WEB.x264-GRP"} })
	f.account(t, "loader@example.com", domain.LibraryView, domain.Download)
	f.account(t, "viewer@example.com", domain.LibraryView)
	path, _ := f.search(t)
	html := f.page(t, path, "loader@example.com")
	if !strings.Contains(html, `id="term-text"`) || !strings.Contains(html, `value="Glasshouse 2015"`) || strings.Contains(html, "/ask") {
		t.Error("the term cannot be changed, or a model is offered that is not there")
	}
	names := f.page(t, path+"/names", "loader@example.com")
	if !strings.Contains(names, `data-term="Das Glashaus 2015"`) || strings.Contains(names, "ガラス") || !strings.Contains(names, "<html") {
		t.Error("the names of TMDB, without scripts")
	}
	fragment := f.send("GET", path+"/names", "loader@example.com", nil, func(r *http.Request) { r.Header.Set("HX-Request", "true") }).Body.String()
	if !strings.Contains(fragment, `data-term="Das Glashaus 2015"`) || strings.Contains(fragment, "<html") {
		t.Error("the names of TMDB, with scripts")
	}
	form := func(change url.Values) url.Values {
		out := url.Values{"kind": {"movie"}, "id": {"7"}, "purpose": {"missing"}, "from": {"1"}, "again": {"1"}, "plain": {"Glasshouse 2015"}, "term": {"Glasshouse 2015"}}
		for k, v := range change {
			out[k] = v
		}
		return out
	}
	for _, c := range []struct {
		change url.Values
		want   string
	}{{url.Values{"term": {"{}"}}, "/releases/1?error=term"}, {url.Values{"term": {strings.Repeat("a", 300)}}, "/releases/1?error=term"}} {
		if w := f.send("POST", "/releases", "loader@example.com", form(c.change)); w.Header().Get("Location") != c.want {
			t.Errorf("%v: %s", c.change, w.Header().Get("Location"))
		}
	}
	if w := f.send("POST", "/releases", "viewer@example.com", form(nil)); w.Code != http.StatusForbidden {
		t.Errorf("%d", w.Code)
	}
	w := f.send("POST", "/releases", "loader@example.com", form(url.Values{"term": {"Glasshouse 2015", "House of Glass"}, "keep": {"1"}}))
	html = f.runTasks(t, "loader@example.com", w.Header().Get("Location"), "data-release=")
	if !strings.Contains(html, "data-doubtful") || strings.Contains(html, "border-emerald-500/50") || strings.Contains(html, `class="btn-primary" type="submit">Load`) || !strings.Contains(html, "data-remembered-term") {
		t.Error("what may be another title is not marked, or looks like the one to take")
	}
	// Without the box nothing is loaded, whatever the browser sends.
	release := regexp.MustCompile(`data-release="(\d+)"`).FindStringSubmatch(html)[1]
	result := w.Header().Get("Location")
	if w := f.send("POST", "/downloads", "loader@example.com", url.Values{"release": {release}, "search": {strings.TrimPrefix(result, "/releases/")}}); w.Header().Get("Location") != result+"?error=unsure" {
		t.Errorf("%d %s", w.Code, w.Header().Get("Location"))
	}
	// An unchanged form is an ordinary search, which also asks by number, with the box still set.
	w = f.send("POST", "/releases", "loader@example.com", form(url.Values{"plain": {"House of Glass"}, "term": {"House of Glass"}, "keep": {"1"}, "kept": {"1"}}))
	if ordinary := f.runTasks(t, "loader@example.com", w.Header().Get("Location"), "data-release="); !strings.Contains(ordinary, `name="plain" value="House of Glass"`) || !strings.Contains(ordinary, `name="kept"`) {
		t.Error("an unchanged term is taken for a new one")
	}
	if page := f.page(t, "/title/movie/7", "loader@example.com"); !strings.Contains(page, "House of Glass") {
		t.Error("the page of the title does not say what it is searched for by")
	}
	if page := f.page(t, "/title/movie/7", "viewer@example.com"); strings.Contains(page, "House of Glass") {
		t.Error("the term is for people who search")
	}
	if w := f.send("POST", "/releases/forget", "loader@example.com", url.Values{"kind": {"movie"}, "id": {"7"}}); w.Header().Get("Location") != "/title/movie/7?done=termForgotten" {
		t.Error(w.Header().Get("Location"))
	}
	if page := f.page(t, "/title/movie/7", "loader@example.com"); strings.Contains(page, "data-remembered-term") {
		t.Error("it is still remembered")
	}
}

// A title TMDB does not know is found by everybody and looked for by hand, always with a mark.
func TestOwnTitlesAreSearchedByHand(t *testing.T) {
	f := newDownloadsFixture(t)
	f.prow.Set(func() {
		f.prow.Indexers[0].Named = []string{"Harbour.Voices.1998.1080p.WEB.x264-GRP", "Harbour.Voices.1080p.WEB.x264-GRP", "Voices.1998.2160p.WEB.x265-GRP"}
	})
	f.account(t, "loader@example.com", domain.LibraryView, domain.Download)
	f.account(t, "viewer@example.com", domain.LibraryView)
	st := testStore(f.Server)
	own, err := st.AddOwnTitle(t.Context(), media.Title{Kind: media.MediaMovie, Name: "Harbour Voices", Year: 1998}, false)
	if err != nil {
		t.Fatal(err)
	}
	concealed, err := st.AddOwnTitle(t.Context(), media.Title{Kind: media.MediaMovie, Name: "Concealed Voices"}, true)
	if err != nil {
		t.Fatal(err)
	}
	f.movie(t, "Dokus", false, "first.secret.name.mkv", 5e9, own)
	f.movie(t, "Tresor", true, "second.mkv", 5e9, concealed)
	page := media.TitlePath(own.Kind, own.TMDBID)
	for _, who := range []string{testAdmin, "viewer@example.com"} {
		if got := f.finds(t, "secret name", who); len(got) != 2 { // TMDB always answers two in this test
			t.Errorf("%s finds a title by the name of its file: %v", who, got)
		}
	}
	for who, may := range map[string]bool{testAdmin: true, "loader@example.com": true, "viewer@example.com": false} {
		if html := f.page(t, "/search?q=voises", who); !strings.Contains(html, page) || strings.Contains(html, "Concealed") != (who == testAdmin) {
			t.Errorf("%s: %v", who, f.finds(t, "voises", who))
		}
		if html := f.page(t, page, who); strings.Contains(html, `action="/releases"`) != may {
			t.Errorf("%s: search by hand: want %v", who, may)
		}
	}
	form := url.Values{"kind": {"movie"}, "id": {strconv.FormatInt(own.TMDBID, 10)}, "purpose": {"missing"}, "plain": {"Harbour Voices 1998"}}
	w := f.send("POST", "/releases", "loader@example.com", form)
	html := f.runTasks(t, "loader@example.com", w.Header().Get("Location"), "data-release=")
	if n := strings.Count(html, "data-doubtful"); n != 2 || !strings.Contains(html, page) || strings.Contains(html, "/names") {
		t.Errorf("%d marked; two are not certain. Or TMDB is asked about it", n)
	}
	if html := f.page(t, page, "loader@example.com"); !strings.Contains(html, w.Header().Get("Location")) {
		t.Error("its page does not lead to the results")
	}
	for _, id := range []int64{concealed.TMDBID, -99} {
		form.Set("id", strconv.FormatInt(id, 10))
		if w := f.send("POST", "/releases", "loader@example.com", form); strings.HasPrefix(w.Header().Get("Location"), "/releases/") {
			t.Errorf("%d is looked for", id)
		}
	}
}
