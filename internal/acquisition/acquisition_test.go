package acquisition

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/acquisition/fakes"
	"github.com/daknoblo/MediaManager/internal/ai"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/connectors/tmdb"
	"github.com/daknoblo/MediaManager/internal/disk"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/foundry"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/planning"
	"github.com/daknoblo/MediaManager/internal/probe"
	"github.com/daknoblo/MediaManager/internal/quality"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/store/storetest"
	"github.com/daknoblo/MediaManager/internal/tasks"
	"github.com/daknoblo/MediaManager/internal/titles"
	"github.com/daknoblo/MediaManager/internal/wishes"
)

// catalog are the titles TMDB knows in these tests.
type catalog struct{ titles.API }

func (catalog) Movie(_ context.Context, id int64) (tmdb.Movie, error) {
	m := tmdb.Movie{ID: id, Title: "Glashaus", OriginalTitle: "Glasshouse", OriginalLanguage: "en", ReleaseDate: "2015-03-01", Runtime: 100, IMDbID: "tt0000001"}
	switch id {
	case 1:
	case 2:
		m.Title, m.OriginalTitle, m.IMDbID = "Verborgen", "Concealed", "tt0000002"
	case 3:
		m.Title, m.OriginalTitle, m.ReleaseDate = "Zukunft", "Future", "2999-01-01"
	default:
		if id < 100 || id >= 200 {
			return tmdb.Movie{}, tmdb.ErrNotFound
		}
		m.Title, m.IMDbID = "Reihe "+itoa(id), "tt0000"+itoa(id)
		m.OriginalTitle = m.Title
	}
	return m, nil
}

func (catalog) TV(_ context.Context, id int64) (tmdb.TVShow, error) {
	if id != 1 {
		return tmdb.TVShow{}, tmdb.ErrNotFound
	}
	tv := tmdb.TVShow{ID: id, Name: "Neonhafen", OriginalName: "Neon Harbour", OriginalLanguage: "en", FirstAirDate: "2015-04-01", Status: "Ended",
		Seasons: []tmdb.SeasonSummary{{SeasonNumber: 1, EpisodeCount: 2, AirDate: "2015-04-01"}, {SeasonNumber: 2, EpisodeCount: 2, AirDate: "2016-04-01"}}}
	tv.ExternalIDs.TVDBID = 777
	return tv, nil
}

type fixture struct {
	*Service
	t      *testing.T
	st     *store.Store
	wish   *wishes.Service
	sab    *fakes.SAB
	prow   *fakes.Prowlarr
	logs   *bytes.Buffer
	dir    string
	clock  time.Time
	admin  domain.Actor
	loader domain.Actor // may view and load
	viewer domain.Actor
	wisher domain.Actor
}

func newFixture(t *testing.T, indexers ...*fakes.Indexer) *fixture {
	t.Helper()
	if len(indexers) == 0 {
		indexers = []*fakes.Indexer{{ID: 1, Name: "One", Movie: []string{"q", "imdbId"}, TV: []string{"q", "season", "ep", "tvdbId"}, Releases: []string{"Glasshouse.2015.1080p.WEB.x264-GRP"}}}
	}
	f := &fixture{t: t, sab: fakes.NewSAB(), prow: fakes.NewProwlarr(indexers...), logs: &bytes.Buffer{}, dir: storetest.Dir(t), clock: time.Now()}
	t.Cleanup(f.sab.Close)
	t.Cleanup(f.prow.Close)
	f.start()
	settings := f.cfg.Get()
	settings.TMDB = config.TMDBSettings{APIKey: "fixture", Language: "de-DE", Region: "DE"}
	settings.Downloads.SABnzbd = config.ServiceSettings{URL: f.sab.URL, APIKey: fakes.SABKey}
	settings.Downloads.Prowlarr = config.ServiceSettings{URL: f.prow.URL, APIKey: fakes.ProwlarrKey}
	if err := f.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	return f
}

