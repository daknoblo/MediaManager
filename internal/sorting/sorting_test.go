//go:build unix

package sorting

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/acquisition/fakes"
	"github.com/daknoblo/MediaManager/internal/ai"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/disk"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/foundry"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/tasks"
	"github.com/daknoblo/MediaManager/internal/titles"
	"github.com/daknoblo/MediaManager/internal/wishes"
)

// catalog is what TMDB knows in these tests. All titles are invented.
type catalog struct {
	mu      sync.Mutex
	down    bool
	answers map[string]string
}

func (c *catalog) RoundTrip(r *http.Request) (*http.Response, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r.URL.Host != "api.themoviedb.org" {
		return http.DefaultTransport.(*http.Transport).Clone().RoundTrip(r)
	}
	if c.down {
		return nil, errors.New("no route")
	}
	status, body := http.StatusNotFound, "{}"
	if v, ok := c.answers[strings.TrimPrefix(r.URL.Path, "/3")]; ok {
		status, body = http.StatusOK, v
	}
	if strings.HasPrefix(r.URL.Path, "/3/search/") {
		needle := strings.ToLower(strings.Fields(r.URL.Query().Get("query") + " x")[0])
		var all struct {
			Results []map[string]any `json:"results"`
		}
		_ = json.Unmarshal([]byte(body), &all)
		all.Results = slices.DeleteFunc(all.Results, func(m map[string]any) bool {
			return !strings.Contains(strings.ToLower(fmt.Sprint(m["title"], m["name"])), needle)
		})
		raw, _ := json.Marshal(all)
		body = string(raw)
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

var known = map[string]string{
	"/search/movie": `{"results":[{"id":1,"title":"The Cartographer","release_date":"2011-01-01"},{"id":2,"title":"Glasshouse","release_date":"2015-03-01"},{"id":3,"title":"Glasshouse","release_date":"1998-03-01"},{"id":4,"title":"Who: Is It?","release_date":"2004-03-01"},{"id":5,"title":"Deep Ice","release_date":"2016-03-01"}]}`,
	"/search/tv":    `{"results":[{"id":11,"name":"Neon Harbour","first_air_date":"2015-04-01"},{"id":12,"name":"Eiswelten","first_air_date":"2019-04-01"}]}`,
	"/movie/1":      `{"id":1,"title":"The Cartographer","release_date":"2011-01-01","runtime":100}`,
	"/movie/2":      `{"id":2,"title":"Glasshouse","release_date":"2015-03-01","runtime":100}`,
	"/movie/3":      `{"id":3,"title":"Glasshouse","release_date":"1998-03-01","runtime":100}`,
	"/movie/4":      `{"id":4,"title":"Who: Is It?","release_date":"2004-03-01","runtime":100}`,
	"/movie/5":      `{"id":5,"title":"Deep Ice","release_date":"2016-03-01","runtime":100,"genres":[{"id":99,"name":"Documentary"}]}`,
	"/tv/11":        `{"id":11,"name":"Neon Harbour","first_air_date":"2015-04-01","status":"Ended","seasons":[{"season_number":1,"episode_count":10},{"season_number":2,"episode_count":8}]}`,
	"/tv/12":        `{"id":12,"name":"Eiswelten","first_air_date":"2019-04-01","status":"Ended","seasons":[{"season_number":1,"episode_count":6}]}`,
}

// prober reads the technical data from the content of a file: lines, minutes and codec.
type prober struct{}

func (prober) Available() bool { return true }

func (prober) Probe(_ context.Context, f *os.File) (domain.Technical, error) {
	raw := make([]byte, 100)
	n, _ := f.ReadAt(raw, 0)
	lines, minutes, codec := 1080, 100, "h264"
	_, _ = fmt.Sscan(string(raw[:n]), &lines, &minutes, &codec)
	return domain.Technical{Height: lines, Width: lines * 16 / 9, Duration: float64(minutes * 60), Codec: codec, Range: domain.RangeSDR, Audio: []domain.Track{{Language: "de", Channels: 6}}}, nil
}

type fixture struct {
	*Service
	t        *testing.T
	st       *store.Store
	root     string
	tmdb     *catalog
	sab      *fakes.SAB
	logs     *bytes.Buffer
	changes  *fileops.Files
	acquire  *acquisition.Service
	queue    *tasks.Queue
	admin    domain.Actor
	sorter   domain.Actor // may sort
	deleter  domain.Actor // may sort and delete
	watcher  domain.Actor // may only look
	jellyfin *httptest.Server
	rescans  int
	told     string // what the media server was told last
	ahead    time.Duration
	written  int
	files    *inventory.Service
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "mediamanager.db"))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadStore(dir, st)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, st: st, root: filepath.Join(dir, "media"), tmdb: &catalog{answers: maps.Clone(known)}, sab: fakes.NewSAB(), logs: &bytes.Buffer{}}
	if drive := os.Getenv("MM_TEST_DRIVE"); drive != "" { // see scripts/network-drive-test.sh
		if f.root, err = os.MkdirTemp(drive, "mm-test-"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(f.root) })
	}
	t.Cleanup(f.sab.Close)
	old := http.DefaultTransport
	http.DefaultTransport = &through{f.tmdb, old}
	t.Cleanup(func() { http.DefaultTransport = old })
	f.jellyfin = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.Header.Get("X-Emby-Token") == "jelly-key" && (r.URL.Path == "/Library/Refresh" || r.URL.Path == "/Library/Media/Updated") {
			f.rescans++
			raw, _ := io.ReadAll(r.Body)
			f.told = string(raw)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusTeapot)
	}))
	t.Cleanup(f.jellyfin.Close)
	settings := cfg.Get()
	settings.Safety = config.SafetySettings{}
	settings.TMDB = config.TMDBSettings{APIKey: "key", Language: "en-US", Region: "DE"}
	settings.Downloads.SABnzbd = config.ServiceSettings{URL: f.sab.URL, APIKey: fakes.SABKey}
	settings.Sources = append(settings.Sources, config.Source{ID: "home", Type: media.Jellyfin, Name: "Home", Enabled: true, Jellyfin: config.JellyfinSettings{URL: f.jellyfin.URL, APIKey: "jelly-key"}})
	if err := cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	f.sab.Root = f.root
	log := slog.New(slog.NewTextHandler(f.logs, nil))
	if err := os.MkdirAll(f.root, 0o755); err != nil {
		t.Fatal(err)
	}
	reader := disk.New(f.root)
	reader.Retries = nil
	queue := tasks.New(st, cfg.Gate(), log)
	model := titles.New(cfg, st, log)
	lib := library.New(cfg, st, model, log)
	language := ai.New(cfg, foundry.Identity{}, log)
	files := inventory.New(cfg, st, reader, prober{}, model, lib, language, queue, log, nil)
	lib.WithFiles(files)
	effects := fileops.New(cfg)
	f.changes = fileops.NewFiles(effects, st, f.root, queue, nil, log)
	f.acquire = acquisition.New(cfg, st, effects, model, lib, files, wishes.New(st, nil, lib, log), queue, log).WithMedia(f.changes)
	f.Service = New(Parts{Config: cfg, Store: st, Disk: reader, Files: files, Changes: f.changes, Effects: effects, Titles: model, Downloads: f.acquire, AI: language, Queue: queue, Log: log})
	f.files, f.queue = files, queue
	f.now = func() time.Time { return time.Now().Add(f.ahead) }
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); queue.Run(ctx) }()
	t.Cleanup(func() { stop(); <-done; _ = st.Close() })
	f.admin = f.account("admin@example.com", domain.BuiltinAdmin)
	f.sorter = f.account("sorter@example.com", "", domain.LibraryView, domain.Sort)
	f.deleter = f.account("deleter@example.com", "", domain.LibraryView, domain.Sort, domain.Delete)
	f.watcher = f.account("watcher@example.com", "", domain.LibraryView)
	return f
}

// through sends requests to TMDB to the catalog and everything else on.
type through struct {
	*catalog
	next http.RoundTripper
}

func (r *through) RoundTrip(q *http.Request) (*http.Response, error) {
	if q.URL.Host == "api.themoviedb.org" {
		return r.catalog.RoundTrip(q)
	}
	return r.next.RoundTrip(q)
}

