//go:build unix

package server

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/gaps"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/source"
)

const glasshouse = "Glasshouse.2015.1080p.WEB.x264-GRP"

// newChainFixture has everything a missing movie needs to become one that is there, and
// people with different rights.
func newChainFixture(t *testing.T) *downloadsFixture {
	t.Helper()
	f := newDownloadsFixture(t)
	f.put(t, "films/.keep", 0)
	f.put(t, "loading/.keep", 0)
	f.folder(t, "films", "movies", false)
	f.folder(t, "loading", "download", false)
	f.work(t)
	for name, permissions := range map[string][]domain.Permission{
		"viewer": {domain.LibraryView}, "wisher": {domain.Wish}, "other": {domain.Wish}, "approver": {domain.WishApprove}, "loader": {domain.LibraryView, domain.Download},
	} {
		f.account(t, name+"@example.com", f.role(t, name, permissions...))
	}
	return f
}

func (f *downloadsFixture) folder(t *testing.T, path, role string, hidden bool) {
	t.Helper()
	form := url.Values{"path": {path}, "role": {role}}
	if hidden {
		form.Set("hidden", "1")
	}
	if w := f.send("POST", "/folders", testAdmin, form); !strings.Contains(w.Header().Get("Location"), "done=folderAdded") {
		t.Fatalf("%s: %d %s", path, w.Code, w.Header().Get("Location"))
	}
}

func (f *downloadsFixture) safety(t *testing.T, v config.SafetySettings) {
	t.Helper()
	if _, err := f.cfg.UpdateGlobals(func(c *config.Settings) error { c.Safety = v; return nil }); err != nil {
		t.Fatal(err)
	}
}

// approved wishes for the movie and approves it.
func (f *downloadsFixture) approved(t *testing.T) {
	t.Helper()
	if w := f.send("POST", "/wishes", "wisher@example.com", url.Values{"kind": {"movie"}, "id": {"7"}}); w.Header().Get("Location") != "/title/movie/7?wish=created" {
		t.Fatalf("%d %s", w.Code, w.Header().Get("Location"))
	}
	f.is(t, "asked", testAdmin, "wisher@example.com", "approver@example.com")
	f.send("POST", "/wishes/1/decide", testAdmin, url.Values{"decision": {"approve"}})
}

// load chooses the only release and waits until SABnzbd has it.
func (f *downloadsFixture) load(t *testing.T) {
	t.Helper()
	_, release := f.search(t)
	if w := f.send("POST", "/downloads", testAdmin, url.Values{"release": {release}, "search": {"1"}}); !strings.HasPrefix(w.Header().Get("Location"), "/title/movie/7?done=") {
		t.Fatalf("%d %s", w.Code, w.Header().Get("Location"))
	}
	f.becomes(t, "inLine")
}

// arrive lets SABnzbd finish and put the files into the download folder.
func (f *downloadsFixture) arrive(t *testing.T) {
	t.Helper()
	f.put(t, "loading/"+glasshouse+"/"+glasshouse+".mkv", 90)
	f.sab.Finish("Completed", f.files.Root()+"/loading/"+glasshouse, "")
	f.runTasks(t, testAdmin, "/downloads", `data-entry="SABnzbd_nzo_1"`)
}

var chained = regexp.MustCompile(`data-chain="([^"]+)"`)

