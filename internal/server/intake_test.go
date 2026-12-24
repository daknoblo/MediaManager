//go:build unix

package server

import (
	"bytes"
	"database/sql"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
)

// newIntakeFixture has a visible and a hidden download folder with one movie each.
func newIntakeFixture(t *testing.T) *accessFixture {
	t.Helper()
	f := newFilesFixture(t)
	f.put(t, "Eingang/Glass.Lantern.2003.2160p.WEB.x265-GRP/Glass.Lantern.2003.2160p.WEB.x265-GRP.mkv", 45)
	f.put(t, "Eingang/Glass.Lantern.2003.2160p.WEB.x265-GRP/Glass.Lantern.2003.2160p.WEB.x265-GRP.de.srt", 20)
	f.put(t, "Schleuse/The.Cartographer.2011.2160p.x265-Tresor/The.Cartographer.2011.2160p.x265-Tresor.mkv", 46)
	for _, form := range []url.Values{{"path": {"Eingang"}, "role": {"download"}}, {"path": {"Schleuse"}, "role": {"download"}, "hidden": {"1"}}} {
		if w := f.send("POST", "/folders", testAdmin, form); !strings.Contains(w.Header().Get("Location"), "done=folderAdded") {
			t.Fatalf("%v: %d %s", form, w.Code, w.Header().Get("Location"))
		}
	}
	f.account(t, "sorter@example.com", f.role(t, "sorter", domain.LibraryView, domain.Sort))
	f.account(t, "deleter@example.com", f.role(t, "deleter", domain.LibraryView, domain.Sort, domain.Delete))
	f.look(t)
	return f
}