func (f *fixture) account(email, builtin string, permissions ...domain.Permission) domain.Actor {
	f.t.Helper()
	ctx := f.t.Context()
	var role int64
	roles, err := f.st.Roles(ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, r := range roles {
		if builtin != "" && r.Builtin == builtin {
			role = r.ID
		}
	}
	if role == 0 {
		if role, err = f.st.CreateRole(ctx, email, permissions); err != nil {
			f.t.Fatal(err)
		}
	}
	id, err := f.st.CreateUser(ctx, email, "", &role)
	if err != nil {
		f.t.Fatal(err)
	}
	u, err := f.st.UserByID(ctx, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return domain.UserActor(u)
}

func (f *fixture) folder(at string, role domain.FolderRole, hidden bool) int64 {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Join(f.root, at), 0o755); err != nil {
		f.t.Fatal(err)
	}
	id, err := f.files.AddFolder(f.t.Context(), f.admin, at, role, hidden)
	if err != nil {
		f.t.Fatal(err)
	}
	f.idle() // so that it is not read while a test still writes files
	return id
}

// usual are the folders most tests need.
func (f *fixture) usual() {
	f.folder("in", domain.RoleDownload, false)
	f.folder("films", domain.RoleMovies, false)
	f.folder("shows", domain.RoleSeries, false)
	f.scan()
}

// put writes a file. head describes what a probe finds in it: lines, minutes, codec.
func (f *fixture) put(at, head string, size int) {
	f.t.Helper()
	f.written++
	full := filepath.Join(f.root, at)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		f.t.Fatal(err)
	}
	text := fmt.Sprintf("%s file number %d %s\n", head, f.written, at)
	raw := bytes.Repeat([]byte(text), size/len(text)+1)[:max(size, len(text))]
	if err := os.WriteFile(full, raw, 0o644); err != nil {
		f.t.Fatal(err)
	}
	when := time.Now().Add(-48*time.Hour - time.Duration(f.written)*time.Minute)
	if err := os.Chtimes(full, when, when); err != nil {
		f.t.Fatal(err)
	}
}

// idle waits until no task is left that is due.
func (f *fixture) idle() {
	f.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		open := 0
		for _, typ := range []string{inventory.TaskScan, inventory.TaskScanHidden, fileops.TaskFiles, TaskAsk} {
			list, err := f.st.OpenTasks(f.t.Context(), typ)
			if err != nil {
				f.t.Fatal(err)
			}
			for _, t := range list {
				if t.State == domain.TaskRunning || !t.RunAfter.After(time.Now()) {
					open++
				}
			}
		}
		if open == 0 {
			return
		}
	}
	f.t.Fatal("tasks do not end\n" + f.logs.String())
}

func (f *fixture) scan() {
	f.t.Helper()
	if err := f.files.Scan(f.t.Context(), f.admin, 0); err != nil {
		f.t.Fatal(err)
	}
	f.idle()
}

// look goes through the download folders as if so much time had passed.
func (f *fixture) look(later time.Duration) {
	f.t.Helper()
	f.ahead += later
	if err := f.Look(f.t.Context()); err != nil {
		f.t.Fatal(err)
	}
	f.idle()
}

// ready lets everything that is complete be recognized.
func (f *fixture) ready() {
	f.t.Helper()
	f.look(0)
	f.look(11 * time.Minute)
}

func (f *fixture) entry(name string) Detail {
	f.t.Helper()
	items, err := f.st.IntakeItems(f.t.Context(), 0)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, i := range items {
		if i.Name == name {
			d, err := f.Detail(f.t.Context(), f.admin, i.ID)
			if err != nil {
				f.t.Fatal(err)
			}
			return d
		}
	}
	f.t.Fatalf("there is no entry %s", name)
	return Detail{}
}

func (f *fixture) sees(actor domain.Actor, show string) []string {
	f.t.Helper()
	l, err := f.List(f.t.Context(), actor, show, 1, 100)
	if err != nil {
		f.t.Fatal(err)
	}
	var out []string
	for _, e := range l.Entries {
		out = append(out, e.Name)
	}
	slices.Sort(out)
	return out
}