// states returns what a page says about the only title that is on its way.
func (f *downloadsFixture) states(t *testing.T, page, who string) []string {
	t.Helper()
	var out []string
	for _, m := range chained.FindAllStringSubmatch(f.page(t, page, who), -1) {
		out = append(out, m[1])
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// is asserts that all pages say the same to everybody.
func (f *downloadsFixture) is(t *testing.T, want string, people ...string) {
	t.Helper()
	for _, who := range people {
		for _, page := range []string{"/", "/title/movie/7", "/progress", "/partials/start", "/partials/progress", "/partials/title/movie/7"} {
			if w := f.send("GET", page, who, nil); w.Code == http.StatusForbidden && strings.Contains(page, "progress") {
				continue // whoever only wishes has the page about wishes
			}
			if got := f.states(t, page, who); !slices.Equal(got, []string{want}) {
				t.Errorf("%s says %v to %s, want %s", page, got, who, want)
			}
		}
	}
}

// becomes waits for a state.
func (f *downloadsFixture) becomes(t *testing.T, want string) string {
	t.Helper()
	return f.runTasks(t, testAdmin, "/title/movie/7", `data-chain="`+want+`"`)
}

func (f *downloadsFixture) exists(name string) bool {
	_, err := os.Stat(filepath.Join(f.files.Root(), name))
	return err == nil
}

const target = "films/Glasshouse (2015)/" + glasshouse + ".mkv"

// sort decides about the entry as the page suggests.
func (f *downloadsFixture) sort(t *testing.T) {
	t.Helper()
	item := f.itemOf(t, "Glasshouse")
	w := f.send("POST", item+"/sort", testAdmin, choices(t, f.page(t, item, testAdmin)))
	if !strings.HasPrefix(w.Header().Get("Location"), "/plans/") {
		t.Fatalf("%d %s", w.Code, w.Header().Get("Location"))
	}
	f.work(t)
}

func TestAWishBecomesAFileInTheLibrary(t *testing.T) {
	f := newChainFixture(t)
	f.safety(t, config.SafetySettings{})
	everybody := []string{testAdmin, "viewer@example.com", "wisher@example.com", "approver@example.com", "loader@example.com"}
	watching := []string{testAdmin, "loader@example.com", "wisher@example.com", "approver@example.com"}

	f.approved(t)
	path, release := f.search(t)
	f.is(t, "choose", watching...)
	if html := f.page(t, "/title/movie/7", testAdmin); !strings.Contains(html, `href="`+path+`"`) {
		t.Error("the page of the title does not lead to the releases")
	}
	if html := f.page(t, "/title/movie/7", "viewer@example.com"); strings.Contains(html, `data-chain="choose"`) && strings.Contains(html, path) {
		t.Error("somebody who only looks is sent to a page they may not open")
	}
	w := f.send("POST", "/downloads", testAdmin, url.Values{"release": {release}, "search": {"1"}})
	if w.Header().Get("Location") != "/title/movie/7?done=loading#progress" {
		t.Fatalf("%d %s", w.Code, w.Header().Get("Location"))
	}
	f.becomes(t, "inLine")
	f.is(t, "inLine", everybody...)
	f.sab.Step(300)
	f.becomes(t, "loading")
	f.is(t, "loading", everybody...)
	f.arrive(t)
	f.look(t)
	f.is(t, "ready", testAdmin, "viewer@example.com")
	f.is(t, "loaded", "wisher@example.com")
	f.sort(t)
	if !f.exists(target) || f.exists("loading/"+glasshouse+"/"+glasshouse+".mkv") {
		t.Fatal(f.tree(t))
	}
	f.is(t, "there", testAdmin, "viewer@example.com")
	if w := f.send("GET", "/library?q=glasshouse", "viewer@example.com", nil); !strings.Contains(w.Body.String(), "/title/movie/7") {
		t.Error("the library does not know the movie")
	}
	if html := f.page(t, "/wishes", "wisher@example.com"); !strings.Contains(html, `data-chain="there"`) {
		t.Error("the wish stays open")
	}
	html := f.page(t, "/title/movie/7", testAdmin)
	for _, event := range []string{"requested", "loaded", "moved"} {
		if !strings.Contains(html, `data-event="`+event+`"`) {
			t.Errorf("%q is missing in the history", event)
		}
	}
	for who, may := range map[string]bool{"viewer@example.com": false, "loader@example.com": true} {
		html := f.page(t, "/title/movie/7", who)
		_, requested, _ := strings.Cut(html, `data-event="requested"`)
		requested, _, _ = strings.Cut(requested, "</li>")
		if strings.Contains(requested, testAdmin) != may || strings.Contains(html, "wisher@example.com") {
			t.Errorf("%s learns too much or too little about who did it", who)
		}
	}
}

func TestInPreviewModeAnotherProgramCompletesTheChain(t *testing.T) {
	f := newChainFixture(t)
	f.approved(t)
	f.load(t)
	f.arrive(t)
	before := f.tree(t)
	f.look(t)
	f.is(t, "wouldSort", testAdmin, "viewer@example.com")
	f.is(t, "loaded", "wisher@example.com")
	if html := f.page(t, "/title/movie/7", testAdmin); !strings.Contains(html, `data-why="preview.what_if"`) || !strings.Contains(html, `data-mood="shown"`) {
		t.Error("the page does not say that this is the end in preview mode")
	}
	if f.tree(t) != before {
		t.Fatal("the preview mode changed something")
	}

	// The other program has its own idea of the name of the directory.
	at := "films/Glasshouse"
	if err := os.MkdirAll(filepath.Join(f.files.Root(), at), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(f.files.Root(), "loading", glasshouse, glasshouse+".mkv"), filepath.Join(f.files.Root(), at, glasshouse+".mkv")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(f.files.Root(), "loading", glasshouse)); err != nil {
		t.Fatal(err)
	}
	f.look(t)
	html := f.page(t, "/title/movie/7", testAdmin)
	if got := chained.FindStringSubmatch(html); got == nil || got[1] != "there" {
		t.Fatalf("%v\n%s", got, regexp.MustCompile(`(?s)<section id="progress".*?</section>`).FindString(html))
	}
	f.is(t, "there", testAdmin, "viewer@example.com")
	if !f.cfg.Get().Safety.WhatIf {
		t.Error("the preview mode is off")
	}
}

// A gap says how far it is, and it is closed without another comparison.
func TestAGapClosesOnceTheEpisodeIsThere(t *testing.T) {
	f := newChainFixture(t)
	f.safety(t, config.SafetySettings{})
	one := 1
	auditSource(t, f.Server, []media.Item{{ID: "audit/series", Type: media.Series, Name: "Harbour Lights", ProductionYear: 2020, ProviderIDs: map[string]string{"Tmdb": "42"},
		Episodes: []media.Item{{ParentIndexNumber: &one, IndexNumber: &one}}}})
	c, err := source.Catalog(t.Context(), testStore(f.Server), f.cfg.Get(), false, nil)
	if err != nil {
		t.Fatal(err)
	}
	result, err := gaps.New(c, &collectionTMDB{calls: map[int]int{}}, f.cfg.Get(), nil).Run(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	auditPublish(t, f.Server, c, result)
	f.put(t, "shows/.keep", 0)
	f.folder(t, "shows", "series", false)
	f.work(t)
	const release = "Harbour.Lights.S01E02.1080p.WEB.x264-GRP"
	f.prow.Set(func() { f.prow.Indexers[0].Named = []string{release} })

	gap := func(html string) string {
		_, row, _ := strings.Cut(html, "S01")
		return row
	}
	if html := f.page(t, "/gaps", testAdmin); !strings.Contains(gap(html), `name="episode"`) || strings.Contains(html, "data-chain") {
		t.Fatal("the gap is not offered for a search")
	}
	w := f.send("POST", "/releases", testAdmin, url.Values{"kind": {"tv"}, "id": {"42"}, "season": {"1"}, "episode": {"2"}, "purpose": {"missing"}})
	path := w.Header().Get("Location")
	id := regexp.MustCompile(`data-release="(\d+)"`).FindStringSubmatch(f.runTasks(t, testAdmin, path, "data-release="))[1]
	pages := []string{"/gaps", "/title/tv/42", "/", "/progress"}
	all := func(want string) {
		t.Helper()
		for _, page := range pages {
			if got := f.states(t, page, testAdmin); !slices.Equal(got, []string{want}) {
				t.Errorf("%s says %v, want %s", page, got, want)
			}
		}
	}
	all("choose")
	f.send("POST", "/downloads", testAdmin, url.Values{"release": {id}, "search": {"1"}})
	f.runTasks(t, testAdmin, "/title/tv/42", `data-chain="inLine"`)
	all("inLine")
	f.put(t, "loading/"+release+"/"+release+".mkv", 90)
	f.sab.Finish("Completed", f.files.Root()+"/loading/"+release, "")
	f.runTasks(t, testAdmin, "/downloads", `data-entry="SABnzbd_nzo_1"`)
	f.look(t)
	all("ready")
	item := f.itemOf(t, "Harbour")
	f.send("POST", item+"/sort", testAdmin, choices(t, f.page(t, item, testAdmin)))
	f.work(t)
	if !f.exists("shows/Harbour Lights (2020)/Season 01/" + release + ".mkv") {
		t.Fatal(f.tree(t))
	}
	pages = pages[1:]
	all("there")
	if html := f.page(t, "/gaps", testAdmin); strings.Contains(html, "S01") || strings.Contains(html, "data-chain") || !strings.Contains(html, "S02") {
		t.Error("the gap is still open, or another one is gone")
	}
}

func TestEveryDisturbanceIsExplainedAndGoesOn(t *testing.T) {
	why := func(t *testing.T, html, state, reason string) {
		t.Helper()
		if !strings.Contains(html, `data-chain="`+state+`"`) || !strings.Contains(html, `data-why="`+reason+`"`) {
			t.Errorf("want %s because of %s, got %v %v", state, reason, chained.FindAllString(html, -1), regexp.MustCompile(`data-why="[^"]*"`).FindAllString(html, -1))
		}
	}
	t.Run("Prowlarr is away", func(t *testing.T) {
		f := newChainFixture(t)
		f.approved(t)
		f.prow.Set(func() { f.prow.Down = true })
		f.send("POST", "/releases", testAdmin, url.Values{"kind": {"movie"}, "id": {"7"}, "purpose": {"missing"}})
		html := f.runTasks(t, testAdmin, "/title/movie/7", `data-why="search.`)
		why(t, html, "searching", "search.offline")
		f.is(t, "searching", testAdmin, "wisher@example.com")
		if html := f.page(t, "/title/movie/7", "wisher@example.com"); strings.Contains(html, "Prowlarr") || strings.Contains(html, "data-why") {
			t.Error("somebody who only wished learns which service is in the way")
		}
	})
	t.Run("SABnzbd is away", func(t *testing.T) {
		f := newChainFixture(t)
		_, release := f.search(t)
		f.sab.Set(func() { f.sab.Down = true })
		f.send("POST", "/downloads", testAdmin, url.Values{"release": {release}, "search": {"1"}})
		html := f.runTasks(t, testAdmin, "/title/movie/7", `data-why="download.`)
		why(t, html, "queued", "download.offline")
		f.is(t, "queued", testAdmin, "viewer@example.com")
		f.sab.Set(func() { f.sab.Down = false })
		w := f.send("POST", "/downloads/1/retry", testAdmin, url.Values{}, func(r *http.Request) { r.Header.Set("Referer", "http://media.example.com/title/movie/7") })
		if to := w.Header().Get("Location"); !strings.HasPrefix(to, "/title/movie/7?") {
			t.Errorf("trying again leads to %s", to)
		}
		f.becomes(t, "inLine")
	})
	t.Run("the download fails", func(t *testing.T) {
		f := newChainFixture(t)
		f.load(t)
		f.sab.Finish("Failed", "", "Aborted, cannot be completed")
		html := f.becomes(t, "failed")
		if !strings.Contains(html, `data-why="download.`) || !strings.Contains(html, `data-mood="asks"`) || !strings.Contains(html, `action="/releases"`) {
			t.Error("neither a reason nor a way on")
		}
		f.is(t, "failed", testAdmin, "viewer@example.com")
		if html := f.page(t, "/title/movie/7", "viewer@example.com"); strings.Contains(html, `action="/releases"`) || strings.Contains(html, `data-mood="asks"`) {
			t.Error("somebody who only looks is asked to do something")
		}
	})
	t.Run("the download is nobody's folder", func(t *testing.T) {
		f := newChainFixture(t)
		f.load(t)
		f.put(t, "elsewhere/"+glasshouse+"/"+glasshouse+".mkv", 90)
		f.sab.Finish("Completed", f.files.Root()+"/elsewhere/"+glasshouse, "")
		why(t, f.becomes(t, "unwatched"), "unwatched", "place.noFolder")
	})
	t.Run("the file is unclear", func(t *testing.T) {
		f := newChainFixture(t)
		f.safety(t, config.SafetySettings{})
		f.load(t)
		// Nobody can tell which of two is the movie.
		f.put(t, "loading/"+glasshouse+"/Glasshouse.2015.Part.mkv", 80)
		f.arrive(t)
		f.look(t)
		html := f.becomes(t, "decide")
		if !strings.Contains(html, `data-why="review.`) || !strings.Contains(html, `href="`+f.itemOf(t, "Glasshouse")+`"`) {
			t.Error("neither a reason nor the page where somebody decides")
		}
		f.is(t, "decide", testAdmin, "viewer@example.com")
	})
	t.Run("a restart in the middle", func(t *testing.T) {
		f := newChainFixture(t)
		f.load(t)
		f.sab.Step(300)
		f.becomes(t, "loading")
		// The same database and the same folders, but everything in memory is gone.
		useStore(f.Server, testStore(f.Server))
		f.handler = f.Handler()
		ctx, stop := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); f.acquire.Run(ctx) }()
		t.Cleanup(func() { stop(); <-done })
		f.becomes(t, "loading")
		f.arrive(t)
		f.look(t)
		f.is(t, "wouldSort", testAdmin, "viewer@example.com")
	})
}

func TestTheChainKeepsSecrets(t *testing.T) {
	f := newChainFixture(t)
	f.put(t, "vault/.keep", 0)
	f.folder(t, "vault", "download", true)
	f.approved(t)
	pages := []string{"/", "/partials/start", "/progress", "/partials/progress", "/title/movie/7", "/partials/title/movie/7", "/wishes", "/gaps"}
	seen := func(t *testing.T, who string, secrets ...string) {
		t.Helper()
		for _, page := range pages {
			w := f.send("GET", page, who, nil)
			for _, secret := range secrets {
				if strings.Contains(w.Body.String(), secret) {
					t.Errorf("%s shows %q to %s", page, secret, who)
				}
			}
		}
	}
	// Whoever does not decide about wishes does not learn that there is one.
	for _, who := range []string{"viewer@example.com", "loader@example.com", "other@example.com"} {
		seen(t, who, "wisher@example.com", `data-chain="approved"`, "Glasshouse was wished")
	}
	// The search that starts by itself would give the wish away.
	f.runTasks(t, testAdmin, "/title/movie/7", `data-chain="choose"`)
	for _, who := range []string{"viewer@example.com", "other@example.com"} {
		seen(t, who, `data-chain`)
	}
	if got := f.states(t, "/progress", "loader@example.com"); !slices.Equal(got, []string{"choose"}) {
		t.Errorf("whoever loads cannot choose: %v", got)
	}
	f.load(t)
	seen(t, "other@example.com", `data-chain`)
	seen(t, "wisher@example.com", testAdmin, glasshouse, "SABnzbd", "Indexer One")
	seen(t, "viewer@example.com", testAdmin, "wisher@example.com")

	// It ends in a folder only administrators know.
	f.put(t, "vault/"+glasshouse+"/"+glasshouse+".mkv", 90)
	f.sab.Finish("Completed", f.files.Root()+"/vault/"+glasshouse, "")
	f.runTasks(t, testAdmin, "/downloads", `data-entry="SABnzbd_nzo_1"`)
	f.look(t)
	f.is(t, "wouldSort", testAdmin)
	for _, who := range []string{"viewer@example.com", "loader@example.com", "wisher@example.com", "other@example.com", "approver@example.com"} {
		seen(t, who, "vault", `data-chain="wouldSort"`, `data-event="loaded"`)
	}
	for _, page := range []string{"/progress", "/partials/progress"} {
		for _, who := range []string{"wisher@example.com", "other@example.com"} {
			if w := f.send("GET", page, who, nil); w.Code != http.StatusForbidden {
				t.Errorf("%s for %s: %d", page, who, w.Code)
			}
		}
	}
}
