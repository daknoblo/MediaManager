//go:build unix

package server

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/store"
)

func (f *accessFixture) hiddenGlasshouse(t *testing.T, size int64) {
	t.Helper()
	st, ctx := testStore(f.Server), t.Context()
	folder := domain.Folder{Path: "Tresor", Role: domain.RoleMovies, AdminOnly: true}
	var err error
	if folder.ID, err = st.AddFolder(ctx, folder, func([]domain.Folder) error { return nil }); err != nil {
		t.Fatal(err)
	}
	f.put(t, "Tresor/Glasshouse (2015).mkv", 1)
	at := filepath.Join(f.files.Root(), "Tresor/Glasshouse (2015).mkv")
	if err := os.Truncate(at, size); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(at)
	name := naming.Parse(folder.Role, "Glasshouse (2015).mkv")
	if err := st.SaveSeen(ctx, folder, naming.Version, []store.SeenFile{{Path: "Glasshouse (2015).mkv", Size: info.Size(), ModTime: info.ModTime().UnixNano(), Name: &name}}); err != nil {
		t.Fatal(err)
	}
	open, err := st.Unexamined(ctx, folder.ID, 99)
	if err != nil || len(open) != 1 {
		t.Fatal(open, err)
	}
	if err := st.SaveTechnical(ctx, open[0], domain.ProbeOK, "", 99, domain.Technical{Width: 1920, Height: 1080, Duration: 6000, Codec: "h264", Range: domain.RangeSDR}); err != nil {
		t.Fatal(err)
	}
	if err := st.AssignFiles(ctx, &media.Title{Kind: media.MediaMovie, TMDBID: 7, Name: "Glasshouse", OriginalName: "Glasshouse", Year: 2015}, []store.Assignment{{FileID: open[0].ID}}); err != nil {
		t.Fatal(err)
	}
}

// What an administrator loads for a hidden folder ends in a download folder everybody can see.
// Neither it nor its end may be told to others.
func TestADeletedConcealedDownloadStaysConcealed(t *testing.T) {
	f := newDownloadsFixture(t)
	f.hiddenGlasshouse(t, 9e9)
	if err := f.access.Gate.Accounts.CreateRole(t.Context(), f.admin, "viewer", []domain.Permission{domain.LibraryView}); err != nil {
		t.Fatal(err)
	}
	f.account(t, "viewer@example.com", f.roleID(t, "viewer"))
	if w := f.send("POST", "/folders", testAdmin, url.Values{"path": {"loading"}, "role": {"download"}}); !strings.Contains(w.Header().Get("Location"), "folderAdded") {
		f.put(t, "loading/Keep/keep.txt", 3)
		w = f.send("POST", "/folders", testAdmin, url.Values{"path": {"loading"}, "role": {"download"}})
		if !strings.Contains(w.Header().Get("Location"), "folderAdded") {
			t.Fatal(w.Header().Get("Location"))
		}
	}
	w := f.send("POST", "/releases", testAdmin, url.Values{"kind": {"movie"}, "id": {"7"}, "purpose": {"better"}, "again": {"1"}})
	path := w.Header().Get("Location")
	html := f.runTasks(t, testAdmin, path, "data-release=")
	release := regexp.MustCompile(`data-release="(\d+)"`).FindStringSubmatch(html)[1]
	f.send("POST", "/downloads", testAdmin, url.Values{"release": {release}, "search": {"1"}})
	f.runTasks(t, testAdmin, "/downloads", `data-job="SABnzbd_nzo_1"`)
	f.put(t, "loading/Glasshouse.2015.1080p.WEB.x264-GRP/Glasshouse.2015.mkv", 90)
	f.sab.Finish("Completed", f.files.Root()+"/loading/Glasshouse.2015.1080p.WEB.x264-GRP", "")
	f.runTasks(t, testAdmin, "/downloads", `data-entry="SABnzbd_nzo_1"`)
	leaks := func(when string) {
		for _, page := range []string{"/downloads", "/intake", "/intake?show=waiting", "/progress", "/files?x=1", "/files/review", "/changes", "/title/movie/7", "/library", "/"} {
			body := f.send("GET", page, "viewer@example.com", nil).Body.String()
			for _, s := range []string{"Glasshouse.2015", "data-balance", "data-gained"} {
				if strings.Contains(body, s) {
					t.Errorf("%s: a viewer sees %q on %s", when, s, page)
				}
			}
		}
	}
	f.look(t)
	leaks("before a scan")
	f.send("POST", "/files/scan", testAdmin, url.Values{})
	f.work(t)
	leaks("after a scan")
	f.send("POST", "/settings/safety", testAdmin, url.Values{"sure": {"1"}})
	w = f.send("POST", "/downloads/removal", testAdmin, url.Values{"job": {"SABnzbd_nzo_1"}})
	plan := regexp.MustCompile(`name="plan" value="([^"]+)"`).FindStringSubmatch(w.Body.String())
	if plan == nil {
		t.Fatal(w.Code, w.Body.String())
	}
	f.send("POST", "/downloads/removal/execute", testAdmin, url.Values{"plan": {plan[1]}})
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		f.work(t)
		if _, err := os.Stat(filepath.Join(f.files.Root(), "loading/Glasshouse.2015.1080p.WEB.x264-GRP")); os.IsNotExist(err) {
			break
		}
	}
	leaks("after an administrator deleted it")
	v, _ := testStore(f.Server).UserByEmail(t.Context(), "viewer@example.com")
	if b, err := f.changes.Balance(t.Context(), domain.UserActor(v)); err != nil || b.Total().Files != 0 {
		t.Errorf("the space gained tells about it: %+v, %v", b, err)
	}
	if body := f.send("GET", "/changes", testAdmin, nil).Body.String(); !strings.Contains(body, "Glasshouse.2015") {
		t.Error("administrators do not see it")
	}
}

