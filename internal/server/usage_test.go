package server

import (
	"database/sql"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/daknoblo/MediaManager/internal/domain"
)

// enhancerDB is a small database the way enhancer writes it.
func enhancerDB(t *testing.T, more string) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "enhancer.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE folders(id INTEGER PRIMARY KEY, name TEXT, path TEXT); CREATE TABLE media(path TEXT); CREATE TABLE schedule(id INTEGER);
		CREATE TABLE snapshots(id INTEGER PRIMARY KEY, folder_id INTEGER, at TEXT, summary TEXT);
		CREATE TABLE prowlarr(id INTEGER, api_key TEXT); INSERT INTO prowlarr VALUES(1, 'a-secret-key');
		INSERT INTO folders VALUES(1, '<b>Kino</b>', 'kino'), (2, 'Serien', 'shows');
		INSERT INTO snapshots(folder_id, at, summary) VALUES(1, '2026-01-10T10:00:00Z', '{"Count":3,"Bytes":1500000000}'), (1, '2026-02-10T10:00:00Z', '{"Count":4,"Bytes":2500000000}'), (2, '2026-02-10T10:00:00Z', '{"Count":4,"Bytes":5000000000}');` + more); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestStorageStatistics(t *testing.T) {
	f := newFilesFixture(t)
	viewer, admin := f.page(t, "/stats/storage", "viewer@example.com"), f.page(t, "/stats/storage", testAdmin)
	// Three files in Kino, and two more only administrators see.
	for who, c := range map[string]struct {
		page  string
		files string
	}{"viewer": {viewer, `data-files="3"`}, "admin": {admin, `data-files="5"`}} {
		if !strings.Contains(c.page, c.files) || !strings.Contains(c.page, `id="history"`) || !strings.Contains(c.page, `role="img"`) {
			t.Errorf("%s: no numbers", who)
		}
	}
	for _, no := range []string{"data-drive", "data-outlook", "/stats/storage/import", "Tresor"} {
		if strings.Contains(viewer, no) {
			t.Errorf("others see %s", no)
		}
	}
	if !strings.Contains(admin, "/stats/storage/import") || !strings.Contains(admin, "Tresor") {
		t.Error("administrators see less")
	}
	// Every line leads to its files.
	link := regexp.MustCompile(`data-share="([^"]+)" data-files="(\d+)"[^>]*><a class="[^"]*" href="(/files\?[^"]+)"`)
	lines := link.FindAllStringSubmatch(viewer, -1)
	if len(lines) < 4 {
		t.Fatalf("%d lines", len(lines))
	}
	for _, m := range lines {
		list := f.page(t, strings.ReplaceAll(m[3], "&amp;", "&"), "viewer@example.com")
		if rows := len(regexp.MustCompile(`<tr data-file="`).FindAllString(list, -1)); strconv.Itoa(rows) != m[2] {
			t.Errorf("%s: %d files, the line says %s", m[3], rows, m[2])
		}
	}
	for _, page := range []string{"/stats/storage?library=99&period=nonsense", "/stats/storage?library=-1", "/stats/storage?library=x&period=90"} {
		f.page(t, page, "viewer@example.com")
	}
	for _, path := range []string{"/stats/storage/import", "/stats/storage/import/apply", "/stats/storage/import/forget"} {
		if w := f.send("POST", path, "viewer@example.com", url.Values{}); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}