func (f *accessFixture) look(t *testing.T) {
	t.Helper()
	if err := f.sorting.Look(t.Context()); err != nil {
		t.Fatal(err)
	}
	testAhead.Add(int64(11 * time.Minute))
	if err := f.sorting.Look(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.work(t)
}

func (f *accessFixture) tree(t *testing.T) string {
	t.Helper()
	var all []string
	err := filepath.WalkDir(f.files.Root(), func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		all = append(all, fmt.Sprintln(p, d.IsDir(), info.Size(), info.ModTime().UnixNano()))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(all, "")
}

func (f *accessFixture) itemOf(t *testing.T, name string) string {
	t.Helper()
	items, err := testStore(f.Server).IntakeItems(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range items {
		if strings.HasPrefix(i.Name, name) {
			return "/intake/" + strconv.FormatInt(i.ID, 10)
		}
	}
	t.Fatalf("%s is not in the intake", name)
	return ""
}

// choices reads the form of an entry as a browser would send it.
func choices(t *testing.T, html string) url.Values {
	t.Helper()
	_, form, ok := strings.Cut(html, `/sort"`)
	if !ok {
		t.Fatalf("there is nothing to decide: %s", regexp.MustCompile(`(?s)<main.*`).FindString(html))
	}
	form, _, _ = strings.Cut(form, "</form>")
	out := url.Values{}
	for _, input := range regexp.MustCompile(`<input[^>]*>`).FindAllString(form, -1) {
		part := func(name string) string {
			m := regexp.MustCompile(` ` + name + `="([^"]*)"`).FindStringSubmatch(input)
			if m == nil {
				return ""
			}
			return m[1]
		}
		if kind := part("type"); (kind == "radio" || kind == "checkbox") && !strings.Contains(input, " checked") {
			continue
		}
		out.Add(part("name"), part("value"))
	}
	for _, s := range regexp.MustCompile(`(?s)<select[^>]* name="([^"]*)".*?</select>`).FindAllStringSubmatch(form, -1) {
		if m := regexp.MustCompile(`<option[^>]*value="([^"]*)"[^>]* selected`).FindStringSubmatch(s[0]); m != nil {
			out.Add(s[1], m[1])
		}
	}
	return out
}

func TestSortingInTheInterface(t *testing.T) {
	f := newIntakeFixture(t)
	page := f.itemOf(t, "Glass")
	get := func(path, who string) string {
		t.Helper()
		w := f.send("GET", path, who, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("%s as %s: %d", path, who, w.Code)
		}
		return w.Body.String()
	}
	html := get(page, "sorter@example.com")
	if !strings.Contains(html, "Glass Lantern (2003)") || !strings.Contains(html, "data-preview") {
		t.Fatalf("neither target nor preview mode: %s", html)
	}
	if html := get(page, "viewer@example.com"); strings.Contains(html, `type="submit"`) {
		t.Error("somebody who only looks is offered changes")
	}
	order := choices(t, html)
	before := f.tree(t)
	w := f.send("POST", page+"/sort", "sorter@example.com", order)
	plan := w.Header().Get("Location")
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(plan, "/plans/") {
		t.Fatalf("%d %s", w.Code, plan)
	}
	if html := get(plan, "sorter@example.com"); !strings.Contains(html, "Glass.Lantern.2003.2160p.WEB.x265-GRP.de.srt") {
		t.Error("the preview does not show every file")
	}
	f.send("POST", plan+"/confirm", "sorter@example.com", url.Values{})
	f.work(t)
	if f.tree(t) != before {
		t.Fatal("the preview mode changed something")
	}
	if e := f.audited(t)[0]; e.Action != "files.confirm" || e.Outcome != "preview" {
		t.Errorf("audit: %+v", e)
	}

	// Only an administrator switches it off, and only on purpose.
	for who, form := range map[string]url.Values{"manager@example.com": {"sure": {"1"}}, testAdmin: {}} {
		f.send("POST", "/settings/safety", who, form)
		if !f.cfg.Get().Safety.WhatIf {
			t.Fatalf("%s switched the preview mode off with %v", who, form)
		}
	}
	if w := f.send("POST", "/settings/safety", testAdmin, url.Values{"sure": {"1"}}); w.Header().Get("Location") != "/settings/safety?done=saved" {
		t.Fatalf("%d %s", w.Code, w.Header().Get("Location"))
	}
	// What was shown in preview mode is no consent to anything later.
	if w := f.send("POST", plan+"/confirm", "sorter@example.com", url.Values{}); strings.Contains(w.Header().Get("Location"), "done=started") && f.tree(t) != before {
		t.Error("an old preview was carried out")
	}
	w = f.send("POST", page+"/sort", "viewer@example.com", order)
	if w.Code != http.StatusForbidden {
		t.Errorf("sorting without the permission: %d", w.Code)
	}
	w = f.send("POST", page+"/sort", "sorter@example.com", order)
	plan = w.Header().Get("Location")
	f.work(t)
	target := filepath.Join(f.files.Root(), "Kino/Glass Lantern (2003)/Glass.Lantern.2003.2160p.WEB.x265-GRP.mkv")
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("%s: %v\n%s", plan, err, f.tree(t))
	}
	if html := get("/changes", "viewer@example.com"); !strings.Contains(html, "Glass.Lantern") {
		t.Error("the change is not in the journal")
	}
}

func TestNewPagesHideHiddenFolders(t *testing.T) {
	f := newIntakeFixture(t)
	hidden := f.itemOf(t, "The.Cartographer")
	if _, err := f.cfg.UpdateGlobals(func(c *config.Settings) error { c.Safety = config.SafetySettings{}; return nil }); err != nil {
		t.Fatal(err)
	}
	w := f.send("GET", hidden, testAdmin, nil)
	form := choices(t, w.Body.String())
	form.Set("title", "movie:5")
	form.Set("clash.0", "both")
	for _, name := range []string{"deleter@example.com", "sorter@example.com", "manager@example.com", "viewer@example.com"} {
		for _, action := range []string{"", "/refresh", "/title", "/ask", "/keep", "/sort"} {
			method := "POST"
			if action == "" {
				method = "GET"
			}
			w := f.send(method, hidden+action, name, form)
			if !strings.Contains(w.Header().Get("Location"), "error=gone") && w.Code != http.StatusNotFound && w.Code != http.StatusForbidden {
				t.Errorf("%s%s for %s: %d %s", hidden, action, name, w.Code, w.Header().Get("Location"))
			}
		}
	}
	plan := f.send("POST", hidden+"/sort", testAdmin, form).Header().Get("Location")
	if !strings.HasPrefix(plan, "/plans/") {
		t.Fatalf("%s: %v", plan, form)
	}
	plan, _, _ = strings.Cut(plan, "?")
	f.send("POST", plan+"/confirm", testAdmin, url.Values{})
	f.work(t)
	if html := f.send("GET", "/changes", testAdmin, nil).Body.String(); !strings.Contains(html, "Tresor") {
		t.Fatalf("the administrator does not see the change, %s", plan)
	}
	for _, who := range []string{"deleter@example.com", "sorter@example.com", "manager@example.com", "viewer@example.com", "user@example.com"} {
		for _, page := range []string{"/", "/progress", "/partials/progress", "/partials/start", "/title/movie/5", "/partials/title/movie/1", "/partials/title/movie/5", "/intake", "/intake?show=done", "/intake?show=all", "/intake/compare", "/changes", plan, "/settings/sorting", "/settings/sorting/import", "/logs", "/audit", "/partials/activity", "/partials/log", "/downloads", "/files/review"} {
			for _, secret := range []string{"Schleuse", "Tresor"} {
				if w := f.send("GET", page, who, nil); strings.Contains(w.Body.String(), secret) {
					t.Errorf("%s shows %q to %s", page, secret, who)
				}
			}
		}
	}
	// The file itself is public now, but not where it came from.
	if w := f.send("GET", "/title/movie/1", "deleter@example.com", nil); w.Code != http.StatusOK || strings.Contains(w.Body.String(), "Schleuse") {
		t.Errorf("the history of the title: %d", w.Code)
	}
	if w := f.send("GET", plan, "deleter@example.com", nil); w.Code != http.StatusNotFound {
		t.Errorf("a plan about hidden files: %d", w.Code)
	}
}

func TestDeletingVersionsInTheInterface(t *testing.T) {
	f := newIntakeFixture(t)
	if _, err := f.cfg.UpdateGlobals(func(c *config.Settings) error { c.Safety = config.SafetySettings{}; return nil }); err != nil {
		t.Fatal(err)
	}
	files, err := testStore(f.Server).Files(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, x := range files {
		ids[filepath.Base(x.Path)] = strconv.FormatInt(x.ID, 10)
	}
	old, better := ids["The.Cartographer.2011.1080p.x264.mkv"], ids["The.Cartographer.2011.1080p.x265.mkv"]
	if w := f.send("POST", "/versions/removal", "sorter@example.com", url.Values{"file": {old}}); w.Code != http.StatusForbidden {
		t.Errorf("without the permission: %d", w.Code)
	}
	if w := f.send("POST", "/versions/removal", "deleter@example.com", url.Values{"file": {old, better}}); w.Code != http.StatusBadRequest {
		t.Errorf("all versions: %d %s", w.Code, w.Header().Get("Location"))
	}
	plan := f.send("POST", "/versions/removal", "deleter@example.com", url.Values{"file": {old}}).Header().Get("Location")
	path := filepath.Join(f.files.Root(), "Kino/The Cartographer (2011)/The.Cartographer.2011.1080p.x264.mkv")
	f.work(t)
	if _, err := os.Stat(path); err != nil || !strings.HasPrefix(plan, "/plans/") {
		t.Fatalf("%s: %v", plan, err)
	}
	if w := f.send("POST", plan+"/confirm", "sorter@example.com", url.Values{}); strings.Contains(w.Header().Get("Location"), "done=started") {
		t.Error("somebody else confirmed the plan")
	}
	f.send("POST", plan+"/confirm", "deleter@example.com", url.Values{})
	f.work(t)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("still there: %v\n%s", err, f.send("GET", plan, "deleter@example.com", nil).Body.String())
	}
	if e := f.audited(t); !slices.ContainsFunc(e, func(e domain.AuditEntry) bool { return e.Action == "file.delete" && e.Outcome == "ok" }) {
		t.Error("the deletion is not in the audit log")
	}
}

func TestTakeoverFromAutoFileMover(t *testing.T) {
	f := newIntakeFixture(t)
	copied := filepath.Join(t.TempDir(), "copy.db")
	db, err := sql.Open("sqlite", "file:"+copied)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE settings(key TEXT, value TEXT); CREATE TABLE folder_notes(path TEXT, description TEXT); CREATE TABLE sources(path TEXT); CREATE TABLE libraries(path TEXT, kind TEXT);
		INSERT INTO settings VALUES('threshold', '0.85'), ('ignore_patterns', '_UNPACK_*,*.nzb'), ('ai_context', 'Two people live here.'), ('api_key', 'top-secret'), ('auto_apply', 'true');
		INSERT INTO folder_notes VALUES('/dataroot/Kino', 'Everything for the evening'), ('/elsewhere/x', 'Another place');
		INSERT INTO libraries VALUES('/dataroot/Kino', 'movie');`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	data, err := os.ReadFile(copied)
	if err != nil {
		t.Fatal(err)
	}
	upload := func(who string, data []byte) (int, string, string) {
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		_ = form.WriteField("_epoch", f.cfg.Gate().Token())
		_ = form.WriteField("prefix", "/dataroot")
		part, _ := form.CreateFormFile("file", "copy.db")
		_, _ = part.Write(data)
		_ = form.Close()
		w := f.send("POST", takeoverPath, who, nil, func(r *http.Request) {
			r.Body, r.ContentLength = io.NopCloser(&body), int64(body.Len())
			r.Header.Set("Content-Type", form.FormDataContentType())
		})
		return w.Code, w.Header().Get("Location"), w.Body.String()
	}
	if code, _, _ := upload("manager@example.com", data); code != http.StatusForbidden {
		t.Errorf("somebody else: %d", code)
	}
	if _, to, _ := upload(testAdmin, []byte("SQLite format 3\x00 but nothing else")); !strings.Contains(to, "error=foreign") {
		t.Errorf("a broken file: %s", to)
	}
	code, _, html := upload(testAdmin, data)
	id := regexp.MustCompile(`name="id" value="([^"]+)"`).FindStringSubmatch(html)
	if code != http.StatusOK || id == nil || strings.Contains(html, "top-secret") || !strings.Contains(html, "/elsewhere/x") {
		t.Fatalf("%d %s", code, html)
	}
	if v, _ := f.sorting.Settings(t.Context()); v.Threshold != 90 {
		t.Fatal("the preview changed settings")
	}
	f.send("POST", takeoverPath+"/apply", testAdmin, url.Values{"id": {id[1]}, "threshold": {"1"}, "ignore": {"1"}, "context": {"1"}, "notes": {"1"}})
	v, err := f.sorting.Settings(t.Context())
	if err != nil || v.Threshold != 85 || !slices.Contains(v.Ignore, "*.nzb") || v.Context != "Two people live here." || v.Auto {
		t.Fatalf("%+v, %v", v, err)
	}
	if html := f.send("GET", "/settings/sorting", testAdmin, nil).Body.String(); !strings.Contains(html, "Everything for the evening") {
		t.Error("the note is missing")
	}
}

