package server

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/acquisition/fakes"
	"github.com/daknoblo/MediaManager/internal/audit"
	"github.com/daknoblo/MediaManager/internal/domain"
)

// onlyLocal lets nothing leave the computer and answers for TMDB.
type onlyLocal struct{ real http.RoundTripper }

func (l onlyLocal) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Hostname() == "127.0.0.1" {
		return l.real.RoundTrip(r)
	}
	return fixedAnswers{"/tv/42": `{"id":42,"name":"Harbour Lights","original_name":"Harbour Lights","original_language":"en","first_air_date":"2020-01-01","seasons":[{"season_number":1,"episode_count":2}]}`,
		"/tv/42/season/1":             `{"season_number":1,"episodes":[{"season_number":1,"episode_number":1,"air_date":"2020-01-01"},{"season_number":1,"episode_number":2,"air_date":"2020-01-01"}]}`,
		"/search/multi":               `{"results":[{"id":7,"media_type":"movie","title":"Glasshouse","release_date":"2015-03-01"},{"id":9,"media_type":"person","name":"Glass"},{"id":42,"media_type":"tv","name":"Harbour Lights","first_air_date":"2020-01-01"}]}`,
		"/movie/7/alternative_titles": `{"titles":[{"iso_3166_1":"FR","title":"Maison de verre"},{"iso_3166_1":"DE","title":"Das Glashaus"},{"iso_3166_1":"JP","title":"ガラスの家"}]}`,
		"/search/movie":               `{"results":[]}`, "/search/tv": `{"results":[]}`, "/movie/7": `{"id":7,"title":"Glasshouse","original_title":"Glasshouse","original_language":"en","release_date":"2015-03-01","runtime":100}`}.RoundTrip(r)
}

// lockedLog can be read while something still writes to it.
type lockedLog struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

type downloadsFixture struct {
	*accessFixture
	sab  *fakes.SAB
	prow *fakes.Prowlarr
	logs *lockedLog
}

func newDownloadsFixture(t *testing.T) *downloadsFixture {
	t.Helper()
	old := http.DefaultTransport
	http.DefaultTransport = onlyLocal{old}
	t.Cleanup(func() { http.DefaultTransport = old })
	f := &downloadsFixture{accessFixture: newAccessFixture(t), sab: fakes.NewSAB(), logs: &lockedLog{},
		prow: fakes.NewProwlarr(&fakes.Indexer{ID: 1, Name: "Indexer One", Movie: []string{"q", "tmdbId"}, Releases: []string{"Glasshouse.2015.1080p.WEB.x264-GRP"}})}
	t.Cleanup(f.sab.Close)
	t.Cleanup(f.prow.Close)
	settings := f.cfg.Get()
	settings.TMDB.APIKey = "fixture"
	if err := f.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	f.log = slog.New(slog.NewTextHandler(f.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	useStore(f.Server, testStore(f.Server))
	f.handler = f.Handler()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); f.acquire.Run(ctx) }()
	t.Cleanup(func() { stop(); <-done })
	f.save(t, "sabnzbd", url.Values{"url": {f.sab.URL}, "key": {fakes.SABKey}, "category": {"mediamanager"}})
	f.save(t, "prowlarr", url.Values{"url": {f.prow.URL}, "key": {fakes.ProwlarrKey}, "reserve": {"10"}})
	return f
}

func (f *downloadsFixture) save(t *testing.T, service string, form url.Values) {
	t.Helper()
	if w := f.send("POST", "/settings/downloads/"+service, testAdmin, form); w.Header().Get("Location") != "/settings/downloads?done=saved" {
		t.Fatalf("%s: %d %s", service, w.Code, w.Header().Get("Location"))
	}
}

func (f *downloadsFixture) page(t *testing.T, path, user string) string {
	t.Helper()
	w := f.send("GET", path, user, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("%s as %s: %d", path, user, w.Code)
	}
	return w.Body.String()
}