func TestFileFilters(t *testing.T) {
	f := newFilesFixture(t)
	rows := func(query, who string) int {
		t.Helper()
		return len(regexp.MustCompile(`<tr data-file="`).FindAllString(f.page(t, "/files?"+query, who), -1))
	}
	for query, want := range map[string]int{"": 3, "folder=library": 3, "folder=1": 3, "folder=1&folder=2": 3, "format=mkv": 3, "format=mp4": 0, "format=mp4&format=mkv": 3, "min=1": 0, "min=-5&max=abc": 3, "max=0,5": 3, "lines=1080&lines=720": 3, "better=1": 3} {
		if got := rows(query, "viewer@example.com"); got != want {
			t.Errorf("%s: %d files, want %d", query, got, want)
		}
	}
	first := func(query string) string {
		m := regexp.MustCompile(`<tr data-file="(\d+)"`).FindStringSubmatch(f.page(t, "/files?"+query, "viewer@example.com"))
		return m[1]
	}
	if first("sort=size") == first("sort=size&reverse=1") {
		t.Error("the order cannot be reversed")
	}
	html := f.page(t, "/files?codec=%3Cscript%3E&codec=h264&folder=2&min=0.5", "viewer@example.com")
	if strings.Contains(html, "<script>&") || strings.Contains(html, "Tresor") || !strings.Contains(html, "chip-active") {
		t.Error("a filter is not escaped, or names a hidden folder")
	}
	f.account(t, "loader@example.com", domain.LibraryView, domain.Download)
	if strings.Contains(html, `name="better"`) || !strings.Contains(f.page(t, "/files", "loader@example.com"), `name="better"`) {
		t.Error("what the indexers have is offered to the wrong people")
	}
	if rows("better=1", "loader@example.com") != 0 {
		t.Error("nothing was found yet")
	}
}

func TestTakingOverStorage(t *testing.T) {
	f := newFilesFixture(t)
	send := func(data []byte) (int, string, string) {
		t.Helper()
		w := f.uploadTo(t, storageImportPath, testAdmin, data)
		return w.Code, w.Header().Get("Location"), w.Body.String()
	}
	if _, to, _ := send([]byte("no database")); to != storageImportPath+"?error=foreign" {
		t.Error(to)
	}
	// What is too large for memory waits in a file, which has the keys of enhancer in it.
	t.Setenv("TMPDIR", t.TempDir())
	if _, to, _ := send(make([]byte, 9<<20)); to != storageImportPath+"?error=foreign" {
		t.Error(to)
	}
	if left, err := os.ReadDir(os.TempDir()); err != nil || len(left) != 0 {
		t.Errorf("the upload is still there: %v %v", left, err)
	}
	code, to, html := send(enhancerDB(t, ""))
	if code != http.StatusOK {
		t.Fatalf("%d %s", code, to)
	}
	id := regexp.MustCompile(`name="id" value="([^"]+)"`).FindStringSubmatch(html)
	if id == nil || strings.Contains(html, "<b>Kino") || strings.Contains(html, "a-secret-key") || !strings.Contains(html, `data-new="2"`) || strings.Count(html, "data-new=") != 1 {
		t.Fatal("the preview is wrong")
	}
	folders, err := testStore(f.Server).Folders(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	kino := ""
	for _, v := range folders {
		if v.Path == "Kino" {
			kino = strconv.FormatInt(v.ID, 10)
		}
	}
	form := url.Values{"id": {id[1]}, "target-1": {kino}, "target-2": {"0"}}
	form.Set("target-2", kino)
	if html := f.send("POST", storageImportPath+"/apply", testAdmin, form).Body.String(); !strings.Contains(html, `role="alert"`) {
		t.Error("two libraries for one folder")
	}
	form.Set("target-1", "0")
	if html := f.send("POST", storageImportPath+"/apply", testAdmin, form).Body.String(); !strings.Contains(html, `data-new="1"`) || !strings.Contains(html, `role="status"`) {
		t.Error("other folders are not shown first")
	}
	w := f.send("POST", storageImportPath+"/apply", testAdmin, form)
	if w.Header().Get("Location") != "/stats/storage?done=imported&days=1&events=0" {
		t.Fatalf("%d %s", w.Code, w.Header().Get("Location"))
	}
	if html := f.page(t, "/stats/storage?period=all", testAdmin); !strings.Contains(html, "chart-line-other") {
		t.Error("the history is not shown")
	}
	if w := f.send("POST", storageImportPath+"/apply", testAdmin, form); w.Header().Get("Location") != storageImportPath+"?error=expired" {
		t.Error(w.Header().Get("Location"))
	}
	if w := f.send("POST", storageImportPath+"/forget", testAdmin, url.Values{}); w.Header().Get("Location") != storageImportPath+"?done=forgotten" {
		t.Error(w.Header().Get("Location"))
	}
	if html := f.page(t, "/stats/storage?period=all", testAdmin); strings.Contains(html, "chart-line-other") {
		t.Error("it is still there")
	}
}
