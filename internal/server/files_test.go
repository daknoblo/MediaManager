package server

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
)

// testProbe pretends that every file is a movie in full HD.
type testProbe struct{}

func (testProbe) Available() bool { return true }

func (testProbe) Probe(_ context.Context, f *os.File) (domain.Technical, error) {
	info, err := f.Stat()
	if err != nil {
		return domain.Technical{}, err
	}
	codec := "h264"
	if info.Size() < 50 {
		codec = "hevc"
	}
	return domain.Technical{Width: 1920, Height: 1080, Duration: 6000, Codec: codec, Audio: []domain.Track{{Language: "de", Channels: 6, Codec: "ac3"}}}, nil
}

func (f *accessFixture) put(t *testing.T, name string, size int) {
	t.Helper()
	path := filepath.Join(f.files.Root(), name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
}

// work runs waiting tasks until nothing is left to do.
func (f *accessFixture) work(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); f.tasks.Run(ctx) }()
	defer func() { cancel(); <-done }()
	st := testStore(f.Server)
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		open := 0
		for _, typ := range []string{"files.scan", "files.scan.hidden", "files.advice", "files.change", "intake.ask"} {
			tasks, err := st.OpenTasks(t.Context(), typ)
			if err != nil {
				t.Fatal(err)
			}
			open += len(tasks)
		}
		if open == 0 {
			return
		}
	}
	var left []domain.Task
	for _, typ := range []string{"files.scan", "files.scan.hidden", "files.advice", "files.change", "intake.ask"} {
		tasks, _ := st.OpenTasks(t.Context(), typ)
		left = append(left, tasks...)
	}
	t.Fatalf("tasks do not end: %+v", left)
}

// A library with a visible and a hidden folder and people with different rights.
func newFilesFixture(t *testing.T) *accessFixture {
	t.Helper()
	f := newAccessFixture(t)
	fakeTMDB(t, map[string]string{
		"/search/movie": `{"total_pages":1,"results":[{"id":1,"title":"The Cartographer","release_date":"2011-01-01"},{"id":4,"title":"Pale Horizon","release_date":"2001-01-01"},{"id":5,"title":"Glass Lantern","release_date":"2003-01-01"}]}`,
		"/movie/1":      `{"id":1,"title":"The Cartographer","release_date":"2011-01-01","runtime":100}`,
		"/movie/5":      `{"id":5,"title":"Glass Lantern","release_date":"2003-01-01","runtime":100}`,
		"/movie/4":      `{"id":4,"title":"Pale Horizon","release_date":"2001-01-01","runtime":100}`,
	})
	f.put(t, "Kino/The Cartographer (2011)/The.Cartographer.2011.1080p.x264.mkv", 90)
	f.put(t, "Kino/The Cartographer (2011)/The.Cartographer.2011.1080p.x265.mkv", 40)
	f.put(t, "Kino/Niemand kennt mich (1999).mkv", 60)
	f.put(t, "Tresor/Pale Horizon (2001).mkv", 90)
	f.put(t, "Tresor/The Cartographer (2011).mkv", 30)
	f.put(t, "Allerlei/Mein Geheimnis.mkv", 90)
	for _, form := range []url.Values{{"path": {"Kino"}, "role": {"movies"}}, {"path": {"Tresor"}, "role": {"movies"}, "hidden": {"1"}}, {"path": {"Allerlei"}, "role": {"other"}}} {
		if w := f.send("POST", "/folders", testAdmin, form); w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "done=folderAdded") {
			t.Fatalf("%v: %d %s", form, w.Code, w.Header().Get("Location"))
		}
	}
	f.work(t)
	role := func(name string, permissions ...domain.Permission) {
		f.account(t, name+"@example.com", permissions...)
	}
	role("viewer", domain.LibraryView)
	role("manager", domain.LibraryView, domain.Sort)
	f.account(t, "user@example.com")
	return f
}