// search looks for the movie and returns the page with the result.
func (f *downloadsFixture) search(t *testing.T) (path, release string) {
	t.Helper()
	w := f.send("POST", "/releases", testAdmin, url.Values{"kind": {"movie"}, "id": {"7"}, "purpose": {"missing"}})
	path = w.Header().Get("Location")
	if !strings.HasPrefix(path, "/releases/") {
		t.Fatalf("%d %s", w.Code, path)
	}
	html := f.runTasks(t, testAdmin, path, "data-release=")
	return path, regexp.MustCompile(`data-release="(\d+)"`).FindStringSubmatch(html)[1]
}

func TestLoadingInTheInterface(t *testing.T) {
	f := newDownloadsFixture(t)
	f.account(t, "user@example.com")
	for name, permissions := range map[string][]domain.Permission{"viewer": {domain.LibraryView}, "wisher": {domain.Wish}} {
		f.account(t, name+"@example.com", permissions...)
	}
	if w := f.send("POST", "/wishes", "wisher@example.com", url.Values{"kind": {"movie"}, "id": {"7"}}); w.Header().Get("Location") != "/title/movie/7?wish=created" {
		t.Fatalf("%d %s", w.Code, w.Header().Get("Location"))
	}
	if w := f.send("POST", "/wishes/1/decide", testAdmin, url.Values{"decision": {"approve"}}); w.Header().Get("Location") != "/wishes?wish=decided" {
		t.Fatalf("%d %s", w.Code, w.Header().Get("Location"))
	}
	path, release := f.search(t)
	if html := f.page(t, "/wishes?state=approved", testAdmin); !strings.Contains(html, `href="`+path+`"`) {
		t.Error("whoever approves is not led to the releases that were found")
	}
	var clicks sync.WaitGroup
	for range 4 {
		clicks.Go(func() {
			w := f.send("POST", "/downloads", testAdmin, url.Values{"release": {release}, "search": {"1"}})
			if to := w.Header().Get("Location"); to != "/title/movie/7?done=loading#progress" && to != "/title/movie/7?done=existing#progress" {
				t.Errorf("%d %s", w.Code, to)
			}
		})
	}
	clicks.Wait()
	html := f.runTasks(t, testAdmin, "/downloads", `data-job="SABnzbd_nzo_1"`)
	if f.sab.Adds != 1 || !strings.Contains(html, "Glasshouse (2015)") || !strings.Contains(html, `value="pause"`) {
		t.Errorf("%d hand-overs", f.sab.Adds)
	}
	if html := f.page(t, "/downloads", "viewer@example.com"); !strings.Contains(html, "Glasshouse (2015)") || strings.Contains(html, `action="/downloads`) || strings.Contains(html, testAdmin) {
		t.Error("somebody who only looks is offered changes or sees who loads something")
	}
	for _, page := range []string{"/wishes", "/title/movie/7"} {
		html := f.page(t, page, "wisher@example.com")
		if !strings.Contains(html, `data-chain="inLine"`) {
			t.Errorf("%s does not say how far the wish is", page)
		}
		for _, secret := range []string{"x264-GRP", "Indexer One", testAdmin, "SABnzbd", "Prowlarr"} {
			if strings.Contains(html, secret) {
				t.Errorf("%s shows %s to somebody who only wished", page, secret)
			}
		}
	}
	if w := f.send("POST", "/downloads/control", testAdmin, url.Values{"action": {"pause"}, "job": {"SABnzbd_nzo_1"}}); w.Header().Get("Location") != "/downloads?done=changed" {
		t.Errorf("pause: %d %s", w.Code, w.Header().Get("Location"))
	}
	if w := f.send("POST", "/downloads/control", testAdmin, url.Values{"action": {"remove"}, "all": {"1"}}); w.Header().Get("Location") != "/downloads?error=invalid" {
		t.Errorf("everything was removed without being sure: %s", w.Header().Get("Location"))
	}
	// Deleting shows first what it would do. After an installation nothing is deleted.
	w := f.send("POST", "/downloads/removal", testAdmin, url.Values{"job": {"SABnzbd_nzo_1"}})
	if plan := regexp.MustCompile(`name="plan" value="([^"]+)"`).FindStringSubmatch(w.Body.String()); plan != nil {
		if w := f.send("POST", "/downloads/removal/execute", testAdmin, url.Values{"plan": {plan[1]}}); w.Header().Get("Location") != "/downloads?done=preview" || len(f.sab.Deleted) != 0 {
			t.Errorf("deleting in preview mode: %s", w.Header().Get("Location"))
		}
	}
	if w := f.send("POST", "/settings/safety", testAdmin, url.Values{"agents_delete": {"0"}}); w.Header().Get("Location") != "/settings/safety?error=sure" {
		t.Errorf("preview mode switched off by accident: %s", w.Header().Get("Location"))
	}
	if w := f.send("POST", "/settings/safety", testAdmin, url.Values{"sure": {"1"}}); w.Header().Get("Location") != "/settings/safety?done=saved" {
		t.Errorf("switching the preview mode off: %s", w.Header().Get("Location"))
	}
	w = f.send("POST", "/downloads/removal", testAdmin, url.Values{"job": {"SABnzbd_nzo_1"}})
	plan := regexp.MustCompile(`name="plan" value="([^"]+)"`).FindStringSubmatch(w.Body.String())
	if w.Code != http.StatusOK || plan == nil || len(f.sab.Deleted) != 0 {
		t.Fatalf("preview: %d", w.Code)
	}
	for i, want := range []string{"/downloads?done=deleted", "/downloads?error=gone"} {
		if w := f.send("POST", "/downloads/removal/execute", testAdmin, url.Values{"plan": {plan[1]}}); w.Header().Get("Location") != want {
			t.Errorf("deleting %d: %s", i, w.Header().Get("Location"))
		}
	}
	if len(f.sab.Deleted) != 1 {
		t.Errorf("deleted: %v", f.sab.Deleted)
	}

	everything := f.logs.String()
	for _, p := range []string{path, "/downloads", "/settings/downloads", "/releases", "/audit", "/logs"} {
		everything += f.page(t, p, testAdmin)
	}
	for _, secret := range []string{fakes.SABKey, fakes.ProwlarrKey, fakes.IndexerKey, "protected-", "/download?", f.prow.Files.URL} {
		if strings.Contains(everything, secret) {
			t.Errorf("%q leaked", secret)
		}
	}
}

