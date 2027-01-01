//go:build unix

package clearing

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/ai"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/disk"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/foundry"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/sorting"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/store/storetest"
	"github.com/daknoblo/MediaManager/internal/tasks"
	"github.com/daknoblo/MediaManager/internal/titles"
)

type noProbe struct{}

func (noProbe) Available() bool { return false }
func (noProbe) Probe(context.Context, *os.File) (domain.Technical, error) {
	return domain.Technical{}, errors.New("not now")
}

// going is what is being loaded and sorted.
type going struct {
	downloads []acquisition.Loaded
	tracks    []sorting.Track
}

func (g *going) Trail(_ context.Context, _ domain.Actor, kind string, id int64) (acquisition.Trail, error) {
	return acquisition.Trail{Downloads: slices.DeleteFunc(slices.Clone(g.downloads), func(d acquisition.Loaded) bool { return d.Title.Kind != kind || d.Title.TMDBID != id })}, nil
}

func (g *going) Tracks(context.Context, domain.Actor) (sorting.Tracks, error) {
	return sorting.Tracks{List: g.tracks}, nil
}

type fixture struct {
	*Service
	t      *testing.T
	st     *store.Store
	cfg    *config.Manager
	queue  *tasks.Queue
	root   string
	going  *going
	admin  domain.Actor
	person domain.Actor // may view and delete
	other  domain.Actor // may view
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(storetest.At(t, dir, "mediamanager.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg, err := config.LoadStore(dir, st)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.UpdateGlobals(func(s *config.Settings) error { s.Safety = config.SafetySettings{}; return nil }); err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, st: st, cfg: cfg, root: t.TempDir(), going: &going{}}
	log := slog.New(slog.DiscardHandler)
	f.queue = tasks.New(st, cfg.Gate(), log)
	model := titles.New(cfg, st, log)
	lib := library.New(cfg, st, model, log)
	d := disk.New(f.root)
	files := inventory.New(cfg, st, d, noProbe{}, model, lib, ai.New(cfg, foundry.Identity{}, log), f.queue, log, func() {})
	lib.WithFiles(files)
	changes := fileops.NewFiles(fileops.New(cfg), st, f.root, f.queue, nil, log).OnFastDrive()
	changes.OnDone(func(ctx context.Context, _ domain.Plan, s domain.Step) {
		if err := files.Changed(ctx, s); err != nil {
			t.Error(err)
		}
	})
	f.Service = New(Parts{Config: cfg, Store: st, Disk: d, Files: files, Library: lib, Changes: changes, Acquisition: f.going, Sorting: f.going, Log: log})
	for _, v := range []struct {
		path   string
		role   domain.FolderRole
		hidden bool
	}{{"movies", domain.RoleMovies, false}, {"series", domain.RoleSeries, false}, {"vault", domain.RoleMovies, true}, {"downloads", domain.RoleDownload, false}} {
		if _, err := st.AddFolder(t.Context(), domain.Folder{Path: v.path, Role: v.role, AdminOnly: v.hidden}, func([]domain.Folder) error { return nil }); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(f.root, v.path), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	user := func(email string, role domain.Role, modules ...domain.Permission) domain.Actor {
		id, err := st.CreateUser(t.Context(), email, domain.UserChange{Role: role, Modules: modules})
		if err != nil {
			t.Fatal(err)
		}
		u, err := st.UserByID(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		return domain.UserActor(u)
	}
	f.admin = user("admin@example.com", domain.RoleAdmin)
	f.person = user("person@example.com", domain.RoleUser, domain.LibraryView, domain.Delete)
	f.other = user("other@example.com", domain.RoleUser, domain.LibraryView)
	return f
}

func (f *fixture) folder(at string) domain.Folder {
	f.t.Helper()
	folders, err := f.st.Folders(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	name, _, _ := strings.Cut(at, "/")
	return folders[slices.IndexFunc(folders, func(v domain.Folder) bool { return v.Path == name })]
}

func (f *fixture) put(names ...string) {
	f.t.Helper()
	for i, name := range names {
		at := filepath.Join(f.root, name)
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			f.t.Fatal(err)
		}
		if err := os.WriteFile(at, []byte(strings.Repeat(name+"\n", 20+i)), 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
}

// scan stores what is there, and that a person has said what the videos are.
func (f *fixture) scan(title media.Title, match domain.FileMatch, names ...string) {
	f.t.Helper()
	ctx := f.t.Context()
	for _, at := range names {
		h := f.folder(at)
		rel := strings.TrimPrefix(at, h.Path+"/")
		info, err := os.Lstat(filepath.Join(f.root, at))
		if err != nil {
			f.t.Fatal(err)
		}
		name := naming.Parse(h.Role, rel)
		if err := f.st.SaveSeen(ctx, h, naming.Version, []store.SeenFile{{Path: rel, Size: info.Size(), ModTime: info.ModTime().UnixNano(), Name: &name}}); err != nil {
			f.t.Fatal(err)
		}
		if err := f.st.ConcludeScan(ctx, h.ID, nil, nil, ""); err != nil {
			f.t.Fatal(err)
		}
		known, err := f.st.KnownFiles(ctx, h.ID)
		if err != nil {
			f.t.Fatal(err)
		}
		switch match {
		case domain.FileManual:
			err = f.st.AssignFiles(ctx, &title, []store.Assignment{{FileID: known[rel].ID, Season: max(0, name.Season), Episodes: name.Episodes}})
		case domain.FileFound:
			err = f.st.AssignFound(ctx, []int64{known[rel].ID}, &title, "")
		}
		if err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f *fixture) there() []string {
	f.t.Helper()
	var out []string
	if err := filepath.WalkDir(f.root, func(p string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			rel, _ := filepath.Rel(f.root, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

// work carries out what was confirmed.
func (f *fixture) work(plan string) domain.Plan {
	f.t.Helper()
	ctx, stop := context.WithCancel(f.t.Context())
	done := make(chan struct{})
	go func() { defer close(done); f.queue.Run(ctx) }()
	defer func() { stop(); <-done }()
	for range 3000 {
		p, err := f.st.Plan(ctx, plan)
		if err != nil {
			f.t.Fatal(err)
		}
		if p.State != domain.PlanConfirmed {
			return p
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.t.Fatal("it never ends")
	return domain.Plan{}
}

func (f *fixture) preview(who domain.Actor, targets ...Target) (domain.Plan, Removal) {
	f.t.Helper()
	p, reason, err := f.Preview(f.t.Context(), who, targets)
	if err != nil || reason != "" {
		f.t.Fatal(reason, err)
	}
	r, err := f.Removal(f.t.Context(), p.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	return p, r
}

func (f *fixture) confirm(who domain.Actor, p domain.Plan, r Removal, hide bool) {
	f.t.Helper()
	if reason, err := f.Confirm(f.t.Context(), who, p.ID, r.Phrase, "Deleted", hide); err != nil || reason != "" {
		f.t.Fatal(reason, err)
	}
}

func gone(p domain.Plan) []string {
	var out []string
	for _, s := range p.Steps {
		if s.Kind == domain.StepDelete {
			out = append(out, s.Source)
		}
	}
	slices.Sort(out)
	return out
}

func whole(t media.Title) Target { return Target{t.Kind, t.TMDBID, media.AllOf} }

var (
	alien   = media.Title{Kind: media.MediaMovie, TMDBID: 348, Name: "Alien", Year: 1979}
	aliens  = media.Title{Kind: media.MediaMovie, TMDBID: 679, Name: "Aliens", Year: 1986}
	ashfall = media.Title{Kind: media.MediaSeries, TMDBID: 406, Name: "Ashfall", Year: 2018}
)

// Without directories for each title only the file and what is named exactly like it goes.
func TestMoviesWithoutDirectories(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ours := []string{"movies/Alien (1979).de.srt", "movies/Alien (1979).mkv", "movies/Alien (1979).nfo", "movies/Alien (1979)-poster.jpg"}
	others := []string{"movies/Alien (1979) 2.srt", "movies/Alien (1979) Notes.txt", "movies/Aliens (1986).mkv", "movies/Aliens (1986).srt", "movies/alien (1979).srt2", "movies/poster.jpg", "movies/Alien.srt", "movies/Unrelated.mkv"}
	f.put(slices.Concat(ours, others)...)
	f.scan(alien, domain.FileManual, "movies/Alien (1979).mkv")
	f.scan(aliens, domain.FileManual, "movies/Aliens (1986).mkv")
	p, r := f.preview(f.person, whole(alien))
	slices.Sort(ours)
	if got := gone(p); !slices.Equal(got, ours) {
		t.Fatalf("%v", got)
	}
	if r.Phrase != "" || len(r.Titles) != 1 || r.Titles[0].Files != 4 || r.Titles[0].Videos != 1 {
		t.Errorf("%+v", r)
	}
	if len(r.Left) != 3 || r.Left[0].Reason != LeftUnknown {
		t.Errorf("%+v", r.Left)
	}
	f.confirm(f.person, p, r, true)
	if p = f.work(p.ID); p.State != domain.PlanDone {
		t.Fatalf("%+v", p)
	}
	slices.Sort(others)
	if got := f.there(); !slices.Equal(got, others) {
		t.Errorf("%v", got)
	}
	if _, _, err := f.Preview(t.Context(), f.person, []Target{whole(alien)}); !errors.Is(err, ErrNothing) {
		t.Error(err)
	}
}

func TestMovieWithDirectory(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	dir := "movies/A-M/Alien (1979)/"
	ours := []string{dir + "Alien (1979).mkv", dir + "Alien (1979).en.srt", dir + "Alien (1979)-trailer.mkv", dir + "poster.jpg", dir + "movie.nfo", dir + "Extras/Making of.mkv"}
	f.put(ours...)
	if err := os.WriteFile(filepath.Join(f.root, ours[0]), make([]byte, 50_000), 0o644); err != nil { // much larger than what comes with it
		t.Fatal(err)
	}
	f.scan(alien, domain.FileManual, ours[0])
	p, r := f.preview(f.person, whole(alien))
	if got := gone(p); len(got) != len(ours) || len(r.Left) != 0 {
		t.Fatalf("%v, %+v", got, r.Left)
	}
	f.confirm(f.person, p, r, false)
	f.work(p.ID)
	if got := f.there(); len(got) != 0 {
		t.Errorf("%v", got)
	}
	// Only the directory of the title goes, not those above it, even if they are empty now.
	for at, want := range map[string]bool{"movies/A-M": true, "movies/A-M/Alien (1979)": false} {
		if _, err := os.Stat(filepath.Join(f.root, at)); (err == nil) != want {
			t.Errorf("%s: %v", at, err)
		}
	}
}

// What nobody knows stays, and so does its directory. Nothing is followed anywhere else.
func TestStrangersInTheDirectoryStay(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	dir := "movies/Alien (1979)/"
	f.put(dir+"Alien (1979).mkv", dir+"poster.jpg", dir+"diary.txt", "elsewhere/precious.mkv")
	if err := errors.Join(os.Symlink(filepath.Join(f.root, "elsewhere"), filepath.Join(f.root, dir+"link")), os.Symlink(filepath.Join(f.root, "elsewhere/precious.mkv"), filepath.Join(f.root, dir+"Alien (1979).srt"))); err != nil {
		t.Fatal(err)
	}
	f.scan(alien, domain.FileManual, dir+"Alien (1979).mkv")
	p, r := f.preview(f.person, whole(alien))
	if got := gone(p); !slices.Equal(got, []string{dir + "Alien (1979).mkv", dir + "poster.jpg"}) {
		t.Fatalf("%v", got)
	}
	left := map[string]bool{}
	for _, l := range r.Left {
		left[strings.TrimPrefix(l.Path, dir)] = true
	}
	if !maps.Equal(left, map[string]bool{"diary.txt": true, "link": true, "Alien (1979).srt": true}) {
		t.Errorf("%v", left)
	}
	f.confirm(f.person, p, r, false)
	f.work(p.ID)
	if got := f.there(); !slices.Equal(got, []string{"elsewhere/precious.mkv", dir + "Alien (1979).srt", dir + "diary.txt", dir + "link"}) {
		t.Errorf("%v", got)
	}
}

// Another movie in the same directory needs what describes it, also one nobody knows.
func TestSharedDirectory(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"Aliens (1986).mkv", "whatever.mkv"} {
		f := newFixture(t)
		dir := "movies/Alien (1979)/"
		f.put(dir+"Alien (1979).mkv", dir+"Alien (1979).srt", dir+"poster.jpg", dir+"Extras/x.mkv", dir+name)
		f.scan(alien, domain.FileManual, dir+"Alien (1979).mkv")
		p, r := f.preview(f.person, whole(alien))
		if got := gone(p); !slices.Equal(got, []string{dir + "Alien (1979).mkv", dir + "Alien (1979).srt"}) {
			t.Fatalf("%v", got)
		}
		if len(r.Left) != 3 {
			t.Errorf("%+v", r.Left)
		}
	}
	// A directory that is not named like the title is not its own.
	f := newFixture(t)
	f.put("movies/Collection/Alien (1979).mkv", "movies/Collection/poster.jpg")
	f.scan(alien, domain.FileManual, "movies/Collection/Alien (1979).mkv")
	p, _ := f.preview(f.person, whole(alien))
	if len(p.Steps) != 1 {
		t.Errorf("%+v", p.Steps)
	}
}

func TestSeriesAndSeasons(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	at := "series/Ashfall (2018)/"
	one := []string{at + "Season 01/Ashfall S01E01.mkv", at + "Season 01/Ashfall S01E02-E03.mkv"}
	two := []string{at + "Season 02/Ashfall S02E01.mkv"}
	both := at + "Season 01/Ashfall S01E04-S02E00.mkv"
	f.put(slices.Concat(one, two, []string{both, at + "Season 01/Ashfall S01E01.srt", at + "Season 01/season.nfo", at + "tvshow.nfo", at + "poster.jpg", "series/Ashfall Falls (2019)/Season 01/Ashfall Falls S01E01.mkv"})...)
	f.scan(ashfall, domain.FileManual, slices.Concat(one, two, []string{both})...)
	season := Target{media.MediaSeries, 406, 1}
	p, r := f.preview(f.person, season)
	want := []string{one[0], at + "Season 01/Ashfall S01E01.srt", one[1]}
	slices.Sort(want)
	if got := gone(p); !slices.Equal(got, want) {
		t.Fatalf("%v", got)
	}
	// The double episode stays, and so does what describes the directory it is in.
	if len(r.Left) != 2 || r.Left[0].Reason != LeftShared || r.Left[1].Reason != LeftOther {
		t.Errorf("%+v", r.Left)
	}
	if err := errors.Join(os.Remove(filepath.Join(f.root, both)), f.st.FileGone(t.Context(), f.folder("series").ID, strings.TrimPrefix(both, "series/"))); err != nil {
		t.Fatal(err)
	}
	p, r = f.preview(f.person, season, season)
	if len(gone(p)) != 4 || len(r.Left) != 0 || r.Phrase != "" {
		t.Fatalf("%v %+v", gone(p), r)
	}
	f.confirm(f.person, p, r, true)
	f.work(p.ID)
	if got := f.there(); !slices.Equal(got, []string{at + "Season 02/Ashfall S02E01.mkv", at + "poster.jpg", at + "tvshow.nfo", "series/Ashfall Falls (2019)/Season 01/Ashfall Falls S01E01.mkv"}) {
		t.Errorf("%v", got)
	}
	// A whole series needs its name.
	p, r = f.preview(f.person, whole(ashfall), Target{media.MediaSeries, 406, 2})
	if r.Phrase != "Ashfall" || len(r.Titles) != 1 {
		t.Fatalf("%+v", r)
	}
	for _, typed := range []string{"", "Ashfal", "Ashfall Falls", "*"} {
		if _, err := f.Confirm(t.Context(), f.person, p.ID, typed, "", false); !errors.Is(err, ErrPhrase) {
			t.Errorf("%q: %v", typed, err)
		}
	}
	if _, err := f.Confirm(t.Context(), f.person, p.ID, " ashfall ", "", false); err != nil {
		t.Error(err)
	}
	f.work(p.ID)
	if got := f.there(); len(got) != 1 {
		t.Errorf("%v", got)
	}
}

// What is not certain stays, and is named.
func TestUncertainFilesStay(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.put("movies/Alien (1979).mkv", "movies/Something.mkv", "movies/Alien (1979)/movie.mkv", "movies/Alien (1979)/movie.srt", "downloads/Alien (1979).mkv", "movies/Alien (1979) b.mkv", "movies/alien (1979) B.mkv")
	f.scan(alien, domain.FileManual, "movies/Alien (1979).mkv")
	// A media server has said so, but nothing in the name does.
	f.scan(alien, domain.FileFound, "movies/Something.mkv", "movies/Alien (1979)/movie.mkv", "downloads/Alien (1979).mkv")
	if insensitive, err := os.Stat(filepath.Join(f.root, "movies/ALIEN (1979).mkv")); insensitive == nil && err != nil {
		f.scan(alien, domain.FileManual, "movies/Alien (1979) b.mkv", "movies/alien (1979) B.mkv")
	}
	p, r := f.preview(f.person, whole(alien))
	if got := gone(p); !slices.Equal(got, []string{"movies/Alien (1979).mkv"}) {
		t.Fatalf("%v", got)
	}
	reasons := map[string]string{}
	for _, l := range r.Left {
		reasons[l.Path] = l.Reason
	}
	if reasons["movies/Something.mkv"] != LeftUnsure || reasons["movies/Alien (1979)/movie.mkv"] != LeftUnsure || reasons["downloads/Alien (1979).mkv"] != LeftDownload {
		t.Errorf("%v", reasons)
	}
	// Somebody corrects the title after the plan was shown.
	h := f.folder("movies")
	known, err := f.st.KnownFiles(t.Context(), h.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.AssignFiles(t.Context(), &aliens, []store.Assignment{{FileID: known["Alien (1979).mkv"].ID}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Confirm(t.Context(), f.person, p.ID, r.Phrase, "", true); !errors.Is(err, ErrChanged) {
		t.Error(err)
	}
	if hidden, err := f.st.HiddenGaps(t.Context()); err != nil || len(hidden) != 0 {
		t.Errorf("hidden although nothing was deleted: %+v %v", hidden, err)
	}
	if len(f.there()) < 6 {
		t.Error("something is gone")
	}
}

func TestChangesBetweenPlanAndConfirmation(t *testing.T) {
	t.Parallel()
	name := "movies/Alien (1979).mkv"
	for what, change := range map[string]func(f *fixture) error{
		"another file": func(f *fixture) error { return os.WriteFile(filepath.Join(f.root, name), []byte("another"), 0o644) },
		"gone":         func(f *fixture) error { return os.Remove(filepath.Join(f.root, name)) },
		"not mounted": func(f *fixture) error {
			return os.Rename(filepath.Join(f.root, "movies"), filepath.Join(f.root, "away"))
		},
		"a link": func(f *fixture) error {
			at := filepath.Join(f.root, name)
			return errors.Join(os.Rename(at, at+".real"), os.Symlink(at+".real", at))
		},
		"a download": func(f *fixture) error {
			f.going.downloads = []acquisition.Loaded{{Download: store.Download{Title: alien, State: domain.DownloadRunning}}}
			return nil
		},
		"being sorted": func(f *fixture) error {
			f.going.tracks = []sorting.Track{{Title: alien, State: sorting.StateWorking}}
			return nil
		},
		"not read": func(f *fixture) error {
			return f.st.ConcludeScan(f.t.Context(), f.folder(name).ID, nil, nil, domain.ProblemPartial)
		},
		"a second subtitle": nil, // changes nothing
	} {
		f := newFixture(t)
		f.put(name)
		f.scan(alien, domain.FileManual, name)
		p, r := f.preview(f.person, whole(alien))
		if change == nil {
			f.put("movies/Alien (1979).srt")
			f.confirm(f.person, p, r, false)
			f.work(p.ID)
			if got := f.there(); !slices.Equal(got, []string{"movies/Alien (1979).srt"}) {
				t.Errorf("%s: what was not shown is gone, %v", what, got)
			}
			continue
		}
		if err := change(f); err != nil {
			t.Fatal(err)
		}
		before := f.there()
		if _, err := f.Confirm(t.Context(), f.person, p.ID, r.Phrase, "", true); err == nil {
			t.Errorf("%s: confirmed", what)
		}
		if p, err := f.st.Plan(t.Context(), p.ID); err != nil || p.State != domain.PlanOpen || !slices.Equal(before, f.there()) {
			t.Errorf("%s: %+v, %v", what, p, err)
		}
	}
}

// Two people click at the same moment, one of them twice.
func TestConfirmedAtTheSameTime(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.put("movies/Alien (1979).mkv", "movies/Aliens (1986).mkv")
	f.scan(alien, domain.FileManual, "movies/Alien (1979).mkv")
	f.scan(aliens, domain.FileManual, "movies/Aliens (1986).mkv")
	p, r := f.preview(f.person, whole(alien))
	q, _ := f.preview(f.admin, whole(alien), whole(aliens))
	var wait sync.WaitGroup
	var mu sync.Mutex
	worked := 0
	for i := range 8 {
		wait.Go(func() {
			who, plan, typed := f.person, p.ID, r.Phrase
			if i%2 == 1 {
				who, plan, typed = f.admin, q.ID, "2"
			}
			if reason, err := f.Confirm(t.Context(), who, plan, typed, "", false); err == nil && reason == "" {
				mu.Lock()
				worked++
				mu.Unlock()
			}
		})
	}
	wait.Wait()
	if worked != 1 {
		t.Errorf("confirmed %d times", worked)
	}
	for _, id := range []string{p.ID, q.ID} {
		if v, err := f.st.Plan(t.Context(), id); err != nil {
			t.Fatal(err)
		} else if v.State == domain.PlanConfirmed {
			f.work(id)
		}
	}
	if got := f.there(); len(got) > 1 {
		t.Errorf("%v", got)
	}
	// Somebody else does not even see an open plan.
	f.put("movies/Alien (1979).mkv")
	f.scan(alien, domain.FileManual, "movies/Alien (1979).mkv")
	p, r = f.preview(f.person, whole(alien))
	for _, who := range []domain.Actor{f.admin, f.other} {
		if _, err := f.Confirm(t.Context(), who, p.ID, r.Phrase, "", false); err == nil {
			t.Error("somebody else confirms it")
		}
	}
}

func TestPermissions(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.put("movies/Alien (1979).mkv", "vault/Alien (1979).mkv", "vault/Aliens (1986).mkv")
	f.scan(alien, domain.FileManual, "movies/Alien (1979).mkv", "vault/Alien (1979).mkv")
	f.scan(aliens, domain.FileManual, "vault/Aliens (1986).mkv")
	u, err := f.st.UserByID(t.Context(), f.admin.UserID)
	if err != nil {
		t.Fatal(err)
	}
	agent := domain.AgentActor(u, domain.Token{ID: 1, Name: "x", UserID: u.ID, Modules: domain.Modules})
	if _, err := f.cfg.UpdateGlobals(func(s *config.Settings) error { s.Safety.AgentsMayDelete = true; return nil }); err != nil {
		t.Fatal(err)
	}
	for name, who := range map[string]domain.Actor{"an agent": agent, "without the module": f.other, "the application": domain.SystemActor()} {
		if _, _, err := f.Preview(t.Context(), who, []Target{whole(alien)}); !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("%s: %v", name, err)
		}
		if err := f.Keep(t.Context(), who, []Target{whole(alien)}, true); !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("%s keeps: %v", name, err)
		}
	}
	if _, err := f.List(t.Context(), agent, Query{}); !errors.Is(err, domain.ErrForbidden) {
		t.Error("an agent reads what its owner has watched")
	}
	// What is hidden is neither deleted nor mentioned.
	p, r := f.preview(f.person, whole(alien))
	if got := gone(p); !slices.Equal(got, []string{"movies/Alien (1979).mkv"}) || len(r.Left) != 0 {
		t.Errorf("%v %+v", got, r.Left)
	}
	_, _, one := f.Preview(t.Context(), f.person, []Target{whole(aliens)})
	_, _, two := f.Preview(t.Context(), f.person, []Target{{media.MediaMovie, 99999, media.AllOf}})
	if !errors.Is(one, ErrNothing) || one.Error() != two.Error() {
		t.Errorf("%v, %v", one, two)
	}
	p, r = f.preview(f.admin, whole(alien), whole(aliens))
	if len(gone(p)) != 3 || r.Phrase != "3" || !p.Concealed || !r.Titles[0].Hidable || r.Titles[1].Hidable {
		t.Errorf("%+v", r)
	}
	// Only shown while the preview mode is on.
	if _, err := f.cfg.UpdateGlobals(func(s *config.Settings) error { s.Safety.WhatIf = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if reason, err := f.Confirm(t.Context(), f.admin, p.ID, "3", "", true); err != nil || reason != fileops.WhatIf {
		t.Errorf("%s %v", reason, err)
	}
	if hidden, _ := f.st.HiddenGaps(t.Context()); len(hidden) != 0 || len(f.there()) != 3 {
		t.Error("something happened in preview mode")
	}
}

func TestLimits(t *testing.T) {
	f := newFixture(t)
	var many []Target
	for i := range MostTitles + 1 {
		many = append(many, Target{media.MediaMovie, int64(i + 1), media.AllOf})
	}
	if _, _, err := f.Preview(t.Context(), f.person, many); !errors.Is(err, ErrTooMany) {
		t.Error(err)
	}
	if _, _, err := f.Preview(t.Context(), f.person, nil); !errors.Is(err, ErrInvalid) {
		t.Error(err)
	}
	for text, want := range map[string]Target{"movie:348": {media.MediaMovie, 348, media.AllOf}, "series:406:0": {media.MediaSeries, 406, 0}, "series:-3": {media.MediaSeries, -3, media.AllOf}} {
		if got, err := ParseTarget(text); err != nil || got != want || got.String() != text {
			t.Errorf("%s: %+v %v", text, got, err)
		}
	}
	for _, text := range []string{"", "movie", "movie:0", "movie:1:2", "series:1:-1", "collection:5", "series:1:2:3", "movie:x", "series:1:"} {
		if got, err := ParseTarget(text); err == nil {
			t.Errorf("%s: %+v", text, got)
		}
	}
}

// After a title is gone nobody looks for it, unless nothing was deleted or somebody wishes for it.
func TestDeletedTitlesAreNoGaps(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.put("movies/Alien (1979).mkv", "movies/Aliens (1986).mkv")
	f.scan(alien, domain.FileManual, "movies/Alien (1979).mkv")
	f.scan(aliens, domain.FileManual, "movies/Aliens (1986).mkv")
	p, r := f.preview(f.person, whole(alien), whole(aliens))
	f.confirm(f.person, p, r, true)
	hidden, err := f.st.HiddenGaps(t.Context())
	if err != nil || len(hidden) != 2 || hidden[0].Reason != "Deleted" || hidden[0].Season != media.AllOf {
		t.Fatalf("%+v %v", hidden, err)
	}
	// In the last moment one of them is another file: nothing goes, and both count again.
	if err := os.WriteFile(filepath.Join(f.root, "movies/Aliens (1986).mkv"), []byte("another"), 0o644); err != nil {
		t.Fatal(err)
	}
	if p = f.work(p.ID); p.State != domain.PlanFailed || len(f.there()) != 2 {
		t.Errorf("%+v", p)
	}
	if hidden, err = f.st.HiddenGaps(t.Context()); err != nil || len(hidden) != 0 {
		t.Errorf("%+v %v", hidden, err)
	}
}

// Somebody learns that a title is still wanted, but not by whom, why or by how many.
func TestWhatOthersWantStaysTheirs(t *testing.T) {
	t.Parallel()
	ways := map[string]func(f *fixture) error{
		"planned": func(f *fixture) error {
			return f.st.SetUserTitle(f.t.Context(), f.other.UserID, alien, domain.StatusPlanned, nil)
		},
		"watching": func(f *fixture) error {
			return f.st.SetUserTitle(f.t.Context(), f.other.UserID, alien, domain.StatusWatching, nil)
		},
		"favorite": func(f *fixture) error { return f.st.SetRating(f.t.Context(), f.other.UserID, alien, 2) },
		"two people": func(f *fixture) error {
			return errors.Join(f.st.SetUserTitle(f.t.Context(), f.other.UserID, alien, domain.StatusPlanned, nil), f.st.SetUserTitle(f.t.Context(), f.admin.UserID, alien, domain.StatusPlanned, nil))
		},
	}
	var first []string
	for name, want := range ways {
		f := newFixture(t)
		f.put("movies/Alien (1979).mkv")
		f.scan(alien, domain.FileManual, "movies/Alien (1979).mkv")
		if err := f.st.SetRating(t.Context(), f.person.UserID, alien, -1); err != nil {
			t.Fatal(err)
		}
		if l, err := f.List(t.Context(), f.person, Query{}); err != nil || len(l.Rows) != 1 || !slices.Equal(l.Rows[0].Reasons, []string{ReasonBad}) {
			t.Fatalf("%+v %v", l, err)
		}
		if err := want(f); err != nil {
			t.Fatal(err)
		}
		if l, err := f.List(t.Context(), f.person, Query{}); err != nil || len(l.Rows) != 0 {
			t.Errorf("%s is suggested: %+v %v", name, l, err)
		}
		_, r := f.preview(f.person, whole(alien))
		if first == nil {
			first = r.Titles[0].Warnings
		}
		if !slices.Equal(r.Titles[0].Warnings, []string{WarnWanted}) || !slices.Equal(first, r.Titles[0].Warnings) {
			t.Errorf("%s: %v", name, r.Titles[0].Warnings)
		}
	}
}

func TestReasons(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	old := now.AddDate(-2, 0, 0)
	movie, series := Suggestion{Target: Target{Kind: media.MediaMovie}, Since: old}, Suggestion{Target: Target{Kind: media.MediaSeries}, Since: old}
	large := movie
	large.Bytes = largeMovie
	bad := movie
	bad.Rating = 5.4
	recent := movie
	recent.Since = now.AddDate(0, -2, 0)
	for name, c := range map[string]struct {
		v      Suggestion
		view   store.Viewing
		status domain.WatchStatus
		blind  bool
		want   []string
	}{
		"seen long ago":              {movie, store.Viewing{Units: 1, Last: "2026-01-05"}, "", false, []string{ReasonSeen}},
		"seen lately":                {movie, store.Viewing{Units: 1, Last: "2026-11-05"}, "", false, nil},
		"seen on an unknown day":     {movie, store.Viewing{Units: 1}, "", false, nil},
		"never":                      {movie, store.Viewing{}, "", false, []string{ReasonNever}},
		"never, as far as known":     {movie, store.Viewing{}, "", true, nil},
		"never, but new":             {recent, store.Viewing{}, "", false, nil},
		"marked as watched":          {movie, store.Viewing{}, domain.StatusWatched, false, nil},
		"begun":                      {series, store.Viewing{Units: 3, Last: "2026-01-05", Released: 20}, "", false, []string{ReasonAbandoned}},
		"begun, old data":            {series, store.Viewing{Units: 3, Last: "2026-01-05", Released: 20}, "", true, nil},
		"begun, nobody knows of how": {series, store.Viewing{Units: 3, Last: "2026-01-05"}, "", false, nil},
		"begun lately":               {series, store.Viewing{Units: 3, Last: "2026-12-05", Released: 20}, "", false, nil},
		"all of it":                  {series, store.Viewing{Units: 20, Last: "2026-01-05", Released: 20}, "", false, []string{ReasonSeen}},
		"dropped":                    {series, store.Viewing{}, domain.StatusDropped, true, []string{ReasonAbandoned}},
		"large":                      {large, store.Viewing{}, "", true, []string{ReasonLarge}},
		"bad":                        {bad, store.Viewing{}, "", true, []string{ReasonBad}},
	} {
		if got := reasons(c.v, c.view, c.status, c.blind, now); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestListKeepsAndSpares(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.put("movies/Alien (1979).mkv", "movies/Aliens (1986).mkv", "vault/Hidden (2000).mkv")
	hidden := media.Title{Kind: media.MediaMovie, TMDBID: 5, Name: "Hidden", Year: 2000}
	f.scan(alien, domain.FileManual, "movies/Alien (1979).mkv")
	f.scan(aliens, domain.FileManual, "movies/Aliens (1986).mkv")
	f.scan(hidden, domain.FileManual, "vault/Hidden (2000).mkv")
	for _, v := range []media.Title{alien, aliens, hidden} {
		for _, who := range []domain.Actor{f.person, f.admin} {
			if err := f.st.SetRating(t.Context(), who.UserID, v, -1); err != nil {
				t.Fatal(err)
			}
		}
	}
	list := func(who domain.Actor, q Query) []string {
		t.Helper()
		l, err := f.List(t.Context(), who, q)
		if err != nil {
			t.Fatal(err)
		}
		if !l.Blind || !l.Unread {
			t.Error("nobody is linked with a media server")
		}
		var out []string
		sum := int64(0)
		for _, v := range l.Rows {
			out = append(out, v.Name)
			sum += v.Bytes
		}
		if sum != l.Bytes || l.Total != len(out) {
			t.Errorf("%+v", l)
		}
		return out
	}
	by := Query{Sort: SortName}
	if got := list(f.person, by); !slices.Equal(got, []string{"Alien", "Aliens"}) {
		t.Errorf("%v", got)
	}
	if got := list(f.admin, by); !slices.Equal(got, []string{"Alien", "Aliens", "Hidden"}) {
		t.Errorf("%v", got)
	}
	if err := f.Keep(t.Context(), f.person, []Target{whole(hidden)}, true); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("a hidden title: %v", err)
	}
	if err := f.Keep(t.Context(), f.person, []Target{whole(alien)}, true); err != nil {
		t.Fatal(err)
	}
	// For everybody, and it can be taken back.
	if got := list(f.admin, by); !slices.Equal(got, []string{"Aliens", "Hidden"}) {
		t.Errorf("%v", got)
	}
	if got := list(f.admin, Query{Kept: true}); !slices.Equal(got, []string{"Alien"}) {
		t.Errorf("%v", got)
	}
	if _, r := f.preview(f.person, whole(alien)); !slices.Contains(r.Titles[0].Warnings, WarnKept) {
		t.Errorf("%+v", r.Titles)
	}
	if err := f.Keep(t.Context(), f.admin, []Target{whole(alien)}, false); err != nil || len(list(f.admin, by)) != 3 {
		t.Error(err)
	}
	if err := f.Spare(t.Context(), f.person, f.folder("movies").ID, true); !errors.Is(err, domain.ErrForbidden) {
		t.Error(err)
	}
	if err := f.Spare(t.Context(), f.admin, f.folder("movies").ID, true); err != nil || len(list(f.person, by)) != 0 {
		t.Error(err)
	}
}

// What could be something else stays, even if its name or place is that of an extra.
func TestOnlyExtrasGoAlong(t *testing.T) {
	t.Parallel()
	const d, s = "movies/Alien (1979)/", "series/Ashfall (2018)/Season 1/"
	prometheus := media.Title{Kind: media.MediaMovie, TMDBID: 70981, Name: "Prometheus", Year: 2012}
	for name, c := range map[string]struct {
		title  Target
		ours   []string
		stay   []string
		assign string // to another title, by a person
	}{
		"assigned by hand":        {title: whole(alien), ours: []string{d + "Alien (1979).mkv"}, stay: []string{d + "The-Interview.mkv"}, assign: d + "The-Interview.mkv"},
		"assigned in extras":      {title: whole(alien), ours: []string{d + "Alien (1979).mkv"}, stay: []string{d + "Extras/Making of.mkv"}, assign: d + "Extras/Making of.mkv"},
		"assigned as its trailer": {title: whole(alien), ours: []string{d + "Alien (1979).mkv"}, stay: []string{d + "Alien (1979)-trailer.mkv"}, assign: d + "Alien (1979)-trailer.mkv"},
		"a short":                 {title: whole(alien), ours: []string{d + "Alien (1979).mkv"}, stay: []string{d + "Shorts/Prometheus (2012).mkv"}},
		"a movie below":           {title: whole(alien), ours: []string{d + "Alien (1979).mkv"}, stay: []string{d + "Other/Prometheus (2012)/Prometheus (2012).mkv", d + "poster.jpg"}},
		"another episode":         {title: Target{ashfall.Kind, ashfall.TMDBID, 1}, ours: []string{s + "Ashfall S01E01.mkv"}, stay: []string{s + "Ashfall S02E05 The Trailer.mkv"}},
		"an image of a disc":      {title: whole(alien), ours: []string{d + "Alien (1979).mkv"}, stay: []string{d + "Aliens (1986)/Aliens (1986).iso", d + "Aliens (1986)/poster.jpg", d + "Aliens (1986)/movie.nfo", d + "Aliens (1986)/Aliens (1986)-trailer.mkv", d + "poster.jpg"}},
		"a pointer to a movie":    {title: whole(alien), ours: []string{d + "Alien (1979).mkv"}, stay: []string{d + "Aliens (1986).strm", d + "poster.jpg"}},
		"an unusual video":        {title: whole(alien), ours: []string{"movies/Alien (1979).mkv"}, stay: []string{"movies/Alien (1979).rmvb", "movies/Alien (1979).de.srt"}},
		"large in extras":         {title: whole(alien), ours: []string{d + "Alien (1979).mkv"}, stay: []string{d + "Extras/Prometheus.mkv", d + "poster.jpg"}},
		"packed":                  {title: whole(alien), ours: []string{d + "Alien (1979).mkv"}, stay: []string{d + "something.rar", d + "poster.jpg"}},
		"an image beside it":      {title: whole(alien), ours: []string{"movies/Alien (1979).mkv"}, stay: []string{"movies/Alien (1979).iso", "movies/Alien (1979).de.srt"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.put(append(slices.Clone(c.ours), c.stay...)...)
			own := map[int64]media.Title{alien.TMDBID: alien, ashfall.TMDBID: ashfall}[c.title.TMDBID]
			f.scan(own, domain.FileManual, c.ours...)
			if c.assign != "" {
				f.scan(prometheus, domain.FileManual, c.assign)
			}
			there := f.there()
			p, r := f.preview(f.person, c.title)
			if got := gone(p); !slices.Equal(got, c.ours) || len(r.Left) < 1 {
				t.Errorf("%q, %+v", got, r.Left)
			}
			f.confirm(f.person, p, r, false)
			if p = f.work(p.ID); p.State != domain.PlanDone {
				t.Errorf("%+v", p)
			}
			want := slices.DeleteFunc(there, func(v string) bool { return slices.Contains(c.ours, v) })
			if got := f.there(); !slices.Equal(got, want) {
				t.Errorf("%q", got)
			}
		})
	}
}

// A file with episodes of two seasons stays if one of them goes, and goes with the series.
func TestFilesOfTwoSeasons(t *testing.T) {
	t.Parallel()
	const one, both = "series/Ashfall (2018)/Ashfall S01E01.mkv", "series/Ashfall (2018)/Ashfall S01E10S02E01.mkv"
	f := newFixture(t)
	f.put(one, both)
	f.scan(ashfall, domain.FileManual, one, both)
	if p, r := f.preview(f.person, Target{ashfall.Kind, ashfall.TMDBID, 1}); !slices.Equal(gone(p), []string{one}) || len(r.Left) != 1 || r.Left[0].Reason != LeftShared {
		t.Errorf("%q %+v", gone(p), r.Left)
	}
	if p, _ := f.preview(f.person, whole(ashfall)); len(gone(p)) != 2 {
		t.Errorf("%q", gone(p))
	}
}

// Whoever loses the permission deletes nothing more.
func TestPermissionLostInTheMiddle(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	names := []string{"series/Ashfall (2018)/Ashfall S01E01.mkv", "series/Ashfall (2018)/Ashfall S01E02.mkv", "series/Ashfall (2018)/Ashfall S01E03.mkv"}
	f.put(names...)
	f.scan(ashfall, domain.FileManual, names...)
	p, r := f.preview(f.person, whole(ashfall))
	f.confirm(f.person, p, r, false)
	first := true
	f.Changes.OnDone(func(ctx context.Context, _ domain.Plan, _ domain.Step) {
		if first {
			first = false
			if err := f.st.UpdateUser(ctx, f.person.UserID, domain.UserChange{Role: domain.RoleUser, Modules: []domain.Permission{domain.LibraryView}}); err != nil {
				t.Error(err)
			}
		}
	})
	if p = f.work(p.ID); p.State != domain.PlanPartly || len(f.there()) != 2 {
		t.Errorf("%s, %q", p.State, f.there())
	}
}

// What stays can be in a folder only administrators know about.
func TestWhatStaysIsNotForEverybody(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.put("movies/Alien (1979).mkv", "vault/Secret stash/Alien.mkv")
	f.scan(alien, domain.FileManual, "movies/Alien (1979).mkv")
	f.scan(alien, domain.FileFound, "vault/Secret stash/Alien.mkv")
	p, r := f.preview(f.admin, whole(alien))
	if len(r.Left) != 1 {
		t.Fatalf("%+v", r.Left)
	}
	shown := func(who domain.Actor) int {
		t.Helper()
		out, err := f.Shown(t.Context(), who, p)
		if err != nil {
			t.Fatal(err)
		}
		return len(out.Left) + out.More
	}
	if shown(f.admin) != 1 || shown(f.other) != 0 || shown(f.person) != 0 {
		t.Error("paths of a hidden folder")
	}
	// An administrator who is none any more is not shown it either.
	p.UserID = f.person.UserID
	if shown(f.person) != 0 {
		t.Error("paths of a hidden folder in an own plan")
	}
}

// A wish of somebody is not told to others.
func TestWishesOfOthersAreNotNamed(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.put("movies/Alien (1979).mkv")
	f.scan(alien, domain.FileManual, "movies/Alien (1979).mkv")
	if err := f.st.AddWish(t.Context(), f.other.UserID, alien, 0, ""); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		who  domain.Actor
		want []string
	}{{f.person, []string{WarnWanted}}, {f.admin, []string{WarnWanted, WarnOpen}}} {
		if _, r := f.preview(c.who, whole(alien)); !slices.Equal(r.Titles[0].Warnings, c.want) {
			t.Errorf("%v", r.Titles[0].Warnings)
		}
	}
}

// The application can stop between hiding a title and confirming the plan.
func TestHiddenForAPlanThatNeverBegan(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.put("movies/Alien (1979).mkv")
	f.scan(alien, domain.FileManual, "movies/Alien (1979).mkv")
	p, r := f.preview(f.person, whole(alien))
	if _, err := f.hide(t.Context(), f.person.UserID, p.ID, &r, "Deleted"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []int{0, 1} {
		if err := f.Settle(t.Context()); err != nil {
			t.Fatal(err)
		}
		if hidden, err := f.st.HiddenGaps(t.Context()); err != nil || len(hidden) != want {
			t.Errorf("%+v %v", hidden, err)
		}
		// What a person hides from now on has nothing to do with the plan.
		if want == 0 {
			if err := f.st.HideGaps(t.Context(), []store.HiddenGap{gapOf(r.Titles[0])}); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// The same letters can be written in two ways, and a side file often comes from another system.
func TestSideFilesInAnotherNotation(t *testing.T) {
	t.Parallel()
	amelie := media.Title{Kind: media.MediaMovie, TMDBID: 194, Name: "Am\u00e9lie", Year: 2001}
	f := newFixture(t)
	f.put("movies/Am\u00e9lie (2001).mkv", "movies/Ame\u0301lie (2001).de.srt", "movies/Ame\u0301lie (2011).de.srt")
	f.scan(amelie, domain.FileManual, "movies/Am\u00e9lie (2001).mkv")
	p, r := f.preview(f.person, whole(amelie))
	f.confirm(f.person, p, r, false)
	if p = f.work(p.ID); p.State != domain.PlanDone || len(gone(p)) != 2 || len(f.there()) != 1 {
		t.Errorf("%q %q", gone(p), f.there())
	}
}

// A link to another movie is no file of its own, but what describes the directory can belong to it.
func TestPicturesStayWithALink(t *testing.T) {
	t.Parallel()
	const d = "movies/Alien (1979)/"
	f := newFixture(t)
	f.put(d+"Alien (1979).mkv", d+"poster.jpg", "elsewhere/Aliens.mkv")
	if err := os.Symlink(filepath.Join(f.root, "elsewhere/Aliens.mkv"), filepath.Join(f.root, d+"Aliens (1986).mkv")); err != nil {
		t.Fatal(err)
	}
	f.scan(alien, domain.FileManual, d+"Alien (1979).mkv")
	p, r := f.preview(f.person, whole(alien))
	f.confirm(f.person, p, r, false)
	if p = f.work(p.ID); p.State != domain.PlanDone || len(gone(p)) != 1 || len(f.there()) != 3 {
		t.Errorf("%q %q", gone(p), f.there())
	}
}

// The number of TMDB at a directory counts for all files in it, whatever they are.
func TestTheNumberOfADirectoryIsNotEnough(t *testing.T) {
	t.Parallel()
	const d = "movies/Alien [tmdbid-348]/"
	stay := []string{d + "More/Prometheus.mkv", d + "Prometheus.de.srt", d + "Prometheus.mkv", d + "poster.jpg"}
	f := newFixture(t)
	f.put(append([]string{d + "Alien.mkv"}, stay...)...)
	f.scan(alien, domain.FileFound, d+"Alien.mkv", d+"Prometheus.mkv", d+"More/Prometheus.mkv")
	p, r := f.preview(f.person, whole(alien))
	f.confirm(f.person, p, r, false)
	if p = f.work(p.ID); p.State != domain.PlanDone || !slices.Equal(f.there(), stay) {
		t.Errorf("%q %q", gone(p), f.there())
	}
}