func TestHiddenFoldersNeverReachOtherPeople(t *testing.T) {
	f := newFilesFixture(t)
	files, err := testStore(f.Server).Files(t.Context())
	if err != nil || len(files) != 6 {
		t.Fatalf("%d files, %v", len(files), err)
	}
	pages := []string{"/", "/library", "/library?q=pale", "/library?q=geheimnis", "/files", "/files?q=geheimnis", "/files?q=Tresor", "/files?folder=2", "/files?folder=3", "/files?show=pending", "/files/review", "/files/differences", "/versions", "/partials/files",
		"/title/movie/1", "/title/movie/4", "/progress", "/partials/progress", "/partials/start", "/partials/title/movie/1", "/partials/title/movie/4", "/gaps", "/cleanup", "/cleanup?kept=1", "/stats", "/stats/storage", "/stats/storage?library=2&period=all", "/stats/storage?library=3", "/logs", "/partials/activity", "/partials/diagnostics", "/settings?tab=media", "/settings?tab=other", "/quality", "/audit", "/partials/log", "/export/sync", "/collection", "/discover", "/suggestions"}
	for _, file := range files {
		pages = append(pages, "/files/"+strconv.FormatInt(file.ID, 10), "/files/"+strconv.FormatInt(file.ID, 10)+"/assign")
	}
	secrets := []string{"Tresor", "Geheimnis", "Allerlei", "Cartographer (2011).mkv"}
	for _, who := range []string{"user@example.com", "viewer@example.com", "manager@example.com"} {
		for _, page := range pages {
			w := f.send("GET", page, who, nil)
			body := w.Body.String()
			if strings.Contains(page, "q=") {
				body = strings.ReplaceAll(body, page[strings.Index(page, "q=")+2:], "") // the search box repeats the question
			}
			for _, secret := range secrets {
				if strings.Contains(body, secret) {
					t.Errorf("%s shows %q to %s", page, secret, who)
				}
			}
			if page == "/library" && strings.Contains(body, "Pale Horizon") {
				t.Errorf("the library lists a hidden title for %s", who)
			}
		}
	}
	// The title page itself comes from TMDB and says that the library lacks it.
	if body := f.send("GET", "/title/movie/4", "manager@example.com", nil).Body.String(); !strings.Contains(body, `data-owned="false"`) {
		t.Error("the title page reveals a hidden file")
	}
	for _, file := range files {
		w := f.send("GET", "/files/"+strconv.FormatInt(file.ID, 10), "viewer@example.com", nil)
		if want := map[bool]int{true: http.StatusNotFound, false: http.StatusOK}[file.AdminOnly]; w.Code != want {
			t.Errorf("%s: %d, want %d", file.Path, w.Code, want)
		}
	}
	// Two versions are visible to all with the right, the third one only to admins.
	if body := f.send("GET", "/versions", "viewer@example.com", nil).Body.String(); strings.Count(body, "data-version=") != 2 {
		t.Error("versions of a hidden folder are counted")
	}
	body := f.send("GET", "/versions", testAdmin, nil).Body.String()
	if strings.Count(body, "data-version=") != 3 {
		t.Errorf("administrators miss a version")
	}
	admin := f.send("GET", "/library", testAdmin, nil).Body.String()
	if !strings.Contains(admin, "Pale Horizon") {
		t.Error("administrators do not see hidden titles")
	}
	if !strings.Contains(admin, `data-hidden`) {
		t.Error("the library does not say what only administrators see")
	}
	// Once a media server has the title, it is no secret any more, but the folder is.
	auditSource(t, f.Server, []media.Item{{ID: "a", Name: "Pale Horizon", Type: media.Movie, ProductionYear: 2001, ProviderIDs: map[string]string{"Tmdb": "4"}}})
	if body := f.send("GET", "/library", testAdmin, nil).Body.String(); !strings.Contains(body, "Pale Horizon") || strings.Contains(body, `data-hidden`) {
		t.Error("a title everybody can see is marked as hidden")
	}
	if body := f.send("GET", "/library", "viewer@example.com", nil).Body.String(); !strings.Contains(body, "Pale Horizon") || strings.Contains(body, "Tresor") {
		t.Error("the title of the media server is missing or reveals the folder")
	}
}