// Deleting a finished download takes its files along, but nothing next to it.
func TestDeletingAFinishedDownloadWithItsFiles(t *testing.T) {
	f := newDownloadsFixture(t)
	f.put(t, "loading/Glasshouse.2015.1080p.WEB.x264-GRP/Glasshouse.2015.mkv", 90)
	f.put(t, "loading/Glasshouse.2015.1080p.WEB.x264-GRP/info.txt", 9)
	f.put(t, "loading/Other/Other.mkv", 80)
	for _, form := range []url.Values{{"path": {"loading"}, "role": {"download"}}} {
		if w := f.send("POST", "/folders", testAdmin, form); !strings.Contains(w.Header().Get("Location"), "done=folderAdded") {
			t.Fatal(w.Header().Get("Location"))
		}
	}
	_, release := f.search(t)
	f.send("POST", "/downloads", testAdmin, url.Values{"release": {release}, "search": {"1"}})
	f.runTasks(t, testAdmin, "/downloads", `data-job="SABnzbd_nzo_1"`)
	f.sab.Finish("Completed", f.files.Root()+"/loading/Glasshouse.2015.1080p.WEB.x264-GRP", "")
	if html := f.runTasks(t, testAdmin, "/downloads", `data-entry="SABnzbd_nzo_1"`); html == "" {
		t.Fatal("not finished")
	}
	if w := f.send("POST", "/settings/safety", testAdmin, url.Values{"sure": {"1"}}); !strings.Contains(w.Header().Get("Location"), "done=saved") {
		t.Fatal(w.Header().Get("Location"))
	}
	w := f.send("POST", "/downloads/removal", testAdmin, url.Values{"job": {"SABnzbd_nzo_1"}})
	plan := regexp.MustCompile(`name="plan" value="([^"]+)"`).FindStringSubmatch(w.Body.String())
	if plan == nil || !strings.Contains(w.Body.String(), "Glasshouse") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	f.send("POST", "/downloads/removal/execute", testAdmin, url.Values{"plan": {plan[1]}})
	gone := func(name string) bool {
		_, err := os.Stat(filepath.Join(f.files.Root(), name))
		return os.IsNotExist(err)
	}
	for deadline := time.Now().Add(5 * time.Second); !gone("loading/Glasshouse.2015.1080p.WEB.x264-GRP") && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		f.work(t)
	}
	if !gone("loading/Glasshouse.2015.1080p.WEB.x264-GRP") || gone("loading/Other/Other.mkv") || gone("loading") {
		t.Fatal(f.tree(t))
	}
}