// The same for what is deleted while sorting.
func TestRemaindersOfAConcealedDownloadStayConcealed(t *testing.T) {
	f := newDownloadsFixture(t)
	f.hiddenGlasshouse(t, 9e9)
	if err := f.access.Gate.Accounts.CreateRole(t.Context(), f.admin, "viewer", []domain.Permission{domain.LibraryView}); err != nil {
		t.Fatal(err)
	}
	f.account(t, "viewer@example.com", f.roleID(t, "viewer"))
	f.put(t, "loading/Glasshouse.2015.1080p.WEB.x264-GRP/Glasshouse.2015.mkv", 90)
	f.put(t, "loading/Glasshouse.2015.1080p.WEB.x264-GRP/Glasshouse.2015.nfo", 9)
	f.send("POST", "/folders", testAdmin, url.Values{"path": {"loading"}, "role": {"download"}})
	path := f.send("POST", "/releases", testAdmin, url.Values{"kind": {"movie"}, "id": {"7"}, "purpose": {"better"}}).Header().Get("Location")
	release := regexp.MustCompile(`data-release="(\d+)"`).FindStringSubmatch(f.runTasks(t, testAdmin, path, "data-release="))[1]
	f.send("POST", "/downloads", testAdmin, url.Values{"release": {release}, "search": {"1"}})
	f.runTasks(t, testAdmin, "/downloads", `data-job="SABnzbd_nzo_1"`)
	f.sab.Finish("Completed", f.files.Root()+"/loading/Glasshouse.2015.1080p.WEB.x264-GRP", "")
	f.runTasks(t, testAdmin, "/downloads", `data-entry="SABnzbd_nzo_1"`)
	f.look(t)
	f.send("POST", "/settings/safety", testAdmin, url.Values{"sure": {"1"}})
	item := f.itemOf(t, "Glasshouse")
	form := choices(t, f.send("GET", item, testAdmin, nil).Body.String())
	for i, p := range form["path"] {
		at := "." + string(rune('0'+i))
		form.Set("action"+at, map[bool]string{true: "delete", false: "keep"}[strings.HasSuffix(p, ".nfo")])
	}
	w := f.send("POST", item+"/sort", testAdmin, form)
	plan, _, _ := strings.Cut(w.Header().Get("Location"), "?")
	f.send("POST", plan+"/confirm", testAdmin, url.Values{})
	f.work(t)
	for _, page := range []string{item, plan, "/changes", "/title/movie/7"} {
		if w := f.send("GET", page, "viewer@example.com", nil); strings.Contains(w.Body.String(), "Glasshouse.2015") {
			t.Errorf("a viewer reads its name on %s (%d)", page, w.Code)
		}
	}
}