func TestPreviewModeInTheInterface(t *testing.T) {
	f := newDownloadsFixture(t)
	path, release := f.search(t)
	if w := f.send("POST", "/settings/safety", testAdmin, url.Values{"what_if": {"1"}}); w.Header().Get("Location") != "/settings/safety?done=saved" {
		t.Fatalf("%d %s", w.Code, w.Header().Get("Location"))
	}
	if !strings.Contains(f.page(t, path, testAdmin), "data-what-if") {
		t.Error("the page does not say that the preview mode is on")
	}
	w := f.send("POST", "/downloads", testAdmin, url.Values{"release": {release}, "search": {"1"}})
	if w.Header().Get("Location") != path+"?done=preview" || f.sab.Adds != 0 {
		t.Errorf("%s, %d hand-overs", w.Header().Get("Location"), f.sab.Adds)
	}
	if e := f.audited(t)[0]; e.Action != "downloads.confirm" || e.Outcome != audit.Preview {
		t.Errorf("audit: %+v", e)
	}
}

func TestOutagesAndTheCategoryAreExplained(t *testing.T) {
	f := newDownloadsFixture(t)
	if html := f.page(t, "/settings/downloads?check=1", testAdmin); !strings.Contains(html, `data-place="outside"`) || !strings.Contains(html, "/data/loading") {
		t.Error("the page does not say where downloads go")
	}
	f.sab.Set(func() { delete(f.sab.Categories, "mediamanager") })
	if html := f.page(t, "/settings/downloads?check=1", testAdmin); !strings.Contains(html, `data-place="missing"`) {
		t.Error("the missing category is not explained")
	}
	f.sab.Set(func() { f.sab.Down = true })
	f.prow.Set(func() { f.prow.Down = true })
	f.page(t, "/settings/downloads?check=1", testAdmin)
	for _, page := range []string{"/downloads", "/releases", "/settings/downloads"} {
		if html := f.page(t, page, testAdmin); !strings.Contains(html, "does not answer") || !strings.Contains(html, "last state") {
			t.Errorf("%s does not explain the outage", page)
		}
	}
	// A stored key never goes to another address.
	w := f.send("POST", "/settings/downloads/sabnzbd", testAdmin, url.Values{"url": {"http://other.example"}, "category": {"mediamanager"}})
	if w.Header().Get("Location") != "/settings/downloads?error=keyNeeded" || f.cfg.Get().Downloads.SABnzbd.URL != f.sab.URL {
		t.Errorf("%s", w.Header().Get("Location"))
	}
}