// SABnzbd can put several downloads into one directory. Then nobody knows whose files
// they are.
func TestASharedDirectoryIsNotDeleted(t *testing.T) {
	f := newDownloadsFixture(t)
	f.put(t, "loading/films/Glasshouse.2015.1080p.WEB.x264-GRP.mkv", 90)
	f.put(t, "loading/films/Other.mkv", 80)
	if w := f.send("POST", "/folders", testAdmin, url.Values{"path": {"loading"}, "role": {"download"}}); !strings.Contains(w.Header().Get("Location"), "done=folderAdded") {
		t.Fatal(w.Header().Get("Location"))
	}
	_, release := f.search(t)
	f.send("POST", "/downloads", testAdmin, url.Values{"release": {release}, "search": {"1"}})
	f.runTasks(t, testAdmin, "/downloads", `data-job="SABnzbd_nzo_1"`)
	f.sab.Finish("Completed", f.files.Root()+"/loading/films", "")
	f.runTasks(t, testAdmin, "/downloads", `data-entry="SABnzbd_nzo_1"`)
	f.send("POST", "/settings/safety", testAdmin, url.Values{"sure": {"1"}})
	w := f.send("POST", "/downloads/removal", testAdmin, url.Values{"job": {"SABnzbd_nzo_1"}})
	plan := regexp.MustCompile(`name="plan" value="([^"]+)"`).FindStringSubmatch(w.Body.String())
	if plan == nil || strings.Contains(w.Body.String(), "Other.mkv") {
		t.Fatalf("%d", w.Code)
	}
	f.send("POST", "/downloads/removal/execute", testAdmin, url.Values{"plan": {plan[1]}})
	f.work(t)
	if tree := f.tree(t); !strings.Contains(tree, "Other.mkv") || !strings.Contains(tree, "Glasshouse") {
		t.Fatal(tree)
	}
}