func TestOnlyAdministratorsManageFolders(t *testing.T) {
	f := newFilesFixture(t)
	requests := []struct {
		method, path string
		form         url.Values
	}{
		{"GET", "/folders", nil}, {"GET", "/folders?path=Tresor", nil}, {"POST", "/folders", url.Values{"path": {"Kino"}, "role": {"movies"}}},
		{"POST", "/folders/2", url.Values{"role": {"movies"}}}, {"POST", "/folders/2/remove", url.Values{}}, {"POST", "/folders/2/accept", url.Values{}}, {"POST", "/folders/interval", url.Values{"hours": {"0"}}},
	}
	for _, who := range []string{"user@example.com", "viewer@example.com", "manager@example.com"} {
		for _, r := range requests {
			if w := f.send(r.method, r.path, who, r.form); w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "Tresor") {
				t.Errorf("%s %s as %s: %d", r.method, r.path, who, w.Code)
			}
		}
	}
	body := f.send("GET", "/folders", testAdmin, nil).Body.String()
	for _, want := range []string{"Tresor", "Kino", "Allerlei", `name="hidden" value="1" checked`} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	// Neither the audit log nor the list of tasks names a folder.
	for _, page := range []string{"/audit", "/logs"} {
		if body := f.send("GET", page, testAdmin, nil).Body.String(); strings.Contains(body, "Tresor") {
			t.Errorf("%s names a hidden folder", page)
		}
	}
	for _, bad := range []url.Values{{"path": {"../etc"}, "role": {"movies"}}, {"path": {"Kino/The Cartographer (2011)"}, "role": {"movies"}}, {"path": {""}, "role": {"movies"}}, {"path": {"Kino"}, "role": {"attic"}}} {
		if w := f.send("POST", "/folders", testAdmin, bad); w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "error=") {
			t.Errorf("%v: %d %s", bad, w.Code, w.Header().Get("Location"))
		}
	}
	if w := f.send("GET", "/folders?path=../..", testAdmin, nil); w.Code != http.StatusBadRequest {
		t.Errorf("browsing outside the root: %d", w.Code)
	}
}

func TestPagesWithoutMediaDirectory(t *testing.T) {
	f := newAccessFixture(t)
	if err := os.RemoveAll(f.files.Root()); err != nil {
		t.Fatal(err)
	}
	body := f.send("GET", "/folders", testAdmin, nil).Body.String()
	if !strings.Contains(body, "volumes:") || !strings.Contains(body, f.files.Root()+":ro") {
		t.Error("the page does not explain what belongs into the Compose file")
	}
	for _, page := range []string{"/", "/library", "/files", "/versions", "/gaps", "/stats", "/stats/storage", "/files/review", "/files/differences"} {
		if w := f.send("GET", page, testAdmin, nil); w.Code != http.StatusOK {
			t.Errorf("%s: %d", page, w.Code)
		}
	}
}

// Whoever looks after the media server has to see what it has got wrong.
func TestTheDifferencesNameWrongYears(t *testing.T) {
	f := newFilesFixture(t)
	cfg, st := f.cfg, testStore(f.Server)
	settings := cfg.Get()
	settings.Sources = append(settings.Sources, config.Source{ID: "home", Type: media.Jellyfin, Name: "Home", Enabled: true, Jellyfin: config.JellyfinSettings{URL: "https://media.example.test", APIKey: "x"}, Libraries: []config.Library{{ID: "all", Name: "All", Enabled: true}}})
	if err := cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	src, _ := cfg.Get().Source("home")
	if err := st.SaveSourceAttempt(t.Context(), src.ID, src.Fingerprint(), &media.Snapshot{Items: []media.Item{{ID: "x", Name: "Glass Lantern", Type: media.Movie, ProductionYear: 2003, ProviderIDs: map[string]string{"Tmdb": "5"},
		Path: "/media/Kino/Niemand kennt mich (1999).mkv", References: []media.Reference{{ID: "home", Type: media.Jellyfin, Name: "Home", LibraryID: "home/all"}}}}}, ""); err != nil {
		t.Fatal(err)
	}
	for locale, want := range map[string]string{"de": "Medienserver: Glass Lantern (2003). Im Namen steht 1999.", "en": "Media server: Glass Lantern (2003). The name says 1999."} {
		f.send("POST", "/profile", "viewer@example.com", url.Values{"locale": {locale}})
		if body := f.send("GET", "/files/differences", "viewer@example.com", nil).Body.String(); !strings.Contains(body, want) || !strings.Contains(body, "Niemand kennt mich (1999).mkv") {
			t.Errorf("%s: %q is missing", locale, want)
		}
	}
	f.account(t, "carol@example.com", domain.Wish)
	for who, want := range map[string]bool{"viewer@example.com": true, "carol@example.com": false} {
		if body := f.send("GET", "/", who, nil).Body.String(); strings.Contains(body, `href="/files/differences#other-year"`) != want {
			t.Errorf("%s: note on the start page: want %v", who, want)
		}
	}
}