func (f *fixture) tree() []string {
	f.t.Helper()
	var out []string
	err := filepath.WalkDir(f.root, func(p string, e os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(f.root, p)
		if !e.IsDir() {
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *fixture) has(at string) bool {
	_, err := os.Lstat(filepath.Join(f.root, at))
	return err == nil
}

func (f *fixture) sort(actor domain.Actor, name string, o Order) (Outcome, error) {
	f.t.Helper()
	d := f.entry(name)
	if o.Signature == "" {
		o.Signature = d.Signature
	}
	out, err := f.Sort(f.t.Context(), actor, d.ID, o)
	f.idle()
	return out, err
}

func (f *fixture) must(actor domain.Actor, name string, o Order) Outcome {
	f.t.Helper()
	out, err := f.sort(actor, name, o)
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *fixture) confirm(actor domain.Actor, plan string) domain.Plan {
	f.t.Helper()
	if _, reason, err := f.Confirm(f.t.Context(), actor, plan); err != nil || reason != "" {
		f.t.Fatal(reason, err)
	}
	f.idle()
	p, err := f.st.Plan(f.t.Context(), plan)
	if err != nil {
		f.t.Fatal(err)
	}
	return p
}

func (f *fixture) settings(change func(*Settings)) {
	f.t.Helper()
	v, err := f.Settings(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	change(&v)
	if err := f.SetSettings(f.t.Context(), f.admin, v); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) safety(v config.SafetySettings) {
	f.t.Helper()
	if _, err := f.cfg.UpdateGlobals(func(c *config.Settings) error { c.Safety = v; return nil }); err != nil {
		f.t.Fatal(err)
	}
}

const (
	house      = "Glasshouse.2015.1080p.WEB.x264-GRP"
	housePlace = "films/Glasshouse (2015)/"
)

func (f *fixture) house() {
	f.put("in/"+house+"/"+house+".mkv", "1080 100 h264", 40_000)
	f.put("in/"+house+"/"+house+".de.srt", "", 60)
	f.put("in/"+house+"/"+house+".nfo", "", 60)
	f.put("in/"+house+"/Sample/glasshouse-sample.mkv", "1080 1 h264", 900)
	f.put("in/"+house+"/proof.txt", "", 60)
}

func TestACertainDownloadIsSorted(t *testing.T) {
	f := newFixture(t)
	f.usual()
	f.house()
	f.ready()
	d := f.entry(house)
	if d.State != StateCertain || d.Main().TMDBID != 2 || d.Main().Confidence < 90 || !f.has("in/"+house+"/"+house+".mkv") {
		t.Fatalf("%s %s %+v", d.State, d.IntakeItem.Reason, d.Main())
	}
	// Without the switch nothing happens by itself.
	f.look(time.Hour)
	if len(f.tree()) != 5 {
		t.Fatal(f.tree())
	}
	// Automatic sorting without automatic deletion leaves the rest.
	f.settings(func(v *Settings) { v.Auto = true })
	f.look(time.Minute)
	for _, at := range []string{housePlace + house + ".mkv", housePlace + house + ".de.srt", housePlace + house + ".nfo", "in/" + house + "/Sample/glasshouse-sample.mkv", "in/" + house + "/proof.txt"} {
		if !f.has(at) {
			t.Errorf("%s is missing: %v", at, f.tree())
		}
	}
	if d := f.entry(house); d.State != StateDone || d.IntakeItem.Reason != WhyLeftover {
		t.Fatalf("%s %s", d.State, d.IntakeItem.Reason)
	}
	// The inventory knows at once, without a scan.
	of, err := f.files.OfTitle(t.Context(), f.watcher, media.MediaMovie, 2)
	if err != nil || len(of.Rows) != 1 || of.Rows[0].Path != "Glasshouse (2015)/"+house+".mkv" || of.Rows[0].Match != domain.FileFound {
		t.Fatalf("%+v %v", of, err)
	}
	// The next look does not start over.
	f.look(time.Hour)
	if d := f.entry(house); d.State != StateDone {
		t.Fatal(d.State)
	}
}

func TestAutomaticDeletionOnlyTakesWhatIsWorthNothing(t *testing.T) {
	f := newFixture(t)
	f.usual()
	f.house()
	dir := "in/" + house + "/"
	f.put(dir+"extras.rar", "", 500)
	f.look(0)
	f.settings(func(v *Settings) { v.Auto, v.AutoDelete = true, true })
	f.look(11 * time.Minute)
	if d := f.entry(house); d.State != StateReview || d.IntakeItem.Reason != WhyArchive || len(f.tree()) != 6 {
		t.Fatalf("an archive did not stop it: %s %v", d.State, f.tree())
	}
	if err := os.Remove(filepath.Join(f.root, dir+"extras.rar")); err != nil {
		t.Fatal(err)
	}
	f.put(dir+"Trailer/trailer.mkv", "1080 2 h264", 800)
	f.put(dir+"booklet.pdf", "", 100)
	// A sample as long as the movie is none, whatever its name says.
	f.put(dir+"Sample/long-sample.mkv", "1080 90 h264", 950)
	f.ready()
	want := []string{housePlace + house + ".de.srt", housePlace + house + ".mkv", housePlace + house + ".nfo", dir + "Sample/long-sample.mkv", dir + "Trailer/trailer.mkv", dir + "booklet.pdf"}
	if got := f.tree(); !slices.Equal(got, want) {
		t.Fatalf("got  %v\nwant %v", got, want)
	}
	_, total, err := f.changes.Changes(t.Context(), f.watcher, 0, 50)
	if err != nil || total != 5 {
		t.Fatalf("%d changes are recorded, %v", total, err)
	}
}

func TestSeriesGoIntoTheirSeasons(t *testing.T) {
	f := newFixture(t)
	f.usual()
	f.put("shows/Neon Harbour/Staffel 1/Neon.Harbour.S01E01.mkv", "720 50 h264", 20_000)
	f.scan()
	pack := "Neon.Harbour.S01E02-E04.German.1080p-GRP"
	f.put("in/"+pack+"/Neon.Harbour.S01E02.mkv", "1080 50 h264", 30_000)
	f.put("in/"+pack+"/Neon.Harbour.S01E03E04.mkv", "1080 100 h264", 40_000)
	f.put("in/"+pack+"/Neon.Harbour.S01E02.de.srt", "", 60)
	f.put("in/"+pack+"/Neon.Harbour.S02E01.mkv", "1080 50 h264", 30_000)
	f.ready()
	if out := f.must(f.sorter, pack, Order{}); !out.Started {
		t.Fatalf("%+v", out)
	}
	for _, at := range []string{"Staffel 1/Neon.Harbour.S01E02.mkv", "Staffel 1/Neon.Harbour.S01E03E04.mkv", "Staffel 1/Neon.Harbour.S01E02.de.srt", "Season 02/Neon.Harbour.S02E01.mkv"} {
		if !f.has("shows/Neon Harbour/" + at) {
			t.Errorf("%s is missing: %v", at, f.tree())
		}
	}
	if f.has("in/" + pack) {
		t.Error("the empty directory is left")
	}
	// The same numbers of another series are another matter.
	f.put("in/Eiswelten.S01E01.mkv", "1080 50 h264", 30_000)
	f.ready()
	if d := f.entry("Eiswelten.S01E01.mkv"); d.State != StateCertain || d.Main().Target != "shows/Eiswelten (2019)/Season 01/Eiswelten.S01E01.mkv" {
		t.Fatalf("%s %+v", d.IntakeItem.Reason, d.Main())
	}
	// An episode nobody knows is no certain one.
	f.put("in/Eiswelten.S01E09.mkv", "1080 50 h264", 30_000)
	f.ready()
	if d := f.entry("Eiswelten.S01E09.mkv"); d.State != StateReview || d.IntakeItem.Reason != WhyEpisode {
		t.Fatalf("%s %+v", d.IntakeItem.Reason, d.Main())
	}
}

func TestWhatTheLibraryHasAlready(t *testing.T) {
	old := housePlace + "Glasshouse.2015.720p.mkv"
	setup := func(t *testing.T) *fixture {
		f := newFixture(t)
		f.usual()
		f.put(old, "720 100 h264", 20_000)
		f.put(housePlace+"Glasshouse.2015.720p.srt", "", 70)
		f.scan()
		f.house()
		f.settings(func(v *Settings) { v.Auto, v.AutoDelete = true, true })
		f.ready()
		return f
	}
	f := setup(t)
	d := f.entry(house)
	if d.State != StateReview || d.IntakeItem.Reason != WhyClash || !f.has(old) || !f.has("in/"+house+"/"+house+".mkv") {
		t.Fatalf("%s %s %v", d.State, d.IntakeItem.Reason, f.tree())
	}
	if c := d.Main().Clashes; len(c) != 1 || c[0].Verdict != inventory.VerdictBetter || !c[0].Replaceable {
		t.Fatalf("%+v", c)
	}
	// Somebody has to say what happens.
	if _, err := f.sort(f.deleter, house, Order{}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := f.sort(f.sorter, house, Order{Clash: ClashReplace}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("replaced without the permission to delete: %v", err)
	}
	t.Run("replace", func(t *testing.T) {
		f := setup(t)
		out := f.must(f.deleter, house, Order{Clash: ClashReplace})
		if out.Started || !f.has(old) {
			t.Fatal("replaced without confirmation")
		}
		if p := f.confirm(f.deleter, out.Plan.ID); p.State != domain.PlanDone {
			t.Fatalf("%+v", p)
		}
		if b := must(f.ops.Balance(t.Context(), f.watcher)); b.Replaced.Files != 1 || b.Replaced.Bytes >= 0 || b.Replaced.Bytes < -40_000 || b.Versions.Files != 0 || len(b.Months) != 1 {
			t.Errorf("a larger file was put in place of another: %+v", b)
		}
		// Subtitles are never taken for the video, neither the new nor the old ones.
		if f.has(old) || !f.has(housePlace+house+".mkv") || !f.has(housePlace+house+".de.srt") || !f.has(housePlace+"Glasshouse.2015.720p.srt") {
			t.Fatal(f.tree())
		}
	})
	t.Run("both", func(t *testing.T) {
		f := setup(t)
		if out := f.must(f.sorter, house, Order{Clash: ClashBoth}); !out.Started || !f.has(old) || !f.has(housePlace+house+".mkv") {
			t.Fatal(f.tree())
		}
	})
	t.Run("discard", func(t *testing.T) {
		f := setup(t)
		out := f.must(f.deleter, house, Order{Clash: ClashDiscard})
		if p := f.confirm(f.deleter, out.Plan.ID); p.State != domain.PlanDone || !f.has(old) || f.has("in/"+house+"/"+house+".mkv") {
			t.Fatalf("%+v %v", p, f.tree())
		}
	})
	t.Run("the same name", func(t *testing.T) {
		f := newFixture(t)
		f.usual()
		same := housePlace + house + ".mkv"
		f.put(same, "720 100 h264", 20_000)
		f.scan()
		f.house()
		f.ready()
		out := f.must(f.deleter, house, Order{Clash: ClashReplace})
		if p := f.confirm(f.deleter, out.Plan.ID); p.State != domain.PlanDone {
			t.Fatalf("%+v", p)
		}
		raw, err := os.ReadFile(filepath.Join(f.root, same))
		if err != nil || !strings.HasPrefix(string(raw), "1080") || len(raw) < 40_000 {
			t.Fatalf("%.30s %v %v", raw, err, f.tree())
		}
		of, err := f.files.OfTitle(t.Context(), f.admin, media.MediaMovie, 2)
		if err != nil || len(of.Rows) != 1 || of.Rows[0].Tech.Height != 1080 {
			t.Fatalf("%+v %v", of.Rows, err)
		}
	})
	t.Run("both of the same name", func(t *testing.T) {
		f := newFixture(t)
		f.usual()
		f.put(housePlace+strings.ToUpper(house)+".mkv", "720 100 h264", 20_000)
		f.scan()
		f.house()
		f.ready()
		f.must(f.sorter, house, Order{Clash: ClashBoth})
		if !f.has(housePlace+house+" (2).mkv") || !f.has(housePlace+house+" (2).de.srt") {
			t.Fatal(f.tree())
		}
	})
}

// An episode that is part of a longer file must not be the reason that the rest goes.
func TestDoubleEpisodes(t *testing.T) {
	f := newFixture(t)
	f.usual()
	double := "shows/Neon Harbour (2015)/Season 01/Neon.Harbour.S01E01E02.mkv"
	f.put(double, "720 100 h264", 20_000)
	f.scan()
	f.put("in/Neon.Harbour.S01E02.1080p.mkv", "1080 50 h264", 30_000)
	f.ready()
	d := f.entry("Neon.Harbour.S01E02.1080p.mkv")
	if d.IntakeItem.Reason != WhyClash || len(d.Main().Clashes) != 1 || d.Main().Clashes[0].Replaceable {
		t.Fatalf("%s %+v", d.IntakeItem.Reason, d.Main().Clashes)
	}
	if _, err := f.sort(f.deleter, d.Name, Order{Clash: ClashReplace}); !errors.Is(err, ErrInvalid) || !f.has(double) {
		t.Fatal(err)
	}
	// The other way round both episodes are covered.
	f.put("in/Neon.Harbour.S02E01E02.1080p.mkv", "1080 100 h264", 40_000)
	f.put("shows/Neon Harbour (2015)/Season 02/Neon.Harbour.S02E02.mkv", "720 50 h264", 20_000)
	f.scan()
	f.ready()
	if c := f.entry("Neon.Harbour.S02E01E02.1080p.mkv").Main().Clashes; len(c) != 1 || !c[0].Replaceable {
		t.Fatalf("%+v", c)
	}
}

func TestAnEntryIsLeftAloneUntilItIsComplete(t *testing.T) {
	f := newFixture(t)
	f.usual()
	f.settings(func(v *Settings) { v.Auto = true })
	name := "in/" + house + "/" + house + ".mkv"
	f.put(name, "1080 100 h264", 10_000)
	f.look(0)
	for size := range 5 {
		f.put(name, "1080 100 h264", 20_000+size*10_000)
		f.look(9 * time.Minute)
		if d := f.entry(house); d.State != StateWaiting || d.IntakeItem.Reason != WaitQuiet {
			t.Fatalf("%s %s", d.State, d.IntakeItem.Reason)
		}
	}
	f.put("in/"+house+"/more.part", "", 10)
	f.look(0)
	f.look(time.Hour)
	if d := f.entry(house); d.State != StateWaiting || d.IntakeItem.Reason != WaitGrow {
		t.Fatalf("%s %s", d.State, d.IntakeItem.Reason)
	}
	if err := os.Remove(filepath.Join(f.root, "in", house, "more.part")); err != nil {
		t.Fatal(err)
	}
	f.ready()
	if !f.has(housePlace + house + ".mkv") {
		t.Fatal(f.tree())
	}
	// What is unpacked right now, hidden or left out does not even appear.
	f.settings(func(v *Settings) { v.Ignore = []string{"unwanted", "*.iso"} })
	for _, dir := range []string{"_UNPACK_Deep.Ice.2016", "_FAILED_Deep.Ice.2016", ".hidden", "Something Unwanted 2016"} {
		f.put("in/"+dir+"/Deep.Ice.2016.mkv", "1080 100 h264", 9_000)
	}
	f.put("in/disc.iso", "", 100)
	f.ready()
	if got := append(f.sees(f.admin, ShowWaiting), f.sees(f.admin, ShowReview)...); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestSABnzbdSaysWhenADownloadIsComplete(t *testing.T) {
	f := newFixture(t)
	f.usual()
	f.sab.Set(func() {
		f.sab.Queue = []*fakes.Job{{ID: "a", Name: house, Category: "*", Status: "Downloading", MB: 10, Left: 1}}
	})
	run, stop := context.WithCancel(t.Context())
	defer stop()
	ended := make(chan struct{})
	go func() { defer close(ended); f.acquire.Run(run) }()
	f.house()
	await := func(state string) {
		t.Helper()
		for range 600 {
			a, err := f.acquire.Arrivals(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if a.Of("in/"+house).State == state {
				return
			}
			_, _ = f.acquire.Overview(t.Context(), f.admin, true)
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("SABnzbd is not known to be %q", state)
	}
	await(acquisition.ArrivalBusy)
	f.look(0)
	f.look(24 * time.Hour)
	if d := f.entry(house); d.State != StateWaiting || d.IntakeItem.Reason != WaitBusy {
		t.Fatalf("%s %s", d.State, d.IntakeItem.Reason)
	}
	// Once it says so nobody has to wait any longer.
	f.sab.Finish("Completed", f.root+"/in/"+house, "")
	await(acquisition.ArrivalDone)
	f.ahead = 0
	f.look(0)
	if d := f.entry(house); d.State != StateCertain {
		t.Fatalf("%s %s", d.State, d.IntakeItem.Reason)
	}
	stop()
	<-ended
}

func TestNothingChangesInPreviewMode(t *testing.T) {
	f := newFixture(t)
	f.usual()
	f.put(housePlace+"Glasshouse.2015.720p.mkv", "720 100 h264", 20_000)
	f.scan()
	f.house()
	f.put("in/The.Cartographer.2011.1080p.mkv", "1080 100 h264", 30_000)
	f.settings(func(v *Settings) { v.Auto, v.AutoDelete = true, true })
	f.safety(config.SafetySettings{WhatIf: true})
	before := f.tree()
	f.ready()
	out := f.must(f.deleter, house, Order{Clash: ClashReplace})
	if out.Reason != fileops.WhatIf || out.Started || len(out.Plan.Steps) == 0 {
		t.Fatalf("%+v", out)
	}
	if _, reason, err := f.Confirm(t.Context(), f.deleter, out.Plan.ID); err != nil || reason != fileops.WhatIf {
		t.Fatal(reason, err)
	}
	f.look(time.Hour)
	if got := f.tree(); !slices.Equal(got, before) {
		t.Fatalf("%v", got)
	}
	c, err := f.Comparison(t.Context(), f.watcher, "", 1)
	if err != nil || c.Counts[OutcomeOpen] != 3 {
		t.Fatalf("%+v %v", c, err)
	}

	// Another program sorts them now, one as expected and one somewhere else.
	rename := func(from, to string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(f.root, path.Dir(to)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(f.root, from), filepath.Join(f.root, to)); err != nil {
			t.Fatal(err)
		}
	}
	rename("in/The.Cartographer.2011.1080p.mkv", "films/The Cartographer (2011)/The.Cartographer.2011.1080p.mkv")
	rename("in/"+house+"/"+house+".mkv", "films/Other/"+house+".mkv")
	rename("in/"+house+"/"+house+".de.srt", "films/Other/"+house+".de.srt")
	if err := os.RemoveAll(filepath.Join(f.root, "in", house)); err != nil {
		t.Fatal(err)
	}
	f.look(11 * time.Minute)
	f.ahead = 0
	f.scan()
	f.look(0)
	c, err = f.Comparison(t.Context(), f.watcher, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	outcome := map[string]string{}
	for _, d := range c.List {
		outcome[path.Base(d.Source)] = d.Outcome
	}
	want := map[string]string{"The.Cartographer.2011.1080p.mkv": OutcomeSame, house + ".mkv": OutcomeOther, house + ".de.srt": OutcomeOther, "glasshouse-sample.mkv": OutcomeSame, "proof.txt": OutcomeSame}
	for name, o := range want {
		if outcome[name] != o {
			t.Errorf("%s: %q, want %q", name, outcome[name], o)
		}
	}
	if c.Settled != 3 || c.Agreed != 2 || c.Sure != 1 || c.Wrong != 0 {
		t.Errorf("%+v", c)
	}
}

// A download can be gone before it is complete for MediaManager. Its decision still has
// to be there to be compared.
func TestThePreviewIsFasterThanTheOtherProgram(t *testing.T) {
	f := newFixture(t)
	f.usual()
	f.safety(config.SafetySettings{WhatIf: true})
	f.house()
	f.look(0)
	d := f.entry(house)
	if d.State != StateWaiting {
		t.Fatal(d.State)
	}
	if err := os.MkdirAll(filepath.Join(f.root, housePlace), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(f.root, "in", house, house+".mkv"), filepath.Join(f.root, housePlace, house+".mkv")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(f.root, "in", house)); err != nil {
		t.Fatal(err)
	}
	f.look(time.Minute)
	c, err := f.Comparison(t.Context(), f.admin, OutcomeSame, 1)
	if err != nil || c.Agreed < 1 {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestVersionsCanBeDeletedButNeverTheLast(t *testing.T) {
	f := newFixture(t)
	f.usual()
	small, large := housePlace+"Glasshouse.2015.720p.mkv", housePlace+"Glasshouse.2015.1080p.mkv"
	f.put(small, "720 100 h264", 20_000)
	f.put(housePlace+"Glasshouse.2015.720p.de.srt", "", 50)
	f.put(large, "1080 100 h264", 40_000)
	f.put("films/Alone (2011)/The.Cartographer.2011.mkv", "1080 100 h264", 30_000)
	f.scan()
	id := func(at string) int64 {
		t.Helper()
		l, err := f.files.Files(t.Context(), f.admin, inventory.FileQuery{Size: 1000})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range l.Rows {
			if r.Folder+"/"+r.Path == at {
				return r.ID
			}
		}
		t.Fatalf("%s is not known", at)
		return 0
	}
	ctx := t.Context()
	if _, _, err := f.RemoveVersions(ctx, f.sorter, []int64{id(small)}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatal(err)
	}
	if _, _, err := f.RemoveVersions(ctx, f.deleter, []int64{id(small), id(large)}); !errors.Is(err, ErrLast) {
		t.Fatal(err)
	}
	if _, _, err := f.RemoveVersions(ctx, f.deleter, []int64{id("films/Alone (2011)/The.Cartographer.2011.mkv")}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal(err)
	}
	// Two people each delete another version. Only one of them succeeds.
	first, _, err := f.RemoveVersions(ctx, f.deleter, []int64{id(small)})
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := f.RemoveVersions(ctx, f.admin, []int64{id(large)})
	if err != nil {
		t.Fatal(err)
	}
	if p := f.confirm(f.deleter, first.ID); p.State != domain.PlanDone {
		t.Fatalf("%+v", p)
	}
	if p := f.confirm(f.admin, second.ID); p.State != domain.PlanFailed || p.Steps[0].Problem != domain.StopLast {
		t.Fatalf("%+v", p)
	}
	if f.has(small) || f.has(housePlace+"Glasshouse.2015.720p.de.srt") || !f.has(large) {
		t.Fatal(f.tree())
	}
	if groups, err := f.files.AllVersions(ctx, f.admin); err != nil || len(groups) != 0 {
		t.Fatalf("%v %v", groups, err)
	}
	// Only what is really gone counts, and only for those who may know about it.
	if b := must(f.ops.Balance(ctx, f.watcher)); b.Versions.Files != 2 || b.Versions.Bytes < 20_000 || b.Total() != b.Versions {
		t.Errorf("%+v", b)
	}
	folders := must(f.st.Folders(ctx))
	if err := f.files.UpdateFolder(ctx, f.admin, folders[slices.IndexFunc(folders, func(d domain.Folder) bool { return d.Path == "films" })].ID, domain.RoleMovies, true); err != nil {
		t.Fatal(err)
	}
	if b := must(f.ops.Balance(ctx, f.watcher)); b.Total().Files != 0 {
		t.Errorf("a hidden folder shows: %+v", b)
	}
	if b := must(f.ops.Balance(ctx, f.admin)); b.Total().Files != 2 {
		t.Errorf("%+v", b)
	}
}

func TestHiddenFoldersStayHidden(t *testing.T) {
	f := newFixture(t)
	f.usual()
	f.folder("secret in", domain.RoleDownload, true)
	secret := f.folder("secret films", domain.RoleMovies, true)
	f.put("secret films/Glasshouse (2015)/Glasshouse.2015.720p.mkv", "720 100 h264", 20_000)
	f.put("secret in/The.Cartographer.2011.mkv", "1080 100 h264", 30_000)
	f.scan()
	f.house() // visible, but the title only exists where others may not look
	f.put("in/Deep.Ice.2016.mkv", "1080 100 h264", 30_000)
	f.safety(config.SafetySettings{WhatIf: true})
	f.ready()
	all := func(actor domain.Actor) (out []string) {
		for _, show := range Views {
			out = append(out, f.sees(actor, show)...)
		}
		return out
	}
	if got := all(f.admin); len(got) != 3 {
		t.Fatal(got)
	}
	program := domain.AgentActor(must(f.st.UserByID(t.Context(), f.admin.UserID)), domain.Token{ID: 1, Name: "p", Role: domain.Role{Builtin: domain.BuiltinAdmin}})
	for _, who := range []domain.Actor{f.sorter, f.deleter, f.watcher, program} {
		if got := all(who); !slices.Equal(got, []string{"Deep.Ice.2016.mkv", house}) {
			t.Fatalf("%s sees %v", who.Label, got)
		}
		c, err := f.Comparison(t.Context(), who, "", 1)
		if err != nil || c.Total != 6 {
			t.Fatalf("%s compares %+v %v", who.Label, c.List, err)
		}
		// That a hidden folder has the title as well shows in no way.
		if d, err := f.Detail(t.Context(), who, f.entry(house).ID); err != nil || d.State != StateCertain || len(d.Main().Clashes) != 0 {
			t.Errorf("%s: %s %+v %v", who.Label, d.State, d.Main(), err)
		}
		for _, name := range []string{"The.Cartographer.2011.mkv"} {
			id := f.entry(name).ID
			if _, err := f.Detail(t.Context(), who, id); !errors.Is(err, domain.ErrNotFound) {
				t.Errorf("%s opens %s: %v", who.Label, name, err)
			}
			if who.Can(domain.Sort) {
				for what, err := range map[string]error{"keep": f.Keep(t.Context(), who, id, true), "refresh": f.Refresh(t.Context(), who, id), "rename": f.Rename(t.Context(), who, id, media.MediaMovie, 1)} {
					if !errors.Is(err, domain.ErrNotFound) {
						t.Errorf("%s: %s %s: %v", who.Label, what, name, err)
					}
				}
			}
		}
	}
	d := f.entry("Deep.Ice.2016.mkv")
	if _, err := f.Sort(t.Context(), f.sorter, d.ID, Order{Signature: d.Signature, Folder: secret}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("sorted into a hidden folder: %v", err)
	}
	if v, err := f.Detail(t.Context(), f.sorter, d.ID); err != nil || len(v.Folders) != 2 {
		t.Fatalf("%+v %v", v.Folders, err)
	}
	if c := f.entry(house).Main().Clashes; len(c) != 1 {
		t.Errorf("the administrator does not see that the title is there: %+v", c)
	}
	if log := f.logs.String(); strings.Contains(log, "Cartographer") || strings.Contains(log, "secret") || strings.Contains(log, "Glasshouse") {
		t.Error(log)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestAPersonDecides(t *testing.T) {
	f := newFixture(t)
	f.usual()
	f.put("in/random name.mkv", "1080 100 h264", 30_000)
	f.put("in/Neon.Harbour.Special.mkv", "1080 50 h264", 30_000)
	f.ready()
	ctx := t.Context()
	d := f.entry("random name.mkv")
	if d.State != StateReview || d.Main().Known() {
		t.Fatalf("%s %+v", d.State, d.Main())
	}
	if err := f.Rename(ctx, f.watcher, d.ID, media.MediaMovie, 4); !errors.Is(err, domain.ErrForbidden) {
		t.Fatal(err)
	}
	if err := f.Rename(ctx, f.sorter, d.ID, media.MediaMovie, 4); err != nil {
		t.Fatal(err)
	}
	// Signs a drive does not like are replaced, the name of the file stays.
	if d = f.entry("random name.mkv"); d.State != StateCertain || d.Main().Target != "films/Who - Is It (2004)/random name.mkv" {
		t.Fatalf("%s %s %+v", d.State, d.IntakeItem.Reason, d.Main())
	}
	for name, o := range map[string]Order{
		"another state": {Signature: "old"}, "upwards": {Dir: "../x"}, "a path": {Dir: "a/b"}, "a hidden directory": {Dir: ".mm-x"}, "an unknown folder": {Folder: 999},
		"an unknown file": {Files: map[string]FileChoice{"none": {Action: ActionMove}}}, "an unknown action": {Files: map[string]FileChoice{"": {Action: "burn"}}},
	} {
		if _, err := f.sort(f.deleter, d.Name, o); !errors.Is(err, ErrInvalid) && !errors.Is(err, ErrChanged) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if out := f.must(f.sorter, d.Name, Order{Dir: "My own name"}); !out.Started || !f.has("films/My own name/random name.mkv") {
		t.Fatal(f.tree())
	}
	// A decision of a person counts as such in the inventory.
	of, err := f.files.OfTitle(ctx, f.admin, media.MediaMovie, 4)
	if err != nil || len(of.Rows) != 1 || of.Rows[0].Match != domain.FileManual {
		t.Fatalf("%+v %v", of.Rows, err)
	}

	d = f.entry("Neon.Harbour.Special.mkv")
	if err := f.Rename(ctx, f.sorter, d.ID, media.MediaSeries, 11); err != nil {
		t.Fatal(err)
	}
	if _, err := f.sort(f.sorter, d.Name, Order{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("sorted without the number of an episode: %v", err)
	}
	f.must(f.sorter, d.Name, Order{Files: map[string]FileChoice{"": {Number: true, Season: 0, Episodes: []int{3}, Action: ActionMove}}})
	if !f.has("shows/Neon Harbour (2015)/Season 00/Neon.Harbour.Special.mkv") {
		t.Fatal(f.tree())
	}

	// What is to stay is not asked about again, until something changes.
	f.put("in/keep me.mkv", "1080 100 h264", 30_000)
	f.ready()
	d = f.entry("keep me.mkv")
	if err := f.Keep(ctx, f.sorter, d.ID, true); err != nil {
		t.Fatal(err)
	}
	f.look(24 * time.Hour)
	if got := f.sees(f.sorter, ShowKept); len(got) != 1 {
		t.Fatal(got)
	}
	out := f.must(f.deleter, "keep me.mkv", Order{Files: map[string]FileChoice{"": {Action: ActionDelete}}})
	if out.Started || !f.has("in/keep me.mkv") {
		t.Fatal("deleted without confirmation")
	}
	if p := f.confirm(f.deleter, out.Plan.ID); p.State != domain.PlanDone || f.has("in/keep me.mkv") {
		t.Fatalf("%+v", p)
	}
}

// A problem with TMDB, the drive or another program never leads to a decision.
func TestTroubleIsWaitedFor(t *testing.T) {
	f := newFixture(t)
	f.usual()
	f.settings(func(v *Settings) { v.Auto = true })
	f.house()
	f.tmdb.down = true
	f.ready()
	if d := f.entry(house); d.State != StateWaiting || d.IntakeItem.Reason != WaitLookup {
		t.Fatalf("%s %s", d.State, d.IntakeItem.Reason)
	}
	// The folder disappears together with everything in it.
	if err := os.Rename(filepath.Join(f.root, "in"), filepath.Join(f.root, "away")); err != nil {
		t.Fatal(err)
	}
	f.look(time.Minute)
	if got := f.sees(f.admin, ShowGone); len(got) != 0 {
		t.Fatal(got)
	}
	l, err := f.List(t.Context(), f.watcher, "", 1, 0)
	if err != nil || l.Problems["in"] != domain.ProblemMissing {
		t.Fatalf("%+v %v", l.Problems, err)
	}
	if err := os.Rename(filepath.Join(f.root, "away"), filepath.Join(f.root, "in")); err != nil {
		t.Fatal(err)
	}
	f.tmdb.down = false
	f.look(time.Minute)
	if !f.has(housePlace + house + ".mkv") {
		t.Fatal(f.tree())
	}
	// Another program takes an entry away while a person looks at it.
	f.put("in/Deep.Ice.2016.mkv", "1080 100 h264", 30_000)
	f.settings(func(v *Settings) { v.Auto = false })
	f.ready()
	d := f.entry("Deep.Ice.2016.mkv")
	if err := os.Rename(filepath.Join(f.root, "in/Deep.Ice.2016.mkv"), filepath.Join(f.root, "films/x.mkv")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Sort(t.Context(), f.sorter, d.ID, Order{Signature: d.Signature}); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
}

func TestMediaServersReadAgainAfterSorting(t *testing.T) {
	f := newFixture(t)
	f.usual()
	f.house()
	f.ready()
	f.must(f.sorter, house, Order{})
	waiting := func() int {
		t.Helper()
		list, err := f.st.OpenTasks(t.Context(), TaskRescan)
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	if waiting() != 1 || f.rescans != 0 {
		t.Fatalf("%d waiting, %d done", waiting(), f.rescans)
	}
	if err := f.queue.Hurry(t.Context(), TaskRescan); err != nil {
		t.Fatal(err)
	}
	for range 200 {
		if waiting() == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if f.rescans != 1 || f.told != "" {
		t.Fatalf("%d scans, %s\n%s", f.rescans, f.told, f.logs)
	}

	// Once it is known how the server sees the folders, it only looks at what is new.
	src, _ := f.cfg.Get().Source("home")
	seen := media.Snapshot{Items: []media.Item{{ID: "1", Name: "Glasshouse", Type: media.Movie, Path: "/movies/" + strings.TrimPrefix(housePlace, "films/") + house + ".mkv"}}}
	if err := f.st.SaveSourceAttempt(t.Context(), src.ID, src.Fingerprint(), &seen, ""); err != nil {
		t.Fatal(err)
	}
	if err := f.st.SetInventorySetting(t.Context(), settingRescanned, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err) // the clock of this test is ahead
	}
	f.put("in/The.Cartographer.2011.mkv", "1080 100 h264", 30_000)
	f.ready()
	f.must(f.sorter, "The.Cartographer.2011.mkv", Order{})
	if err := f.queue.Hurry(t.Context(), TaskRescan); err != nil {
		t.Fatal(err)
	}
	for range 200 {
		if waiting() == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if want := `{"Updates":[{"Path":"/movies/The Cartographer (2011)/The.Cartographer.2011.mkv","UpdateType":"Created"}]}`; f.rescans != 2 || f.told != want {
		t.Fatalf("%d scans, %s", f.rescans, f.told)
	}
	if list := must(f.st.OpenTasks(t.Context(), TaskReread)); len(list) != 1 {
		t.Fatalf("%d", len(list))
	}
	f.settings(func(v *Settings) { v.Rescan = false })
	f.put("in/Deep.Ice.2016.mkv", "1080 100 h264", 30_000)
	f.ready()
	f.must(f.sorter, "Deep.Ice.2016.mkv", Order{})
	if waiting() != 0 {
		t.Fatal("asked although it is switched off")
	}
}

func TestDirectoryNames(t *testing.T) {
	for title, want := range map[string]string{
		"Glasshouse": "Glasshouse (2015)", "Who: Is It?": "Who - Is It (2015)", "A/B\\C": "A-B-C (2015)", `Say "Hi" <now>|*`: "Say 'Hi' now- (2015)", "Ends with dots...": "Ends with dots (2015)",
		"  spaces \t inside ": "spaces inside (2015)", "CON": "_CON (2015)", "...": "", "../../etc": "-..-etc (2015)", "u\u0308ber": "\u00fcber (2015)", "zero\u200bwidth\x00": "zerowidth (2015)",
	} {
		if got := Directory(title, 2015); got != want {
			t.Errorf("%q: %q, want %q", title, got, want)
		}
	}
	long := Directory(strings.Repeat("ä", 300), 2015)
	if len(long) > 200 || !strings.HasSuffix(long, "ä (2015)") || !validDir(long) {
		t.Error(long)
	}
}

// Everything about hidden folders that a plan of an administrator says stays with
// administrators, and so does what was hidden afterwards.
func TestPlansConcealWhatIsHidden(t *testing.T) {
	f := newFixture(t)
	f.usual()
	secret := f.folder("secret films", domain.RoleMovies, true)
	f.put("secret films/Glasshouse (2015)/Glasshouse.2015.1080p.mkv", "1080 100 h264", 30_000)
	f.put(housePlace+"Glasshouse.2015.720p.mkv", "720 100 h264", 20_000)
	f.put("in/Deep.Ice.2016.mkv", "1080 100 h264", 30_000)
	f.put("in/The.Cartographer.2011.mkv", "1080 100 h264", 30_000)
	f.scan()
	f.ready()
	sees := func(plan string) (bool, int) {
		t.Helper()
		_, err := f.changes.Plan(t.Context(), f.watcher, plan)
		if err != nil && !errors.Is(err, domain.ErrNotFound) {
			t.Fatal(err)
		}
		list, total, listErr := f.changes.Changes(t.Context(), f.watcher, 0, 50)
		if listErr != nil || len(list) != total {
			t.Fatal(len(list), total, listErr)
		}
		return err == nil, total
	}
	// The version that stays is hidden.
	files := must(f.st.Files(t.Context()))
	visible := files[slices.IndexFunc(files, func(x *domain.File) bool { return x.Folder == "films" })]
	p, _, err := f.RemoveVersions(t.Context(), f.admin, []int64{visible.ID})
	if err != nil {
		t.Fatal(err)
	}
	f.confirm(f.admin, p.ID)
	if ok, n := sees(p.ID); ok || n != 0 {
		t.Fatalf("a hidden path is shown: %v, %d changes", ok, n)
	}
	// What goes into a hidden folder leaves no trace.
	f.must(f.admin, "The.Cartographer.2011.mkv", Order{Folder: secret})
	if ok, n := sees(p.ID); ok || n != 0 || slices.Contains(f.sees(f.watcher, ShowDone), "The.Cartographer.2011.mkv") {
		t.Fatalf("%v, %d, %v", ok, n, f.sees(f.watcher, ShowDone))
	}
	// A folder is hidden later.
	out := f.must(f.sorter, "Deep.Ice.2016.mkv", Order{})
	if ok, n := sees(out.Plan.ID); !ok || n != 1 {
		t.Fatalf("a visible change is missing: %v, %d", ok, n)
	}
	folder := must(f.st.Folders(t.Context()))
	films := folder[slices.IndexFunc(folder, func(d domain.Folder) bool { return d.Path == "films" })]
	if err := f.files.UpdateFolder(t.Context(), f.admin, films.ID, films.Role, true); err != nil {
		t.Fatal(err)
	}
	if ok, n := sees(out.Plan.ID); ok || n != 0 {
		t.Fatalf("still shown after the folder was hidden: %v, %d", ok, n)
	}
	if _, n, err := f.changes.Changes(t.Context(), f.admin, 0, 50); err != nil || n != 3 {
		t.Fatalf("the administrator sees %d, %v", n, err)
	}
	if got := f.sees(f.watcher, ShowDone); len(got) != 0 {
		t.Fatalf("an entry that went into a hidden folder is shown: %v", got)
	}
	// What was hidden stays hidden without the folder.
	if err := f.files.RemoveFolder(t.Context(), f.admin, films.ID); err != nil {
		t.Fatal(err)
	}
	if ok, n := sees(out.Plan.ID); ok || n != 0 {
		t.Fatalf("shown again after the folder was removed: %v, %d", ok, n)
	}
}

// Leftovers of something an administrator put into a hidden folder do not tell about it,
// whatever happens to them.
func TestLeftoversStayConcealed(t *testing.T) {
	f := newFixture(t)
	f.usual()
	secret := f.folder("Ältere Filme", domain.RoleMovies, true)
	f.put("in/Deep.Ice.2016/Deep.Ice.2016.mkv", "1080 100 h264", 30_000)
	f.put("in/Deep.Ice.2016/booklet.pdf", "", 500)
	f.safety(config.SafetySettings{WhatIf: true})
	f.ready()
	f.safety(config.SafetySettings{})
	f.ready()
	f.must(f.admin, "Deep.Ice.2016", Order{Folder: secret})
	f.put("in/Deep.Ice.2016/booklet.pdf", "", 700)
	f.ready()
	if err := f.Refresh(t.Context(), f.admin, f.entry("Deep.Ice.2016").ID); err != nil {
		t.Fatal(err)
	}
	hidden := func(when string) {
		t.Helper()
		for _, show := range Views {
			if got := f.sees(f.watcher, show); len(got) != 0 {
				t.Errorf("%s, %s: %v", when, show, got)
			}
		}
		if c := must(f.Comparison(t.Context(), f.watcher, "", 1)); c.Total != 0 {
			t.Errorf("%s: the comparison shows %+v", when, c.List)
		}
	}
	hidden("sorted into a hidden folder")
	item := f.entry("Deep.Ice.2016").IntakeItem
	if v := must(f.sight(t.Context())); v.may(domain.AnyoneActor(), &item) {
		t.Error("a language model would get the names")
	}
	if _, err := f.st.ResetData(t.Context(), store.ResetMedia); err != nil {
		t.Fatal(err)
	}
	f.ready()
	hidden("after a reset")
	if err := f.files.RemoveFolder(t.Context(), f.admin, item.FolderID); err != nil {
		t.Fatal(err)
	}
	hidden("without the download folder")
}

// loading is what an administrator loads for a hidden folder.
type loading struct {
	Downloads
	hidden acquisition.Concealment
}

func (l loading) Concealment(context.Context) (acquisition.Concealment, error) { return l.hidden, nil }

func TestAConcealedDownloadIsConcealedFromTheStart(t *testing.T) {
	f := newFixture(t)
	f.usual()
	f.downloads = loading{f.downloads, acquisition.NewConcealment([]string{"Deep.Ice.2016.1080p-GRP"}, []string{"in/renamed"})}
	for _, name := range []string{"Deep.Ice.2016.1080p-GRP", "Deep Ice 2016 1080p-GRP.1", "renamed", "The.Cartographer.2011"} {
		f.put("in/"+name+"/film.mkv", "1080 100 h264", 30_000)
	}
	f.look(0)
	if got := f.sees(f.watcher, ShowWaiting); !slices.Equal(got, []string{"The.Cartographer.2011"}) {
		t.Fatalf("while it is loading: %v", got)
	}
	f.ready()
	if got := append(f.sees(f.watcher, ShowReview), f.sees(f.watcher, ShowCertain)...); !slices.Equal(got, []string{"The.Cartographer.2011"}) {
		t.Fatalf("afterwards: %v", got)
	}
	f.settings(func(v *Settings) { v.Auto = true })
	f.ready()
	// Nothing of it gets where everybody can see it without an administrator.
	if d := f.entry("Deep.Ice.2016.1080p-GRP"); d.State != StateReview || d.IntakeItem.Reason != WhyHidden {
		t.Errorf("%s %s", d.State, d.IntakeItem.Reason)
	}
	if !f.has("in/Deep.Ice.2016.1080p-GRP/film.mkv") || f.has("in/The.Cartographer.2011/film.mkv") {
		t.Fatal(f.tree())
	}
}

func TestNotesGoWithAHiddenFolder(t *testing.T) {
	f := newFixture(t)
	f.usual()
	id := f.folder("secret films", domain.RoleMovies, true)
	for _, at := range []string{"secret films", "secret films/old", "films"} {
		if err := f.SetNote(t.Context(), f.admin, at, "about "+at); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.files.RemoveFolder(t.Context(), f.admin, id); err != nil {
		t.Fatal(err)
	}
	if got := must(f.st.FolderNotes(t.Context())); len(got) != 1 || got["films"] == "" {
		t.Fatal(got)
	}
}

// An entry that was about to go into a folder that is hidden and then removed does not
// tell about it.
func TestTargetsGoWithTheirFolder(t *testing.T) {
	f := newFixture(t)
	f.usual()
	f.put("in/Deep.Ice.2016.mkv", "1080 100 h264", 30_000)
	f.ready()
	folders := must(f.st.Folders(t.Context()))
	films := folders[slices.IndexFunc(folders, func(d domain.Folder) bool { return d.Path == "films" })]
	if err := f.files.UpdateFolder(t.Context(), f.admin, films.ID, films.Role, true); err != nil {
		t.Fatal(err)
	}
	if err := f.files.RemoveFolder(t.Context(), f.admin, films.ID); err != nil {
		t.Fatal(err)
	}
	f.idle()
	for range 2 {
		items := must(f.st.IntakeItems(t.Context(), 0))
		if raw := string(items[0].Proposal); strings.Contains(raw, "films/") {
			t.Fatal(raw)
		}
		f.ready()
	}
}

// Names come from strangers.
func TestStrangeNamesStopNothing(t *testing.T) {
	f := newFixture(t)
	f.usual()
	f.safety(config.SafetySettings{WhatIf: true})
	odd := "Glasshouse.2015." + strings.Repeat("\u023a", 12) + ".mkv" // longer in lower case
	f.put("in/"+odd, "1080 100 h264", 30_000)
	f.put("in/Glasshouse.1998/Glasshouse.1998.1080p.WEB.x264-GRP.mkv", "1080 100 h264", 31_000)
	f.put("in/Glasshouse.1998/Glasshouse.1998.srt", "", 60)
	f.ready()
	if err := os.MkdirAll(filepath.Join(f.root, "films/Anything"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(f.root, "in", odd), filepath.Join(f.root, "films/Anything", odd)); err != nil {
		t.Fatal(err)
	}
	f.scan()
	f.look(time.Minute)
	c := must(f.Comparison(t.Context(), f.admin, OutcomeOther, 1))
	if c.Total != 1 {
		t.Fatalf("%+v", c)
	}
	f.safety(config.SafetySettings{})
	f.ready()
	f.must(f.sorter, "Glasshouse.1998", Order{Clash: ClashBoth})
	if !f.has("films/Glasshouse (1998)/Glasshouse.1998.srt") {
		t.Fatal(f.tree())
	}
	if err := guard(func() error { panic("a name") }); !errors.Is(err, errPanic) {
		t.Fatal(err)
	}
}

func TestOneEntryDoesNotStopTheOthers(t *testing.T) {
	f := newFixture(t)
	f.usual()
	if err := os.Symlink(filepath.Join(f.root, "shows"), filepath.Join(f.root, "films/Deep Ice (2016)")); err != nil {
		t.Skip(err)
	}
	f.put("in/Deep.Ice.2016.mkv", "1080 100 h264", 30_000)
	f.put("in/The.Cartographer.2011.mkv", "1080 100 h264", 30_000)
	if err := os.MkdirAll(filepath.Join(f.root, "shows/Neon Harbour (2015)"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(f.root, "films"), filepath.Join(f.root, "shows/Neon Harbour (2015)/Season 01")); err != nil {
		t.Fatal(err)
	}
	for n := range 4 {
		f.put(fmt.Sprintf("in/Neon.Harbour.S01E0%d.mkv", n+1), "1080 50 h264", 30_000)
	}
	f.ready()
	if code := f.problem(f.entry("The.Cartographer.2011.mkv").FolderID); code != "" {
		t.Errorf("the download folder counts as faulty: %s", code)
	}
	if d := f.entry("The.Cartographer.2011.mkv"); d.State != StateCertain {
		t.Fatalf("%s %s", d.State, d.IntakeItem.Reason)
	}
	if d := f.entry("Deep.Ice.2016.mkv"); d.State != StateReview || d.IntakeItem.Reason != WhyFolder {
		t.Fatalf("%s %s", d.State, d.IntakeItem.Reason)
	}
}

// A file name can talk a language model into anything.
func TestAnAnswerNeverDeletesAnything(t *testing.T) {
	f := newFixture(t)
	f.usual()
	dir := "in/obscure-thing/"
	f.put(dir+"obscure-thing.mkv", "1080 100 h264", 40_000)
	f.put(dir+"readme.txt", "", 60)
	f.ready()
	item := f.entry("obscure-thing").IntakeItem
	p := proposalOf(&item)
	p.AI = &Answer{At: f.now(), Kind: media.MediaMovie, TMDBID: 2, Title: "Glasshouse", Year: 2015, Confidence: 100}
	item.Proposal = must(json.Marshal(p))
	item.State = StateReview
	if err := f.st.SaveIntake(t.Context(), &item); err != nil {
		t.Fatal(err)
	}
	f.settings(func(v *Settings) { v.Auto, v.AutoDelete, v.Threshold = true, true, 50 })
	if err := f.Refresh(t.Context(), f.admin, item.ID); err != nil {
		t.Fatal(err)
	}
	f.look(11 * time.Minute)
	if !f.has(dir + "readme.txt") {
		t.Fatal(f.tree())
	}
	at, step := housePlace+"obscure-thing.mkv", domain.Step{Kind: domain.StepDelete, Source: dir + "readme.txt", Needs: 0, Rule: "junk", Survivors: []domain.Survivor{{Path: housePlace + "x.mkv"}}}
	if !f.has(at) {
		t.Fatalf("the model was not asked: %v", f.tree())
	}
	f.put("in/x.mkv", "1080 100 h264", 40_000)
	move := domain.Step{Kind: domain.StepMove, Source: "in/x.mkv", Target: housePlace + "x.mkv", Needs: -1, Note: domain.StepNote{Guessed: true}}
	if _, _, err := f.changes.Propose(t.Context(), domain.SystemActor(), domain.PlanSort, "", []domain.Step{move, step}); !errors.Is(err, fileops.ErrPlan) {
		t.Fatalf("a deletion after a guess: %v", err)
	}
}

// Consent belongs to one service.
func TestConsentIsNotRenewedByAccident(t *testing.T) {
	f := newFixture(t)
	v := must(f.Settings(t.Context()))
	v.UseAI, v.AIService = true, "another service"
	if err := f.save(t.Context(), v); err != nil {
		t.Fatal(err)
	}
	f.imports["i"] = takeover{by: f.admin.Key(), at: f.now(), Takeover: Takeover{Threshold: 80}}
	if _, err := f.ApplyTakeover(t.Context(), f.admin, "i", TakeoverChoice{Threshold: true}); err != nil {
		t.Fatal(err)
	}
	if v = must(f.Settings(t.Context())); v.Threshold != 80 || v.AIService != "another service" {
		t.Fatalf("%+v", v)
	}
}

// The directory of a category is one entry with the downloads of many.
func TestACategoryIsNoDownload(t *testing.T) {
	f := newFixture(t)
	f.usual()
	f.settings(func(v *Settings) { v.Auto, v.AutoDelete, v.Threshold = true, true, 50 })
	f.put("in/films/Glasshouse.2015.1080p.mkv", "1080 100 h264", 40_000)
	f.put("in/films/My.Novel.2014/chapter one.txt", "", 90)
	f.put("in/films/Some.Backup/data.par2", "", 90)
	f.put("in/both/The.Cartographer.2011/The.Cartographer.2011.mkv", "1080 100 h264", 40_000)
	f.put("in/both/Deep.Ice.2016/Deep.Ice.2016.mkv", "1080 100 h264", 40_000)
	f.put("in/busy/_UNPACK_Glasshouse.1998/Glasshouse.1998.mkv", "1080 100 h264", 40_000)
	f.ready()
	for _, at := range []string{"in/films/My.Novel.2014/chapter one.txt", "in/films/Some.Backup/data.par2", "in/both/The.Cartographer.2011/The.Cartographer.2011.mkv", "in/busy/_UNPACK_Glasshouse.1998/Glasshouse.1998.mkv"} {
		if !f.has(at) {
			t.Errorf("%s is gone: %v", at, f.tree())
		}
	}
	if d := f.entry("both"); d.State != StateReview || d.IntakeItem.Reason != WhySeveral {
		t.Errorf("%s %s", d.State, d.IntakeItem.Reason)
	}
	if d := f.entry("busy"); d.State != StateWaiting || d.IntakeItem.Reason != WaitGrow {
		t.Errorf("%s %s", d.State, d.IntakeItem.Reason)
	}
}

// However low the threshold is, an episode is no sample.
func TestAnEpisodeIsNoSample(t *testing.T) {
	f := newFixture(t)
	f.usual()
	f.settings(func(v *Settings) { v.Auto, v.AutoDelete, v.Threshold = true, true, 50 })
	dir := "in/Neon.Harbour.S01E01-E02/"
	f.put(dir+"Neon.Harbour.S01E01.mkv", "1080 50 h264", 90_000)
	f.put(dir+"Neon.Harbour.S01E02.The.Free.Sample.mkv", "1080 50 h264", 5_000)
	f.ready()
	if !f.has(dir+"Neon.Harbour.S01E02.The.Free.Sample.mkv") && !f.has("shows/Neon Harbour (2015)/Season 01/Neon.Harbour.S01E02.The.Free.Sample.mkv") {
		t.Fatal(f.tree())
	}
}

// Two halves are no versions of each other, and nothing is discarded that the library
// does not have completely.
func TestHalvesAreNoVersions(t *testing.T) {
	f := newFixture(t)
	f.usual()
	f.put(housePlace+"CD1/film.avi", "576 52 h264", 20_000)
	f.put(housePlace+"CD2/film.avi", "576 51 h264", 19_000)
	f.put("shows/Neon Harbour (2015)/Season 01/Neon.Harbour.S01E01.mkv", "1080 50 h264", 20_000)
	for _, dir := range []string{"The Cartographer (2011) CD", "The.Cartographer.2011.DVDRip.CD", "The Cartographer (2011)/CD "} {
		for n := range 2 {
			f.put(fmt.Sprintf("films/%s%d of 2/film.avi", dir, n+1), "576 52 h264", 20_000)
		}
	}
	for n := range 2 {
		f.put(fmt.Sprintf("films/CD%d/Deep.Ice.2016/film.avi", n+1), "576 52 h264", 20_000)
		f.put(fmt.Sprintf("shows/Neon Harbour (2015)/Season 02/Part %d/Neon.Harbour.S02E01.avi", n+1), "576 25 h264", 20_000)
	}
	f.scan()
	files := must(f.st.Files(t.Context()))
	for _, x := range files {
		if !strings.HasSuffix(x.Path, "S01E01.mkv") {
			if _, _, err := f.RemoveVersions(t.Context(), f.deleter, []int64{x.ID}); err == nil {
				t.Errorf("%s can be deleted as a version", x.Path)
			}
		}
	}
	f.put("in/Glasshouse.2015.1080p.mkv", "1080 100 h264", 40_000)
	f.put("in/Neon.Harbour.S01E01E02.mkv", "1080 100 h264", 40_000)
	f.ready()
	for _, name := range []string{"Glasshouse.2015.1080p.mkv", "Neon.Harbour.S01E01E02.mkv"} {
		if _, err := f.sort(f.deleter, name, Order{Clash: ClashDiscard}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Nothing goes because of a file that is broken or too short.
func TestOnlyAWholeFileIsAReason(t *testing.T) {
	f := newFixture(t)
	f.usual()
	f.put(housePlace+"Glasshouse.2015.first.mkv", "1080 52 h264", 20_000)
	f.put(housePlace+"Glasshouse.2015.second.mkv", "1080 51 h264", 20_000)
	f.scan()
	for _, x := range must(f.st.Files(t.Context())) {
		if _, _, err := f.RemoveVersions(t.Context(), f.deleter, []int64{x.ID}); !errors.Is(err, ErrLast) {
			t.Errorf("%s: %v", x.Path, err)
		}
	}
	f.put("in/Glasshouse.2015.1080p.mkv", "1080 100 h264", 40_000)
	f.ready()
	if _, err := f.sort(f.deleter, "Glasshouse.2015.1080p.mkv", Order{Clash: ClashDiscard}); !errors.Is(err, ErrInvalid) {
		t.Errorf("discarded because of a half: %v", err)
	}
}

// A new file only replaces another one if it is complete itself.
func TestOnlyAWholeFileReplaces(t *testing.T) {
	for name, head := range map[string]string{"half": "1080 52 h264", "unreadable": "1080 0 h264", "piece": "1080 10 h264"} {
		f := newFixture(t)
		f.usual()
		f.put(housePlace+"Glasshouse.2015.720p.mkv", "720 100 h264", 20_000)
		f.scan()
		f.put("in/Glasshouse.2015.1080p.mkv", head, 40_000)
		f.ready()
		if _, err := f.sort(f.deleter, "Glasshouse.2015.1080p.mkv", Order{Clash: ClashReplace}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Without a length from TMDB the files are compared with each other.
	long, short := &domain.File{Probe: domain.ProbeOK, Size: 1, Tech: domain.Technical{Duration: 6000}}, &domain.File{Probe: domain.ProbeOK, Size: 1, Tech: domain.Technical{Duration: 3000}}
	if inventory.Instead(short, long) || !inventory.Instead(long, short) {
		t.Error("a shorter file is a reason")
	}
	short.Runtime = 50 // TMDB can be wrong
	if inventory.Instead(short, long) {
		t.Error("half of another file is a reason")
	}
}

// What appears later at the place of something concealed is another matter.
func TestTheSameNameLater(t *testing.T) {
	f := newFixture(t)
	f.usual()
	secret := f.folder("secret", domain.RoleMovies, true)
	f.put("in/Deep.Ice.2016/Deep.Ice.2016.mkv", "1080 100 h264", 30_000)
	f.ready()
	f.must(f.admin, "Deep.Ice.2016", Order{Folder: secret})
	f.put("in/Other.nfo", "", 50)
	f.look(time.Minute)
	f.put("in/Deep.Ice.2016/Deep.Ice.2016.mkv", "1080 100 h264", 31_000)
	f.ready()
	if got := f.sees(f.watcher, ShowCertain); !slices.Equal(got, []string{"Deep.Ice.2016"}) {
		t.Fatal(got)
	}
}

// A drive that is missing for a moment proves nothing.
func TestAMissingDriveUncoversNothing(t *testing.T) {
	f := newFixture(t)
	f.usual()
	secret := f.folder("secret", domain.RoleMovies, true)
	f.put("in/Deep.Ice.2016/Deep.Ice.2016.mkv", "1080 100 h264", 30_000)
	f.put("in/Deep.Ice.2016/booklet.pdf", "", 500)
	f.ready()
	f.must(f.admin, "Deep.Ice.2016", Order{Folder: secret})
	in, away := filepath.Join(f.root, "in"), filepath.Join(f.root, "..", "away")
	if err := errors.Join(os.Rename(in, away), os.Mkdir(in, 0o755)); err != nil {
		t.Fatal(err)
	}
	f.look(time.Minute)
	if err := errors.Join(os.Remove(in), os.Rename(away, in)); err != nil {
		t.Fatal(err)
	}
	f.ready()
	for _, show := range Views {
		if got := f.sees(f.watcher, show); len(got) != 0 {
			t.Errorf("%s: %v", show, got)
		}
	}
}

// Whoever hides the download folder still wants the downloads sorted.
func TestAHiddenDownloadFolderIsSortedAsWell(t *testing.T) {
	f := newFixture(t)
	f.usual()
	f.folder("secret in", domain.RoleDownload, true)
	f.settings(func(v *Settings) { v.Auto = true })
	f.put("secret in/Deep.Ice.2016.mkv", "1080 100 h264", 30_000)
	f.ready()
	if f.has("secret in/Deep.Ice.2016.mkv") {
		t.Fatal(f.tree())
	}
}