// start behaves like a new process on the same database.
func (f *fixture) start() {
	t := f.t
	t.Helper()
	if f.st != nil {
		_ = f.st.Close()
	}
	st, err := store.Open(filepath.Join(f.dir, "mediamanager.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg, err := config.LoadStore(f.dir, st)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(f.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	model := titles.New(cfg, st, log).WithAPI(func(config.Settings) titles.API { return catalog{} })
	lib := library.New(cfg, st, model, log)
	queue := tasks.New(st, cfg.Gate(), log)
	language := ai.New(cfg, foundry.Identity{}, log)
	files := inventory.New(cfg, st, disk.New("/data"), probe.New(), model, lib, language, queue, log, nil)
	lib.WithFiles(files)
	plan := planning.New(cfg, st, model, lib, queue, log)
	f.st, f.wish = st, wishes.New(st, plan, lib, log)
	f.Service = New(cfg, st, fileops.New(cfg), model, lib, files, f.wish, queue, log)
	f.now = func() time.Time { return f.clock }
	f.english = func(context.Context, config.Settings, string, int64) (string, error) { return "", nil }

	actor := func(email string, permissions ...domain.Permission) domain.Actor {
		change := domain.UserChange{Role: domain.RoleUser, Modules: permissions}
		if email == "admin@example.com" {
			change.Role = domain.RoleAdmin
		}
		u, err := st.UserByEmail(t.Context(), email)
		if errors.Is(err, domain.ErrNotFound) {
			var id int64
			if id, err = st.CreateUser(t.Context(), email, change); err == nil {
				u, err = st.UserByID(t.Context(), id)
			}
		}
		if err != nil {
			t.Fatal(err)
		}
		return domain.UserActor(u)
	}
	f.admin = actor("admin@example.com")
	f.loader = actor("loader@example.com", domain.LibraryView, domain.Download, domain.WishApprove)
	f.viewer = actor("viewer@example.com", domain.LibraryView)
	f.wisher = actor("wisher@example.com", domain.Wish)
}

func agent(owner domain.Actor, u int64, permissions ...domain.Permission) domain.Actor {
	return domain.AgentActor(domain.User{ID: u, Email: owner.Label, Role: domain.RoleAdmin}, domain.Token{ID: 1, Name: "program", UserID: u, Modules: permissions})
}

// file stores a file as a scan would.
func (f *fixture) file(folder string, role domain.FolderRole, hidden bool, name string, kind string, title int64, gb float64, lines int, languages ...string) int64 {
	f.t.Helper()
	ctx := f.t.Context()
	folders, err := f.st.Folders(ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	i := slices.IndexFunc(folders, func(d domain.Folder) bool { return d.Path == folder })
	d := domain.Folder{Path: folder, Role: role, AdminOnly: hidden}
	if i >= 0 {
		d = folders[i]
	} else if d.ID, err = f.st.AddFolder(ctx, d, func([]domain.Folder) error { return nil }); err != nil {
		f.t.Fatal(err)
	}
	parsed := naming.Parse(role, name)
	size := int64(gb * 1e9)
	if err := f.st.SaveSeen(ctx, d, naming.Version, []store.SeenFile{{Path: name, Size: size, ModTime: 1, Name: &parsed}}); err != nil {
		f.t.Fatal(err)
	}
	open, err := f.st.Unexamined(ctx, d.ID, 99)
	if err != nil {
		f.t.Fatal(err)
	}
	tech := domain.Technical{Height: lines, Width: lines * 16 / 9, Duration: 6000, Codec: "h264", Range: domain.RangeSDR}
	for _, l := range languages {
		tech.Audio = append(tech.Audio, domain.Track{Language: l})
	}
	at := slices.IndexFunc(open, func(u store.Unexamined) bool { return u.Path == name })
	if err := f.st.SaveTechnical(ctx, open[at], domain.ProbeOK, "", 99, tech); err != nil {
		f.t.Fatal(err)
	}
	t, err := f.titles.Details(ctx, kind, title)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.st.AssignFiles(ctx, t, []store.Assignment{{FileID: open[at].ID, Season: max(0, parsed.Season), Episodes: parsed.Episodes}}); err != nil {
		f.t.Fatal(err)
	}
	if err := f.files.Refresh(ctx); err != nil {
		f.t.Fatal(err)
	}
	return open[at].ID
}

// search looks for something and returns the result.
func (f *fixture) search(who domain.Actor, r SearchRequest) Result {
	f.t.Helper()
	id, err := f.StartSearch(f.t.Context(), who, r)
	if err != nil {
		f.t.Fatal(err)
	}
	f.runSearch(id)
	return f.result(who, id)
}

func (f *fixture) runSearch(id int64) {
	f.t.Helper()
	if err := f.searchTask(f.t.Context(), domain.Task{Payload: []byte(`{"id":` + itoa(id) + `}`)}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) result(who domain.Actor, id int64) Result {
	f.t.Helper()
	r, err := f.Result(f.t.Context(), who, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}

func itoa(n int64) string { return strings.TrimPrefix(key("", n), ":") }

var movie = SearchRequest{Kind: media.MediaMovie, TMDBID: 1}

// confirm chooses the first release for a movie.
func (f *fixture) confirm() Download {
	f.t.Helper()
	r := f.search(f.loader, movie)
	if len(r.Offers) == 0 {
		f.t.Fatalf("nothing found: %+v", r)
	}
	receipt, err := f.Confirm(f.t.Context(), f.loader, r.Offers[0].ID, false, false)
	if err != nil || !receipt.Fresh {
		f.t.Fatalf("%+v, %v", receipt, err)
	}
	return f.download(receipt.Download)
}

func (f *fixture) download(id int64) Download {
	f.t.Helper()
	d, err := f.st.Download(f.t.Context(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return d
}

// step runs the task of a download once.
func (f *fixture) step(id int64) Download {
	f.t.Helper()
	_ = f.handoffTask(f.t.Context(), domain.Task{Payload: []byte(`{"id":` + itoa(id) + `}`)})
	return f.download(id)
}

func TestAConfirmedReleaseIsLoadedAndFollowed(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	d := f.confirm()
	if d = f.step(d.ID); d.State != domain.DownloadQueued || d.Job == "" || d.Category != "mediamanager" || d.Loaded {
		t.Fatalf("%+v", d)
	}
	f.sab.Set(func() { f.sab.Queue[0].Left = 250 })
	if err := f.poll(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if d = f.download(d.ID); d.State != domain.DownloadRunning || d.Percent != 75 {
		t.Fatalf("%+v", d)
	}
	view, err := f.Overview(t.Context(), f.viewer, true)
	if err != nil || len(view.Jobs) != 1 || view.Jobs[0].Download == nil || view.Speed != 12<<20 || view.Left != 250<<20 || view.TimeLeft != 10*time.Minute || !view.Health.OK() {
		t.Fatalf("%+v, %v", view, err)
	}
	f.sab.Finish("Extracting", "", "")
	if _ = f.poll(t.Context(), true); f.download(d.ID).State != domain.DownloadProcessing {
		t.Fatalf("%+v", f.download(d.ID))
	}
	f.sab.Set(func() { f.sab.History[0].Status, f.sab.History[0].Storage = "Completed", "/data/loading/Glasshouse" })
	_ = f.poll(t.Context(), true)
	if d = f.download(d.ID); d.State != domain.DownloadDone || d.Storage != "/data/loading/Glasshouse" || d.FinishedAt.IsZero() {
		t.Fatalf("%+v", d)
	}
	// Loading it once more takes a decision of its own.
	r := f.result(f.loader, 1)
	if _, err := f.Confirm(t.Context(), f.loader, r.Offers[0].ID, false, false); !errors.Is(err, ErrLoaded) {
		t.Fatalf("%v", err)
	}
	if again, err := f.Confirm(t.Context(), f.loader, r.Offers[0].ID, true, false); err != nil || !again.Fresh {
		t.Fatalf("%+v, %v", again, err)
	}
}

func TestConfirmingTwiceLoadsOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := f.search(f.loader, movie)
	var wg sync.WaitGroup
	ids := make([]int64, 20)
	for i := range ids {
		wg.Go(func() {
			receipt, err := f.Confirm(t.Context(), f.loader, r.Offers[0].ID, i%2 == 0, false)
			if err != nil {
				t.Error(err)
			}
			ids[i] = receipt.Download
		})
	}
	wg.Wait()
	slices.Sort(ids)
	if len(slices.Compact(ids)) != 1 {
		t.Fatalf("downloads %v", ids)
	}
	for range 5 {
		f.step(ids[0])
	}
	if f.sab.Adds != 1 {
		t.Fatalf("handed over %d times", f.sab.Adds)
	}
}

func TestOnlyOneReleaseOfTheSamePartIsLoaded(t *testing.T) {
	t.Parallel()
	f := newFixture(t, &fakes.Indexer{ID: 1, Name: "One", TV: []string{"tvdbId", "season", "ep"}, Releases: []string{"Neon.Harbour.S01.1080p.WEB.x264-GRP", "Neon.Harbour.S01.720p.WEB.x264-GRP", "Neon.Harbour.S01E02.1080p.WEB.x264-GRP"}})
	season := f.search(f.loader, SearchRequest{Kind: media.MediaSeries, TMDBID: 1, Scope: domain.Scope{Season: 1}})
	episode := f.search(f.loader, SearchRequest{Kind: media.MediaSeries, TMDBID: 1, Scope: domain.Scope{Season: 1, Episode: 2}})
	other := f.search(f.loader, SearchRequest{Kind: media.MediaSeries, TMDBID: 1, Scope: domain.Scope{Season: 2}})
	first, err := f.Confirm(t.Context(), f.loader, season.Offers[0].ID, false, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, hit := range []int64{season.Offers[1].ID, episode.Offers[0].ID} {
		if got, err := f.Confirm(t.Context(), f.loader, hit, true, false); !errors.Is(err, ErrActive) || got.Download != first.Download {
			t.Errorf("%+v, %v", got, err)
		}
	}
	i := slices.IndexFunc(other.Offers, func(o Offer) bool { return strings.Contains(o.Name, "720p") })
	if _, err := f.Confirm(t.Context(), f.loader, other.Offers[i].ID, false, false); err != nil {
		t.Errorf("another season: %v", err)
	}
}

func TestALostAnswerNeverLeadsToASecondDownload(t *testing.T) {
	t.Parallel()
	for _, spaces := range []bool{false, true} {
		f := newFixture(t)
		d := f.confirm()
		f.sab.Fault, f.sab.Spaces = "lost answer", spaces
		if d = f.step(d.ID); d.State != domain.DownloadUnclear {
			t.Fatalf("%+v", d)
		}
		if d = f.step(d.ID); d.State != domain.DownloadQueued || d.Job != "SABnzbd_nzo_1" || f.sab.Adds != 1 {
			t.Fatalf("%+v after %d hand-overs", d, f.sab.Adds)
		}
	}
}

func TestALostAnswerIsAlsoFoundInTheHistory(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	d := f.confirm()
	f.sab.Fault = "lost answer"
	f.step(d.ID)
	f.sab.Finish("Completed", "/data/loading/x", "")
	d = f.step(d.ID)
	_ = f.poll(t.Context(), true)
	if d = f.download(d.ID); d.State != domain.DownloadDone || f.sab.Adds != 1 {
		t.Fatalf("%+v", d)
	}
}

func TestAnOldJobOfTheSameNameIsNotMistakenForTheNewOne(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.sab.History = []*fakes.Job{{ID: "old", Name: "Glasshouse.2015.1080p.WEB.x264-GRP", Category: "*", Status: "Failed"}}
	d := f.confirm()
	f.sab.Fault = "lost request"
	f.step(d.ID)
	if d = f.step(d.ID); d.State != domain.DownloadUnclear || d.Job != "" {
		t.Fatalf("%+v", d)
	}
}

// If SABnzbd really has nothing, only a person can start over, and even then SABnzbd is
// searched first.
func TestAfterALostRequestAPersonDecides(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	d := f.confirm()
	f.sab.Fault = "lost request"
	f.step(d.ID)
	if _, err := f.Retry(t.Context(), f.loader, d.ID); !errors.Is(err, ErrState) {
		t.Fatalf("while it is being looked for: %v", err)
	}
	for range resolveTries + 3 {
		d = f.step(d.ID)
	}
	if _, err := f.Retry(t.Context(), agent(f.admin, f.admin.UserID, domain.Permissions...), d.ID); !errors.Is(err, ErrPerson) {
		t.Fatalf("a program decided: %v", err)
	}
	if d.State != domain.DownloadUnclear || d.Problem != domain.ProblemNotFound || f.sab.Adds != 1 {
		t.Fatalf("%+v after %d hand-overs", d, f.sab.Adds)
	}
	if _, err := f.Retry(t.Context(), f.loader, d.ID); err != nil {
		t.Fatal(err)
	}
	if d = f.step(d.ID); d.State != domain.DownloadQueued || f.sab.Adds != 2 || f.prow.Loads != 1 {
		t.Fatalf("%+v after %d hand-overs and %d files", d, f.sab.Adds, f.prow.Loads)
	}
	if n, _ := f.sab.Jobs(); n != 1 {
		t.Fatalf("%d jobs", n)
	}
}

func TestAJobThatAppearsLateIsAdoptedInsteadOfHandedOverAgain(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	d := f.confirm()
	f.sab.Fault = "lost request"
	for range resolveTries + 3 {
		d = f.step(d.ID)
	}
	f.sab.Set(func() {
		f.sab.Queue = append(f.sab.Queue, &fakes.Job{ID: "late", Name: d.Release, Category: "mediamanager", Status: "Queued", MB: 1, Left: 1})
	})
	if _, err := f.Retry(t.Context(), f.loader, d.ID); err != nil {
		t.Fatal(err)
	}
	if d = f.step(d.ID); d.Job != "late" || f.sab.Adds != 1 {
		t.Fatalf("%+v after %d hand-overs", d, f.sab.Adds)
	}
}

func TestARestartInTheMiddleIsNoSecondHandOver(t *testing.T) {
	t.Parallel()
	for name, arrived := range map[string]bool{"SABnzbd got it": true, "SABnzbd did not get it": false} {
		f := newFixture(t)
		d := f.confirm()
		// The process ends after the state was stored and before the answer was.
		if moved, err := f.st.MoveDownload(t.Context(), d.ID, []domain.DownloadState{domain.DownloadWaiting}, store.DownloadChange{State: domain.DownloadSubmitting, KnownJobs: []string{}, Submitted: true}); err != nil || !moved {
			t.Fatal(moved, err)
		}
		if arrived {
			f.sab.Queue = append(f.sab.Queue, &fakes.Job{ID: "mine", Name: d.Release, Category: "mediamanager", Status: "Queued", MB: 1, Left: 1})
		}
		f.start()
		if err := f.resume(t.Context()); err != nil {
			t.Fatal(err)
		}
		open, err := f.st.OpenTasks(t.Context(), TaskHandoff)
		if err != nil || len(open) != 1 {
			t.Fatalf("%s: tasks %+v, %v", name, open, err)
		}
		d = f.step(d.ID)
		if f.sab.Adds != 0 || (arrived && d.Job != "mine") || (!arrived && d.State != domain.DownloadUnclear) {
			t.Errorf("%s: %+v after %d hand-overs", name, d, f.sab.Adds)
		}
	}
}

func TestStoppingDuringTheHandOverLeavesNoDoubt(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	d := f.confirm()
	ctx, stop := context.WithCancel(t.Context())
	f.sab.Set(func() { f.sab.Fault = "lost answer" })
	stop()
	_ = f.handoffTask(ctx, domain.Task{Payload: []byte(`{"id":` + itoa(d.ID) + `}`)})
	if d = f.download(d.ID); d.State != domain.DownloadWaiting || f.sab.Adds != 0 {
		t.Fatalf("%+v", d)
	}
	if d = f.step(d.ID); f.step(d.ID).State != domain.DownloadQueued || f.sab.Adds != 1 {
		t.Fatalf("%+v", d)
	}
}

func TestAnOutageIsWaitedOut(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	d := f.confirm()
	f.sab.Set(func() { f.sab.Down = true })
	if d = f.step(d.ID); d.State != domain.DownloadWaiting || d.Problem != domain.ProblemOffline || f.prow.Loads != 0 {
		t.Fatalf("%+v, %d files", d, f.prow.Loads)
	}
	f.sab.Set(func() { f.sab.Down = false })
	f.prow.Set(func() { f.prow.Down = true })
	f.clock = f.clock.Add(time.Hour)
	if d = f.step(d.ID); d.State != domain.DownloadWaiting || d.Problem != domain.ProblemOffline {
		t.Fatalf("%+v", d)
	}
	f.prow.Set(func() { f.prow.Down = false })
	if d = f.step(d.ID); d.State != domain.DownloadQueued || f.sab.Adds != 1 || f.prow.Loads != 1 {
		t.Fatalf("%+v", d)
	}
	// A search waits as well instead of failing.
	f.prow.Set(func() { f.prow.Down = true })
	f.clock = f.clock.Add(time.Hour)
	id, err := f.StartSearch(t.Context(), f.loader, SearchRequest{Kind: media.MediaMovie, TMDBID: 1, Again: true})
	if err != nil {
		t.Fatal(err)
	}
	for range 10 {
		if err := f.searchTask(t.Context(), domain.Task{Payload: []byte(`{"id":` + itoa(id) + `}`)}); err == nil {
			t.Fatal("the search ended without an answer")
		}
	}
	if r := f.result(f.loader, id); r.State != domain.SearchWaiting || r.Problem != domain.ProblemOffline || r.Waiting.Problem != domain.ProblemOffline || r.Waiting.At.IsZero() {
		t.Fatalf("%+v", r.Search)
	}
	f.prow.Set(func() { f.prow.Down = false })
	f.runSearch(id)
	if r := f.result(f.loader, id); r.State != domain.SearchDone || len(r.Offers) != 1 {
		t.Fatalf("%+v", r.Search)
	}
}

// The pauses between attempts grow, but nobody waits for the next one once the service
// is back.
func TestEverythingGoesOnAsSoonAsTheServiceIsBack(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if err := f.poll(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	d := f.confirm()
	f.sab.Set(func() { f.sab.Down = true })
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); f.queue.Run(ctx) }()
	var open []domain.Task
	due := func() bool {
		var err error
		if open, err = f.st.OpenTasks(t.Context(), TaskHandoff); err != nil {
			t.Fatal(err)
		}
		return len(open) == 1 && open[0].State == domain.TaskQueued && !open[0].RunAfter.After(time.Now())
	}
	for range 200 {
		if now, _, err := f.Download(t.Context(), f.loader, d.ID); err != nil || (now.Problem == domain.ProblemOffline && !due() && len(open) == 1 && open[0].State == domain.TaskQueued) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	<-done
	if due() || len(open) != 1 {
		t.Fatalf("not waiting: %+v", open)
	}
	_ = f.poll(t.Context(), true)
	if due() {
		t.Fatal("tried again although nothing has changed")
	}
	f.sab.Set(func() { f.sab.Down = false })
	if err := f.poll(t.Context(), true); err != nil || !due() {
		t.Fatalf("still waiting: %+v, %v", open, err)
	}
}

func TestTheLastStateStaysVisibleDuringAnOutage(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.step(f.confirm().ID)
	if err := f.poll(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	at := f.clock
	f.sab.Set(func() { f.sab.Down = true })
	f.clock = f.clock.Add(time.Minute)
	if err := f.poll(t.Context(), true); err == nil {
		t.Fatal("no error")
	}
	v, err := f.Overview(t.Context(), f.viewer, true)
	if err != nil || v.Health.Problem != domain.ProblemOffline || !v.Health.At.Equal(at) || !v.Health.Since.Equal(f.clock) || !v.Health.Next.After(f.clock) || len(v.Jobs) != 1 {
		t.Fatalf("%+v, %v", v.Health, err)
	}
	if _, err := f.Control(t.Context(), f.loader, Command{Action: fileops.Pause, All: true}); !errors.Is(err, ErrOffline) {
		t.Fatalf("%v", err)
	}
}

func TestTheCategoryHasToExistUnderExactlyThisName(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	d := f.confirm()
	f.sab.Set(func() { f.sab.Categories = map[string]string{"*": "", "media": "x"} })
	if d = f.step(d.ID); d.Problem != domain.ProblemCategory || f.sab.Adds != 0 || f.prow.Loads != 0 {
		t.Fatalf("%+v", d)
	}
	f.sab.Set(func() { f.sab.Categories["MediaManager"] = "/data/loading" })
	if d = f.step(d.ID); d.State != domain.DownloadQueued || d.Category != "MediaManager" {
		t.Fatalf("%+v", d)
	}
}

func TestLimitsOfIndexers(t *testing.T) {
	t.Parallel()
	ix := &fakes.Indexer{ID: 1, Name: "One", Movie: []string{"imdbId"}, Releases: []string{"Glasshouse.2015.1080p.WEB.x264-GRP"}, QueryLimit: 100, Queries: 90, GrabLimit: 5, Grabs: 5}
	f := newFixture(t, ix)
	// Background searches leave the last tenth alone and go on later.
	if err := f.searchWish(t.Context(), wishes.Stored{ID: 1, Title: f.title(media.MediaMovie, 1), State: domain.WishApproved}); err != nil {
		t.Fatal(err)
	}
	list, err := f.st.Searches(t.Context(), 1)
	if err != nil || len(list) != 1 {
		t.Fatal(list, err)
	}
	if err := f.searchTask(t.Context(), domain.Task{Payload: []byte(`{"id":` + itoa(list[0].ID) + `}`)}); err == nil || ix.Queries != 90 {
		t.Fatalf("%v after %d requests", err, ix.Queries)
	}
	if q, _ := f.st.Search(t.Context(), list[0].ID); q.State != domain.SearchWaiting || q.Problem != domain.ProblemReserve {
		t.Fatalf("%+v", q)
	}
	// A person may use it.
	r := f.search(f.loader, SearchRequest{Kind: media.MediaMovie, TMDBID: 1, Purpose: domain.PurposeBetter})
	if len(r.Offers) != 1 || ix.Queries != 91 || r.Offers[0].Grabs {
		t.Fatalf("%+v after %d requests", r, ix.Queries)
	}
	// Without a download left, nothing is handed over.
	if _, err := f.Confirm(t.Context(), f.loader, r.Offers[0].ID, false, false); !errors.Is(err, ErrGrabs) {
		t.Fatalf("%v", err)
	}
	f.budget.reset()
	receipt, err := f.Confirm(t.Context(), f.loader, r.Offers[0].ID, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if d := f.step(receipt.Download); d.State != domain.DownloadWaiting || d.Problem != domain.ProblemGrabs || ix.Grabs != 5 || f.sab.Adds != 0 {
		t.Fatalf("%+v", d)
	}
	// Prowlarr counts for everybody, so freed downloads count as well.
	f.prow.Set(func() { ix.Grabs, ix.Queries = 4, 100 })
	f.clock = f.clock.Add(time.Hour)
	if d := f.step(receipt.Download); d.State != domain.DownloadQueued || ix.Grabs != 5 {
		t.Fatalf("%+v", d)
	}
	r = f.search(f.loader, SearchRequest{Kind: media.MediaMovie, TMDBID: 1, Again: true})
	if r.Problem != domain.ProblemQuota || ix.Queries != 100 {
		t.Fatalf("%+v after %d requests", r.Search, ix.Queries)
	}
}

func (f *fixture) title(kind string, id int64) media.Title {
	f.t.Helper()
	t, err := f.titles.Details(f.t.Context(), kind, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return *t
}

func TestSearchesAskByIDFirstAndByNameWhereThatGivesNothing(t *testing.T) {
	t.Parallel()
	knows := &fakes.Indexer{ID: 1, Name: "Knows", Movie: []string{"imdbId"}, Releases: []string{"Glasshouse.2015.1080p.WEB.x264-GRP"}}
	empty := &fakes.Indexer{ID: 2, Name: "Empty", Movie: []string{"tmdbId"}, Named: []string{"Glashaus.2015.German.1080p.WEB.x264-GRP"}}
	names := &fakes.Indexer{ID: 3, Name: "Names", Named: []string{"Glasshouse.2015.720p.WEB.x264-GRP"}}
	f := newFixture(t, knows, empty, names)
	r := f.search(f.loader, movie)
	asked := f.prow.Asked()
	if len(asked) != 2 || asked[0].Get("query") != "{imdbid:tt0000001}{tmdbid:1}" || asked[0].Get("type") != "movie" || !slices.Equal(asked[0]["indexerIds"], []string{"1", "2"}) ||
		asked[1].Get("query") != "Glashaus 2015" || asked[1].Get("type") != "search" || !slices.Equal(asked[1]["indexerIds"], []string{"3", "2"}) {
		t.Fatalf("%v", asked)
	}
	if len(r.Offers) != 3 || r.Fitting != 3 || !r.Offers[0].ByID || r.Report[0].Found != 1 || knows.Queries != 1 || empty.Queries != 2 {
		t.Fatalf("%+v", r)
	}
	// The same question again does not ask anybody.
	if again := f.search(f.loader, movie); again.ID != r.ID || len(f.prow.Asked()) != 2 {
		t.Fatal("asked again")
	}
	f.search(f.loader, SearchRequest{Kind: media.MediaSeries, TMDBID: 1, Scope: domain.Scope{Season: 1, Episode: 2}})
	asked = f.prow.Asked()[2:]
	if asked[0].Get("query") != "Neonhafen S01E02" || asked[1].Get("query") != "Neon Harbour S01E02" {
		t.Fatalf("%v", asked)
	}
}

func TestNothingFoundCanAlsoMeanTrouble(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.prow.Broken = true
	if r := f.search(f.loader, movie); r.Problem != domain.ProblemUnsure || len(r.Offers) != 0 {
		t.Fatalf("%+v", r.Search)
	}
	f.clock = f.clock.Add(time.Minute)
	if r := f.search(f.loader, movie); r.Problem != domain.ProblemNoIndexer {
		t.Fatalf("%+v", r.Search)
	}
}

func TestSmallerAndBetterCompareWithWhatIsThere(t *testing.T) {
	t.Parallel()
	f := newFixture(t, &fakes.Indexer{ID: 1, Name: "One", Movie: []string{"imdbId"}, Releases: []string{"Glasshouse.2015.German.DL.1080p.WEB.x265-GRP", "Glasshouse.2015.German.DL.2160p.WEB.x265-GRP"}, Size: 6e9})
	id := f.file("movies", domain.RoleMovies, false, "Glasshouse (2015).mkv", media.MediaMovie, 1, 12, 1080, "de", "en")
	smaller := f.search(f.loader, SearchRequest{Kind: media.MediaMovie, TMDBID: 1, Purpose: domain.PurposeSmaller, File: id})
	if smaller.Fitting != 2 || len(smaller.Have) != 1 || smaller.Offers[0].Saved != 6e9 {
		t.Fatalf("%+v", smaller)
	}
	better := f.search(f.loader, movie)
	if better.Purpose != domain.PurposeBetter || better.Fitting != 1 || !strings.Contains(better.Offers[0].Name, "2160p") || better.Offers[0].For[0].Code != quality.MoreHeight {
		t.Fatalf("%+v", better.Offers)
	}
}

func TestSABnzbdIsReadAgainAfterEveryChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	d := f.step(f.confirm().ID)
	job := []string{d.Job}
	for _, c := range []Command{
		{Action: fileops.Pause, Jobs: job}, {Action: fileops.Resume, Downloads: []int64{d.ID}}, {Action: fileops.Priority, Jobs: job, Priority: "high"},
		{Action: fileops.Pause, All: true}, {Action: fileops.Resume, All: true}, {Action: fileops.Priority, All: true, Priority: "low"},
	} {
		if out, err := f.Control(t.Context(), f.loader, c); err != nil || out.Changed != 1 {
			t.Errorf("%+v: %+v, %v", c, out, err)
		}
	}
	if q := f.sab.Queue[0]; q.Priority != "Low" || q.Status != "Downloading" {
		t.Fatalf("%+v", q)
	}
	f.sab.Deaf = true
	for _, c := range []Command{{Action: fileops.Pause, Jobs: job}, {Action: fileops.Remove, Jobs: job}, {Action: fileops.Pause, All: true}, {Action: fileops.Priority, Jobs: job, Priority: "force"}} {
		if _, err := f.Control(t.Context(), f.loader, c); !errors.Is(err, ErrUnchanged) {
			t.Errorf("%+v: %v", c, err)
		}
	}
	f.sab.Deaf = false
	if _, err := f.Control(t.Context(), f.loader, Command{Action: fileops.Pause, Jobs: []string{d.Job, "unknown"}}); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("unknown job: %v", err)
	}
	if out, err := f.Control(t.Context(), f.loader, Command{Action: fileops.Remove, Jobs: job}); err != nil || out.Changed != 1 || len(f.sab.Deleted) != 0 {
		t.Fatalf("%+v, %v, deleted %v", out, err, f.sab.Deleted)
	}
	if d = f.download(d.ID); d.State != domain.DownloadCancelled {
		t.Fatalf("%+v", d)
	}
}

func TestAJobSomebodyRemovedElsewhereIsNotLoadedAgain(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	d := f.step(f.confirm().ID)
	f.sab.Set(func() { f.sab.Queue = nil })
	_ = f.poll(t.Context(), true)
	if f.download(d.ID).State != domain.DownloadQueued {
		t.Fatal("one look is not enough")
	}
	f.clock = f.clock.Add(time.Minute)
	_ = f.poll(t.Context(), true)
	if d = f.step(d.ID); d.State != domain.DownloadGone || f.sab.Adds != 1 {
		t.Fatalf("%+v", d)
	}
}

func TestDeletingNeedsAPreviewAndTheRightToDoIt(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	d := f.step(f.confirm().ID)
	f.sab.Set(func() { f.sab.Queue[0].Left = 400 })
	ctx := t.Context()
	if err := f.SetSafety(ctx, f.admin, config.SafetySettings{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.PreviewRemoval(ctx, f.loader, []string{d.Job}, nil); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("without the permission: %v", err)
	}
	plan, err := f.PreviewRemoval(ctx, f.admin, nil, []int64{d.ID})
	if err != nil || len(plan.Items) != 1 || plan.Items[0].Loaded != 600<<20 || plan.Reason != "" || len(f.sab.Queue) != 1 {
		t.Fatalf("%+v, %v", plan, err)
	}
	// A plan belongs to whoever has seen it.
	program := agent(f.admin, f.admin.UserID, domain.LibraryView, domain.Download, domain.Delete)
	if _, _, err := f.ExecuteRemoval(ctx, program, plan.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("plan of somebody else: %v", err)
	}
	// A program needs a setting on top of the permission. Without it there is a preview.
	mine, err := f.PreviewRemoval(ctx, program, []string{d.Job}, nil)
	if err != nil || mine.Reason != fileops.AgentsMayNotDelete {
		t.Fatalf("%+v, %v", mine, err)
	}
	if shown, out, err := f.ExecuteRemoval(ctx, program, mine.ID); err != nil || out.Reason != fileops.AgentsMayNotDelete || len(shown.Items) != 1 || len(f.sab.Queue) != 1 {
		t.Fatalf("%+v, %+v, %v", shown, out, err)
	}
	if err := f.SetSafety(ctx, program, config.SafetySettings{AgentsMayDelete: true}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("a program changed its own limits: %v", err)
	}
	if err := f.SetSafety(ctx, f.admin, config.SafetySettings{AgentsMayDelete: true, WhatIf: true}); err != nil {
		t.Fatal(err)
	}
	for who, id := range map[string]struct {
		actor domain.Actor
		plan  string
	}{"a person": {f.admin, plan.ID}, "a program": {program, mine.ID}} {
		if _, out, err := f.ExecuteRemoval(ctx, id.actor, id.plan); err != nil || out.Reason != fileops.WhatIf || len(f.sab.Queue) != 1 {
			t.Fatalf("%s in preview mode: %+v, %v", who, out, err)
		}
	}
	if err := f.SetSafety(ctx, f.admin, config.SafetySettings{AgentsMayDelete: true}); err != nil {
		t.Fatal(err)
	}
	if _, out, err := f.ExecuteRemoval(ctx, program, mine.ID); err != nil || out.Changed != 1 || !slices.Equal(f.sab.Deleted, []string{d.Job}) {
		t.Fatalf("%+v, %v", out, err)
	}
	if _, _, err := f.ExecuteRemoval(ctx, program, mine.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("used twice: %v", err)
	}
	if _, _, err := f.ExecuteRemoval(ctx, f.admin, plan.ID); !errors.Is(err, ErrState) {
		t.Fatalf("what is gone: %v", err)
	}
}

func TestPreviewModeChangesNothingOutside(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	first := f.step(f.confirm().ID)
	f.prow.Indexers[0].TV, f.prow.Indexers[0].Releases = []string{"tvdbId"}, []string{"Neon.Harbour.S01.1080p.WEB.x264-GRP"}
	r := f.search(f.loader, SearchRequest{Kind: media.MediaSeries, TMDBID: 1, Scope: domain.Scope{Season: 1}})
	waiting, err := f.Confirm(t.Context(), f.loader, r.Offers[0].ID, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.SetSafety(t.Context(), f.admin, config.SafetySettings{WhatIf: true}); err != nil {
		t.Fatal(err)
	}
	if d := f.step(waiting.Download); d.State != domain.DownloadWaiting || d.Problem != domain.ProblemWhatIf || f.sab.Adds != 1 || f.prow.Loads != 1 {
		t.Fatalf("what was confirmed before: %+v", d)
	}
	r = f.search(f.loader, SearchRequest{Kind: media.MediaSeries, TMDBID: 1, Scope: domain.Scope{Season: 2}})
	f.prow.Indexers[0].Releases = []string{"Neon.Harbour.S02.1080p.WEB.x264-GRP"}
	r = f.search(f.loader, SearchRequest{Kind: media.MediaSeries, TMDBID: 1, Scope: domain.Scope{Season: 2}, Again: true})
	if receipt, err := f.Confirm(t.Context(), f.loader, r.Offers[0].ID, false, false); err != nil || receipt.Reason != fileops.WhatIf || receipt.Download != 0 {
		t.Fatalf("%+v, %v", receipt, err)
	}
	for _, c := range []Command{{Action: fileops.Pause, All: true}, {Action: fileops.Remove, Jobs: []string{first.Job}}, {Action: fileops.Priority, Jobs: []string{first.Job}, Priority: "high"}} {
		if out, err := f.Control(t.Context(), f.loader, c); err != nil || out.Reason != fileops.WhatIf {
			t.Errorf("%+v: %+v, %v", c, out, err)
		}
	}
	if q := f.sab.Queue; len(q) != 1 || q[0].Priority != "Normal" || f.sab.Paused {
		t.Fatalf("%+v", q)
	}
	// Settings stay changeable, of course.
	if err := f.SetSafety(t.Context(), f.admin, config.SafetySettings{}); err != nil {
		t.Fatal(err)
	}
	if d := f.step(waiting.Download); d.State != domain.DownloadQueued {
		t.Fatalf("%+v", d)
	}
}

func TestPermissions(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := f.search(f.loader, movie)
	d := f.step(f.confirm().ID)
	ctx := t.Context()
	reader := agent(f.admin, f.admin.UserID, domain.LibraryView)
	for name, who := range map[string]domain.Actor{"viewer": f.viewer, "wisher": f.wisher, "nobody": {}, "program that may only read": reader} {
		for action, err := range map[string]error{
			"search":  second(f.StartSearch(ctx, who, movie)),
			"result":  second(f.Result(ctx, who, r.ID)),
			"confirm": second(f.Confirm(ctx, who, r.Offers[0].ID, false, false)),
			"control": second(f.Control(ctx, who, Command{Action: fileops.Pause, All: true})),
			"retry":   second(f.Retry(ctx, who, d.ID)),
			"preview": second(f.PreviewRemoval(ctx, who, []string{d.Job}, nil)),
			"setup":   f.Configure(ctx, who, Setup{Category: "x"}),
			"safety":  f.SetSafety(ctx, who, config.SafetySettings{}),
		} {
			if !errors.Is(err, domain.ErrForbidden) {
				t.Errorf("%s, %s: %v", name, action, err)
			}
		}
	}
	if _, err := f.Overview(ctx, f.wisher, false); !errors.Is(err, domain.ErrForbidden) {
		t.Errorf("%v", err)
	}
	if _, err := f.Overview(ctx, reader, false); err != nil {
		t.Errorf("%v", err)
	}
}

func second[T any](_ T, err error) error { return err }

func TestWhatIsHiddenStaysHidden(t *testing.T) {
	t.Parallel()
	f := newFixture(t, &fakes.Indexer{ID: 1, Name: "One", Movie: []string{"imdbId"}, Releases: []string{"Concealed.2015.2160p.WEB.x265-GRP"}})
	ctx := t.Context()
	f.file("private", domain.RoleMovies, true, "Concealed (2015).mkv", media.MediaMovie, 2, 12, 1080, "en")
	f.sab.Categories["mine"] = "/data/private/loading"
	r := f.search(f.admin, SearchRequest{Kind: media.MediaMovie, TMDBID: 2})
	if !r.Concealed || r.Purpose != domain.PurposeBetter {
		t.Fatalf("%+v", r.Search)
	}
	receipt, err := f.Confirm(ctx, f.admin, r.Offers[0].ID, false, false)
	if err != nil {
		t.Fatal(err)
	}
	d := f.step(receipt.Download)
	f.sab.Set(func() {
		f.sab.Queue = append(f.sab.Queue, &fakes.Job{ID: "foreign", Name: "Something private", Category: "mine", Status: "Queued", MB: 1, Left: 1}, &fakes.Job{ID: "open", Name: "Something else", Category: "*", Status: "Queued", MB: 1, Left: 1})
		f.sab.History = append(f.sab.History, &fakes.Job{ID: "past", Name: "Private past", Category: "*", Status: "Completed", Storage: "/data/private/x"})
	})
	_ = f.poll(ctx, true)
	program := agent(f.admin, f.admin.UserID, domain.Permissions...)
	for name, who := range map[string]domain.Actor{"another person": f.loader, "a program of the administrator": program} {
		v, err := f.Overview(ctx, who, false)
		if err != nil || len(v.Jobs) != 1 || v.Jobs[0].ID != "open" || len(v.History) != 0 || len(v.Downloads) != 0 || v.Left != 1<<20 {
			t.Errorf("%s: %+v, %v", name, v, err)
		}
		for what, err := range map[string]error{
			"search":   second(f.Result(ctx, who, r.ID)),
			"release":  second(f.Confirm(ctx, who, r.Offers[0].ID, false, false)),
			"job":      second(f.Control(ctx, who, Command{Action: fileops.Pause, Jobs: []string{d.Job}})),
			"foreign":  second(f.Control(ctx, who, Command{Action: fileops.Pause, Jobs: []string{"foreign"}})),
			"download": second(f.Control(ctx, who, Command{Action: fileops.Pause, Downloads: []int64{d.ID}})),
			"cancel":   f.CancelSearch(ctx, who, r.ID),
		} {
			if !errors.Is(err, domain.ErrNotFound) {
				t.Errorf("%s, %s: %v", name, what, err)
			}
		}
		if list, err := f.SearchList(ctx, who, 10); err != nil || len(list) != 0 {
			t.Errorf("%s: searches %+v, %v", name, list, err)
		}
		if out, err := f.Control(ctx, who, Command{Action: fileops.Priority, All: true, Priority: "low"}); err != nil || out.Changed != 1 {
			t.Errorf("%s: whole queue %+v, %v", name, out, err)
		}
	}
	if f.sab.Queue[0].Priority != "Normal" {
		t.Error("a hidden job was changed")
	}
	// Whoever knows nothing about the title may look for it like for any other one.
	open := f.search(f.loader, SearchRequest{Kind: media.MediaMovie, TMDBID: 2})
	if open.Purpose != domain.PurposeMissing || open.Concealed || len(open.Have) != 0 || open.Active != nil {
		t.Fatalf("%+v", open)
	}
	if v, _ := f.Overview(ctx, f.admin, false); len(v.Jobs) != 3 || len(v.History) != 1 {
		t.Errorf("administrator: %+v", v)
	}
	tasks, err := f.queue.Recent(ctx, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range tasks {
		if strings.HasSuffix(task.Type, ".hidden") {
			t.Errorf("task %+v", task)
		}
	}
	if strings.Contains(f.logs.String(), "Concealed") {
		t.Error("the log names the title")
	}
}

func TestAWishLeadsToASearchAndShowsItsProgress(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	// The library has it, but only where the person who wishes cannot see it.
	f.file("private", domain.RoleMovies, true, "Glasshouse (2015).mkv", media.MediaMovie, 1, 12, 2160, "en")
	if err := f.wish.Create(ctx, f.wisher, media.MediaMovie, 1, 0, ""); err != nil {
		t.Fatal(err)
	}
	stage := func() stage {
		t.Helper()
		mine, err := f.wish.Mine(ctx, f.wisher)
		if err != nil || len(mine) != 1 {
			t.Fatal(mine, err)
		}
		stages, err := f.stages(ctx, stored(mine))
		if err != nil {
			t.Fatal(err)
		}
		return stages[mine[0].ID]
	}
	if got := stage(); got.Code != "" {
		t.Fatalf("before the decision: %+v", got)
	}
	if err := f.wish.Decide(ctx, f.admin, 1, true, "", false); err != nil {
		t.Fatal(err)
	}
	if got := stage(); got.Code != StageSearching {
		t.Fatalf("%+v", got)
	}
	list, err := f.st.Searches(ctx, 5)
	if err != nil || len(list) != 1 || list[0].Concealed || list[0].UserID != 0 || list[0].Purpose != domain.PurposeMissing {
		t.Fatalf("%+v, %v", list, err)
	}
	f.runSearch(list[0].ID)
	if got := stage(); got.Code != StageFound {
		t.Fatalf("%+v", got)
	}
	if n, _ := f.sab.Jobs(); n != 0 {
		t.Fatal("something was loaded without a confirmation")
	}
	r := f.result(f.admin, list[0].ID)
	if len(r.Have) != 0 {
		t.Fatal("the comparison names a hidden file")
	}
	receipt, err := f.Confirm(ctx, f.admin, r.Offers[0].ID, false, false)
	if err != nil {
		t.Fatal(err)
	}
	f.step(receipt.Download)
	f.sab.Set(func() { f.sab.Queue[0].Left = 580 })
	_ = f.poll(ctx, true)
	if got := stage(); got.Code != StageLoading || got.Percent != 42 {
		t.Fatalf("%+v", got)
	}
	if v, err := f.Overview(ctx, f.loader, false); err != nil || len(v.Jobs) != 1 {
		t.Fatalf("everybody may know what a wish leads to: %+v, %v", v, err)
	}
	f.sab.Finish("Failed", "", "Repair failed, see https://example.test/?apikey=x and /data/loading/x")
	_ = f.poll(ctx, true)
	if got := stage(); got.Code != StageProblem {
		t.Fatalf("%+v", got)
	}
	if d := f.download(receipt.Download); d.Message != "Repair failed, see and" {
		t.Fatalf("%q", d.Message)
	}
}

func TestWishesAreSearchedAgainUntilSomethingIsFound(t *testing.T) {
	t.Parallel()
	f := newFixture(t, &fakes.Indexer{ID: 1, Name: "One", Movie: []string{"imdbId"}, TV: []string{"tvdbId", "season"}})
	ctx := t.Context()
	for kind, id := range map[string]int64{media.MediaMovie: 3, media.MediaSeries: 1} {
		if err := f.wish.Create(ctx, f.wisher, kind, id, 0, ""); err != nil {
			t.Fatal(err)
		}
	}
	for id := range int64(2) {
		if err := f.wish.Decide(ctx, f.admin, id+1, true, "", false); err != nil {
			t.Fatal(err)
		}
	}
	list, err := f.st.Searches(ctx, 10)
	if err != nil || len(list) != 2 || list[0].Scope.Season+list[1].Scope.Season != 3 {
		t.Fatalf("a series is looked for by season, what is not released not at all: %+v, %v", list, err)
	}
	for _, q := range list {
		f.runSearch(q.ID)
	}
	if err := f.searchWishes(ctx); err != nil {
		t.Fatal(err)
	}
	if list, _ = f.st.Searches(ctx, 10); len(list) != 2 {
		t.Fatal("searched again on the same day")
	}
	f.clock = f.clock.Add(25 * time.Hour)
	if err := f.searchWishes(ctx); err != nil {
		t.Fatal(err)
	}
	if list, _ = f.st.Searches(ctx, 10); len(list) != 4 {
		t.Fatalf("%d searches", len(list))
	}
}

func TestLinksIntoTheOwnNetworkAreNotFollowed(t *testing.T) {
	t.Parallel()
	inside := fakes.NewSAB()
	ix := &fakes.Indexer{ID: 1, Name: "One", Movie: []string{"imdbId"}, Releases: []string{"Glasshouse.2015.1080p.WEB.x264-GRP"}, Redirect: inside.URL + "/api"}
	f := newFixture(t, ix)
	d := f.confirm()
	if d = f.step(d.ID); d.State != domain.DownloadFailed || d.Problem != domain.ProblemPlace || f.sab.Adds != 0 {
		t.Fatalf("%+v", d)
	}
}

func TestAKeyNeverFollowsAnotherAddress(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	in := Setup{SABnzbd: &Connection{URL: "http://elsewhere.example.test"}, Category: "mediamanager"}
	if err := f.Configure(ctx, f.admin, in); !errors.Is(err, ErrKeyNeeded) {
		t.Fatalf("%v", err)
	}
	if err := f.Configure(ctx, f.admin, Setup{Prowlarr: &Connection{URL: "http://elsewhere.example.test"}}); !errors.Is(err, ErrKeyNeeded) {
		t.Fatalf("%v", err)
	}
	if c := f.cfg.Get().Downloads; c.SABnzbd.URL != f.sab.URL || c.Prowlarr.URL != f.prow.URL {
		t.Fatalf("%+v", c)
	}
	in.SABnzbd.APIKey = "new"
	if err := f.Configure(ctx, f.admin, in); err != nil {
		t.Fatal(err)
	}
	for _, address := range []string{"ftp://x", "http://user:pass@x", "x", "http://x?apikey=y"} {
		if err := f.Configure(ctx, f.admin, Setup{SABnzbd: &Connection{URL: address, APIKey: "k"}, Category: "mediamanager"}); !errors.Is(err, ErrInvalid) || strings.Contains(err.Error(), "pass") {
			t.Errorf("%s: %v", address, err)
		}
	}
	for _, category := range []string{"", "*", "default", "a/b", "../x"} {
		if err := f.Configure(ctx, f.admin, Setup{SABnzbd: &Connection{URL: f.sab.URL, APIKey: "k"}, Category: category}); !errors.Is(err, ErrInvalid) {
			t.Errorf("category %q: %v", category, err)
		}
	}
}

func TestSecretsStayOutOfTheLogAndTheDatabase(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	d := f.step(f.confirm().ID)
	f.sab.Set(func() { f.sab.Down = true })
	f.prow.Set(func() { f.prow.Down = true })
	f.clock = f.clock.Add(time.Hour)
	_ = f.poll(t.Context(), true)
	_, _ = f.budgets(t.Context(), 0)
	hits, err := f.st.Hits(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	seen := f.logs.String() + d.Link + hits[0].Link + d.Problem + d.Message
	for _, secret := range []string{fakes.SABKey, fakes.ProwlarrKey, fakes.IndexerKey, "protected-"} {
		if secret == "protected-" {
			if strings.Contains(f.logs.String(), secret) {
				t.Error("the log contains a link")
			}
			continue
		}
		if strings.Contains(seen, secret) {
			t.Errorf("%s is stored or logged", secret)
		}
	}
	if strings.Contains(f.logs.String(), "Glas") {
		t.Error("the log names the title")
	}
}

func TestWhereDownloadsEndUp(t *testing.T) {
	t.Parallel()
	folders := []domain.Folder{{Path: "movies", Role: domain.RoleMovies}}
	for dir, want := range map[string]string{
		"/data/loading": "", "../loading": "", "mediamanager": PlaceShared, "": PlaceShared, "/data/complete/x*": PlaceShared, "/data/movies/new": PlaceLibrary, "/elsewhere": PlaceOutside,
	} {
		f := newFixture(t)
		f.sab.Categories["mediamanager"] = dir
		setup, err := f.ops.Reader().Setup(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if got := place(setup, "mediamanager", "/data", folders); got.Finding != want {
			t.Errorf("%q: %+v, want %q", dir, got, want)
		}
	}
}

// Somebody who may not know that an administrator loads the same gets the same answers as
// if nobody did, and SABnzbd still never has it twice at the same time.
func TestHiddenDownloadsDoNotChangeAnswers(t *testing.T) {
	t.Parallel()
	f := newFixture(t, &fakes.Indexer{ID: 1, Name: "One", Movie: []string{"imdbId"}, Releases: []string{"Concealed.2015.2160p.WEB.x265-GRP"}})
	f.file("private", domain.RoleMovies, true, "Concealed (2015).mkv", media.MediaMovie, 2, 12, 1080, "en")
	hidden := SearchRequest{Kind: media.MediaMovie, TMDBID: 2}
	secret := f.search(f.admin, hidden)
	first, err := f.Confirm(t.Context(), f.admin, secret.Offers[0].ID, false, false)
	if err != nil {
		t.Fatal(err)
	}
	program := agent(f.admin, f.admin.UserID, domain.Permissions...)
	for i, who := range []domain.Actor{f.loader, program} {
		r := f.search(who, SearchRequest{Kind: media.MediaMovie, TMDBID: 2, Again: true})
		if r.Active != nil || r.Offers[0].Download != nil {
			t.Fatalf("%d: the result shows the hidden download", i)
		}
		if i > 0 {
			continue // sees nothing either; what follows is the same
		}
		got, err := f.Confirm(t.Context(), who, r.Offers[0].ID, false, false)
		if err != nil || !got.Fresh || got.Download == first.Download {
			t.Fatalf("%d: %+v, %v", i, got, err)
		}
		if again, err := f.Confirm(t.Context(), who, r.Offers[0].ID, false, false); err != nil || again.Fresh || again.Download != got.Download {
			t.Fatalf("asking twice: %+v, %v", again, err)
		}
		if d := f.step(got.Download); d.State != domain.DownloadWaiting || d.Problem != domain.ProblemBusy || f.sab.Adds != 0 || f.prow.Loads != 0 {
			t.Fatalf("%+v", d)
		}
		f.step(first.Download)
		if err := f.poll(t.Context(), true); err != nil {
			t.Fatal(err)
		}
		if d := f.step(got.Download); d.Problem != domain.ProblemBusy || f.sab.Adds != 1 {
			t.Fatalf("both at the same time: %+v, %d hand-overs", d, f.sab.Adds)
		}
		// Only administrators hear that others come first.
		if d, _, err := f.Download(t.Context(), who, got.Download); err != nil || d.State != domain.DownloadWaiting || d.Problem != "" {
			t.Fatalf("%+v, %v", d, err)
		}
		if totals, err := f.Totals(t.Context(), who); err != nil || totals.Attention != 0 {
			t.Errorf("%+v, %v", totals, err)
		}
		if list, err := f.queue.Recent(t.Context(), 50); err != nil || slices.ContainsFunc(list, func(x domain.Task) bool { return strings.HasPrefix(x.Type, TaskHandoff) }) {
			t.Errorf("the list of tasks shows hand-overs: %+v, %v", list, err)
		}
		// Speed and time must not tell that something else is going on.
		f.sab.Set(func() {
			f.sab.Queue = append(f.sab.Queue, &fakes.Job{ID: "other", Name: "Other", Category: "*", Status: "Queued", MB: 10, Left: 10})
		})
		if err := f.poll(t.Context(), true); err != nil {
			t.Fatal(err)
		}
		if v, err := f.Overview(t.Context(), who, true); err != nil || len(v.Jobs) != 1 || v.Speed != 0 || v.TimeLeft != 0 || v.Jobs[0].TimeLeft != 0 {
			t.Errorf("%+v, %v", v, err)
		}
		if totals, err := f.Totals(t.Context(), who); err != nil || totals.Speed != 0 {
			t.Errorf("%+v, %v", totals, err)
		}
		if v, err := f.Overview(t.Context(), f.admin, true); err != nil || len(v.Jobs) != 2 || v.Speed == 0 {
			t.Errorf("%+v, %v", v, err)
		}
		f.sab.Finish("Completed", "/data/private/x", "")
		if err := f.poll(t.Context(), true); err != nil {
			t.Fatal(err)
		}
		if d := f.step(got.Download); d.State != domain.DownloadQueued || f.sab.Adds != 2 {
			t.Fatalf("does not go on: %+v", d)
		}
	}
}

// What an administrator has asked for in person can end in a hidden folder. A token of the same
// administrator must not learn of it.
func TestATokenDoesNotSeeWhatItsOwnerAskedFor(t *testing.T) {
	t.Parallel()
	f := newFixture(t, &fakes.Indexer{ID: 1, Name: "One", Movie: []string{"imdbId"}, Releases: []string{"Concealed.2015.2160p.WEB.x265-GRP"}})
	r := f.search(f.admin, SearchRequest{Kind: media.MediaMovie, TMDBID: 2})
	if _, err := f.Confirm(t.Context(), f.admin, r.Offers[0].ID, false, false); err != nil {
		t.Fatal(err)
	}
	program := agent(f.admin, f.admin.UserID, domain.Permissions...)
	seen := func(who domain.Actor) int {
		t.Helper()
		list, err := f.SearchList(t.Context(), who, 50)
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	if seen(program) != 1 {
		t.Fatal("it is no secret yet")
	}
	f.file("private", domain.RoleMovies, true, "Concealed (2015).mkv", media.MediaMovie, 2, 12, 1080, "en")
	if seen(program) != 0 || seen(f.admin) != 1 {
		t.Errorf("the token sees %d searches, the administrator %d", seen(program), seen(f.admin))
	}
}

// Searches of others for a title that only exists in hidden folders stay unknown, and the
// answer to the same request does not lead to them.
func TestASearchNobodyMaySeeIsNotHandedOut(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.file("private", domain.RoleMovies, true, "Concealed (2015).mkv", media.MediaMovie, 2, 12, 1080, "en")
	r := SearchRequest{Kind: media.MediaMovie, TMDBID: 2}
	first, err := f.StartSearch(t.Context(), f.loader, r)
	if err != nil {
		t.Fatal(err)
	}
	program := agent(f.admin, f.admin.UserID, domain.LibraryView, domain.Download)
	second, err := f.StartSearch(t.Context(), program, r)
	if err != nil || second == first {
		t.Fatalf("%d after %d, %v", second, first, err)
	}
	if _, err := f.Result(t.Context(), program, second); err != nil {
		t.Fatal(err)
	}
}

func TestJobsOfUnknownPlacesStayWithAdministrators(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.file("private", domain.RoleMovies, true, "Concealed (2015).mkv", media.MediaMovie, 2, 12, 1080, "en")
	f.sab.Set(func() {
		f.sab.Categories["elsewhere"] = "/downloads/private/loading"
		f.sab.Queue = []*fakes.Job{{ID: "a", Name: "New", Category: "added-later", Status: "Queued", MB: 1, Left: 1}, {ID: "b", Name: "Mounted elsewhere", Category: "elsewhere", Status: "Queued", MB: 1, Left: 1}}
	})
	if err := f.poll(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	for who, want := range map[*domain.Actor]int{&f.viewer: 0, &f.admin: 2} {
		if v, err := f.Overview(t.Context(), *who, true); err != nil || len(v.Jobs) != want {
			t.Errorf("%s sees %d jobs, %v", who.Label, len(v.Jobs), err)
		}
	}
}

// The same release of another indexer has the same name in SABnzbd.
func TestAHiddenJobOfTheSameNameIsNotMentioned(t *testing.T) {
	t.Parallel()
	name := []string{"Concealed.2015.2160p.WEB.x265-GRP"}
	f := newFixture(t, &fakes.Indexer{ID: 1, Name: "One", Movie: []string{"imdbId"}, Releases: name}, &fakes.Indexer{ID: 2, Name: "Two", Movie: []string{"imdbId"}, Releases: name})
	f.file("private", domain.RoleMovies, true, "Concealed (2015).mkv", media.MediaMovie, 2, 12, 1080, "en")
	of := func(who domain.Actor, indexer int64) Download {
		t.Helper()
		r := f.search(who, SearchRequest{Kind: media.MediaMovie, TMDBID: 2})
		i := slices.IndexFunc(r.Offers, func(o Offer) bool { return o.IndexerID == indexer })
		got, err := f.Confirm(t.Context(), who, r.Offers[i].ID, false, false)
		if err != nil {
			t.Fatal(err)
		}
		f.step(got.Download)
		d, _, err := f.Download(t.Context(), who, got.Download)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if d := of(f.admin, 1); d.State != domain.DownloadQueued {
		t.Fatalf("%+v", d)
	}
	if d := of(f.loader, 2); d.State != domain.DownloadWaiting || d.Problem != "" || f.sab.Adds != 1 {
		t.Fatalf("%+v", d)
	}
}

// Removing and asking again must not be a way around the decision of a person.
func TestAProgramCannotStartAnUnclearDownloadOver(t *testing.T) {
	t.Parallel()
	name := []string{"Glasshouse.2015.1080p.WEB.x264." + strings.Repeat("long.", 50) + "GRP"} // longer than names of jobs
	f := newFixture(t, &fakes.Indexer{ID: 1, Name: "One", Movie: []string{"imdbId"}, Releases: name}, &fakes.Indexer{ID: 2, Name: "Two", Movie: []string{"imdbId"}, Releases: name})
	program := agent(f.admin, f.admin.UserID, domain.LibraryView, domain.Download)
	if _, err := f.st.AddToken(t.Context(), "hash", domain.Token{Name: "program", UserID: f.admin.UserID, Modules: []domain.Permission{domain.Download}}, 1); err != nil {
		t.Fatal(err)
	}
	r := f.search(program, movie)
	got, err := f.Confirm(t.Context(), program, r.Offers[0].ID, false, false)
	if err != nil {
		t.Fatal(err)
	}
	f.sab.Fault = "lost request"
	if d := f.step(got.Download); d.State != domain.DownloadUnclear {
		t.Fatalf("%+v", d)
	}
	if _, err := f.Control(t.Context(), program, Command{Action: fileops.Remove, Downloads: []int64{got.Download}}); err != nil {
		t.Fatal(err)
	}
	for _, o := range r.Offers {
		if _, err := f.Confirm(t.Context(), program, o.ID, true, false); !errors.Is(err, ErrPerson) {
			t.Fatalf("a program started over with %s: %v", o.Indexer, err)
		}
	}
	if again, err := f.Confirm(t.Context(), f.loader, r.Offers[0].ID, false, false); err != nil || !again.Fresh {
		t.Fatalf("a person cannot: %+v, %v", again, err)
	}
}