func TestAssigningAFileByHand(t *testing.T) {
	f := newFilesFixture(t)
	var unknown int64
	files, err := testStore(f.Server).Files(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if strings.HasPrefix(file.Path, "Niemand") {
			unknown = file.ID
		}
	}
	page := "/files/" + strconv.FormatInt(unknown, 10) + "/assign"
	if w := f.send("POST", page, "viewer@example.com", url.Values{"title": {"movie:4"}}); w.Code != http.StatusForbidden {
		t.Errorf("without the right: %d", w.Code)
	}
	if body := f.send("GET", page, "manager@example.com", nil).Body.String(); !strings.Contains(body, `value="movie:4"`) {
		t.Error("no titles are offered")
	}
	for _, bad := range []url.Values{{"title": {"movie:0"}}, {"title": {"x"}}, {}, {"title": {"tv:4"}, "season": {"x"}, "episodes": {"1"}}} {
		if w := f.send("POST", page, "manager@example.com", bad); !strings.Contains(w.Header().Get("Location"), "error=invalid") {
			t.Errorf("%v: %s", bad, w.Header().Get("Location"))
		}
	}
	if w := f.send("POST", page, "manager@example.com", url.Values{"title": {"movie:4"}}); w.Header().Get("Location") != "/files/review?done=assigned" {
		t.Fatalf("%d %s", w.Code, w.Header().Get("Location"))
	}
	// From now on everybody may know that the title is there, but not where.
	body := f.send("GET", "/title/movie/4", "user@example.com", nil).Body.String()
	if !strings.Contains(body, `data-owned="true"`) || strings.Contains(body, "Niemand") || strings.Contains(body, "Kino") {
		t.Error("the title page is wrong for people without rights")
	}
	if body := f.send("GET", "/title/movie/4", "viewer@example.com", nil).Body.String(); !strings.Contains(body, "Niemand kennt mich") {
		t.Error("the title page lacks the file")
	}
}

func TestEpisodeNumbers(t *testing.T) {
	for text, want := range map[string]int{"3": 1, "3-5": 3, "1, 4": 2, "": 0, "x": 0, "5-3": 0, "1-900": 0, "-1": 0} {
		if got := episodeNumbers(text); len(got) != want {
			t.Errorf("%q: %v", text, got)
		}
	}
}

func TestQualityProfileIsValidated(t *testing.T) {
	f := newFilesFixture(t)
	good := url.Values{"height": {"1080"}, "percent": {"10"}, "language": {"de"}, "codec": {"hevc"}, "range": {"1"}}
	if w := f.send("POST", "/quality", testAdmin, good); w.Header().Get("Location") != "/quality?done=saved" {
		t.Fatalf("%s", w.Header().Get("Location"))
	}
	for key, value := range map[string]string{"height": "17", "percent": "-1", "codec": "<b>", "language": "klingon"} {
		form := url.Values{}
		for k, v := range good {
			form[k] = v
		}
		form.Set(key, value)
		if w := f.send("POST", "/quality", testAdmin, form); w.Header().Get("Location") != "/quality?error=invalid" {
			t.Errorf("%s=%s: %s", key, value, w.Header().Get("Location"))
		}
	}
	if w := f.send("POST", "/quality", "viewer@example.com", good); w.Code != http.StatusForbidden {
		t.Errorf("%d", w.Code)
	}
	p, err := f.files.Profile(t.Context(), f.admin)
	if err != nil || p.Height != 1080 || p.Codec != "hevc" || !p.KeepRange || p.KeepLanguages {
		t.Errorf("%+v, %v", p, err)
	}
}

// Files on the disk close gaps a media server still reports.
func TestFilesCloseGaps(t *testing.T) {
	f := newFilesFixture(t)
	owned, err := f.library.Owned(t.Context())
	if err != nil || !owned["movie:1"] || owned["movie:4"] {
		t.Fatalf("%v, %v", owned, err)
	}
	snapshot, err := testStore(f.Server).SourceSnapshot(t.Context(), media.Disk, media.Disk)
	if err != nil || snapshot.Snapshot == nil || len(snapshot.Snapshot.Items) != 1 {
		t.Fatalf("%+v, %v", snapshot, err)
	}
	for _, file := range []store.SourceSnapshot{snapshot} {
		for _, item := range file.Snapshot.Items {
			if strings.Contains(item.Name, "Pale") {
				t.Error("a hidden title is published")
			}
		}
	}
}