// Whoever loses the module before SABnzbd has the release does not load it any more.
func TestLosingTheModuleStopsWaitingDownloads(t *testing.T) {
	const who = "loader@example.com"
	for how, lose := range map[string]func(*downloadsFixture, int64, int64) error{
		"nothing": func(*downloadsFixture, int64, int64) error { return nil },
		"module off": func(f *downloadsFixture, user, _ int64) error {
			return f.access.Gate.Accounts.UpdateUser(t.Context(), f.admin, user, domain.UserChange{Role: domain.RoleUser})
		},
		"disabled": func(f *downloadsFixture, user, _ int64) error {
			return f.access.Gate.Accounts.UpdateUser(t.Context(), f.admin, user, domain.UserChange{Role: domain.RoleAdmin, Disabled: true})
		},
		"deleted": func(f *downloadsFixture, user, _ int64) error {
			return f.access.Gate.Accounts.DeleteUser(t.Context(), f.admin, user)
		},
		"token: nothing": func(*downloadsFixture, int64, int64) error { return nil },
		"token: revoked": func(f *downloadsFixture, _, token int64) error {
			return f.access.Gate.Accounts.RevokeToken(t.Context(), f.admin, token)
		},
		"token: owner": func(f *downloadsFixture, user, _ int64) error {
			return f.access.Gate.Accounts.UpdateUser(t.Context(), f.admin, user, domain.UserChange{Role: domain.RoleUser})
		},
	} {
		t.Run(how, func(t *testing.T) {
			f := newDownloadsFixture(t)
			u := f.account(t, who, domain.Download)
			_, release := f.search(t)
			actor := domain.UserActor(u)
			if strings.HasPrefix(how, "token") {
				secret, err := f.access.Gate.Accounts.CreateToken(t.Context(), actor, "program", []domain.Permission{domain.Download}, false)
				if err == nil {
					actor, err = f.access.Gate.Accounts.Program(t.Context(), secret)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			id, err := strconv.ParseInt(release, 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			got, err := f.acquire.Confirm(t.Context(), actor, id, false, false)
			if err != nil || !got.Fresh {
				t.Fatalf("%+v %v", got, err)
			}
			if err := lose(f, u.ID, actor.TokenID()); err != nil {
				t.Fatal(err)
			}
			if stops := !strings.HasSuffix(how, "nothing"); stops {
				f.runTasks(t, testAdmin, "/downloads", f.catalog.For("en").T("dl.problem.rights"))
			} else {
				f.becomes(t, "inLine")
			}
			jobs := 0
			f.sab.Set(func() { jobs = len(f.sab.Queue) })
			if want := map[bool]int{true: 1}[strings.HasSuffix(how, "nothing")]; jobs != want {
				t.Errorf("%d jobs in SABnzbd, want %d", jobs, want)
			}
		})
	}
}

func TestTokensInTheInterface(t *testing.T) {
	f := newAccessFixture(t)
	alice := f.account(t, "alice@example.com", domain.Sort, domain.Wish)
	f.account(t, "bob@example.com", domain.Modules...)
	create := func(who string, modules ...string) string {
		w := f.send("POST", "/tokens", who, url.Values{"name": {"My agent"}, "module": modules})
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Error("the answer with the token may be stored")
		}
		if found := regexp.MustCompile(`data-new-token>(mm_[^<]+)<`).FindStringSubmatch(w.Body.String()); found != nil {
			return found[1]
		}
		return ""
	}
	for _, foreign := range []string{"delete", "download", "settings", "users", "invented"} {
		if create("alice@example.com", "library.view", foreign) != "" {
			t.Errorf("a token got the module %s its owner does not have", foreign)
		}
	}
	secret := create("alice@example.com", "sort") // brings the library along
	if secret == "" {
		t.Fatal("no token")
	}
	can := func(want ...domain.Permission) {
		t.Helper()
		actor, err := f.access.Gate.Accounts.Program(t.Context(), secret)
		if err != nil || actor.UserID != alice.ID {
			t.Fatalf("%+v %v", actor, err)
		}
		for _, p := range domain.Permissions {
			if actor.Can(p) != slices.Contains(want, p) {
				t.Errorf("the token may %s: %v", p, actor.Can(p))
			}
		}
	}
	can(domain.LibraryView, domain.Sort)
	f.send("POST", "/tokens/1", "alice@example.com", url.Values{"module": {"library.view", "wish"}})
	can(domain.LibraryView, domain.Wish)
	f.send("POST", "/tokens/1", "alice@example.com", url.Values{"module": {"wish", "delete"}})
	f.send("POST", "/tokens/1", "bob@example.com", url.Values{"module": {"delete"}})
	f.send("POST", "/tokens/1", testAdmin, url.Values{"module": {"delete"}})
	can(domain.LibraryView, domain.Wish)
	// What the owner loses, the token loses at once.
	f.send("POST", "/users/"+strconv.FormatInt(alice.ID, 10), testAdmin, url.Values{"role": {"user"}, "module": {"wish"}})
	can(domain.Wish)
	for page, who := range map[string]string{"/profile": "alice@example.com", "/users": testAdmin} {
		if html := f.send("GET", page, who, nil).Body.String(); !strings.Contains(html, `data-module-off="library.view"`) || strings.Contains(html, `data-module-off="wish"`) {
			t.Errorf("%s does not say which modules of the token have no effect", page)
		}
	}
	if strings.Contains(f.send("GET", "/profile", "alice@example.com", nil).Body.String(), secret) {
		t.Error("the token is shown twice")
	}
	actor, err := f.access.Gate.Accounts.Program(t.Context(), secret)
	if err != nil || actor.UserID != alice.ID || actor.Can(domain.LibraryView) {
		t.Fatalf("the token can do more than its owner: %+v %v", actor, err)
	}
	f.send("POST", "/tokens/1/revoke", "bob@example.com", url.Values{})
	if _, err := f.access.Gate.Accounts.Program(t.Context(), secret); err != nil {
		t.Error("somebody else revoked the token")
	}
	if html := f.send("GET", "/users", testAdmin, nil).Body.String(); !strings.Contains(html, "My agent") || strings.Contains(html, secret) {
		t.Error("account managers do not see the token, or too much of it")
	}
	f.send("POST", "/tokens/1/revoke", testAdmin, url.Values{"back": {"users"}})
	if _, err := f.access.Gate.Accounts.Program(t.Context(), secret); err == nil {
		t.Error("the token still works")
	}
	for _, e := range f.audited(t) {
		if strings.Contains(e.Detail+e.ObjectID, secret) {
			t.Error("the token is in the audit log")
		}
	}
}

func TestProgramsAreNotServedHere(t *testing.T) {
	f := newAccessFixture(t)
	for _, path := range []string{"/mcp", "/api/v1/overview", "/api/v1/openapi.yaml"} {
		for _, method := range []string{"GET", "POST"} {
			if w := f.send(method, path, testAdmin, nil); w.Code != http.StatusNotFound && w.Code != http.StatusMethodNotAllowed {
				t.Errorf("%s %s: %d", method, path, w.Code)
			}
		}
	}
}

type unread struct{ t *testing.T }

func (u unread) Read([]byte) (int, error) {
	u.t.Error("a file is read although there is no room for it")
	return 0, errors.New("no room")
}
func (unread) Close() error { return nil }

func TestFewUploadsAreInMemory(t *testing.T) {
	f := newAccessFixture(t)
	for range uploadsAtOnce {
		f.uploads <- struct{}{}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	f.send("POST", importPath, testAdmin, url.Values{}, func(r *http.Request) {
		*r = *r.WithContext(ctx)
		r.Body = unread{t}
	})
}
