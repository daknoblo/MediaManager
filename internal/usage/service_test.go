package usage

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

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

type fixture struct {
	*Service
	t             *testing.T
	st            *store.Store
	queue         *tasks.Queue
	root          string
	admin, viewer domain.Actor
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	cfg, err := config.Load(storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cfg.Close() })
	st, err := store.Open(storetest.At(t, t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	log := slog.New(slog.DiscardHandler)
	f := &fixture{t: t, st: st, root: t.TempDir(), queue: tasks.New(st, cfg.Gate(), log)}
	model := titles.New(cfg, st, log)
	lib := library.New(cfg, st, model, log)
	d := disk.New(f.root)
	files := inventory.New(cfg, st, d, noProbe{}, model, lib, ai.New(cfg, foundry.Identity{}, log), f.queue, log, func() {})
	lib.WithFiles(files)
	f.Service = New(st, files, fileops.NewFiles(fileops.New(cfg), st, f.root, f.queue, nil, log), d, f.queue, log)
	f.zone = func() *time.Location { return time.UTC }
	f.admin = domain.UserActor(domain.User{ID: 1, Email: "admin@example.com", Role: domain.RoleAdmin})
	f.viewer = domain.UserActor(domain.User{ID: 2, Email: "viewer@example.com", Role: domain.RoleUser, Modules: []domain.Permission{domain.LibraryView}})
	return f
}

// file is a file of a library by name, with its size.
type file struct {
	name string
	size int64
	tech domain.Technical
	id   int64 // movie
}

// folder stores a folder that was read completely.
func (f *fixture) folder(path string, role domain.FolderRole, hidden bool, files ...file) int64 {
	f.t.Helper()
	ctx := f.t.Context()
	v := domain.Folder{Path: path, Role: role, AdminOnly: hidden}
	id, err := f.st.AddFolder(ctx, v, func([]domain.Folder) error { return nil })
	if err != nil {
		f.t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.root, path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if len(files) > 0 {
		// An empty directory looks like a drive that is not mounted.
		if err := os.WriteFile(filepath.Join(f.root, path, "here"), nil, 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
	v.ID = id
	f.have(v, files...)
	return id
}

func (f *fixture) have(v domain.Folder, files ...file) {
	f.t.Helper()
	ctx := f.t.Context()
	var seen []store.SeenFile
	for i, x := range files {
		name := naming.Parse(v.Role, x.name)
		seen = append(seen, store.SeenFile{Path: x.name, Size: x.size, ModTime: int64(i + 1), Name: &name})
	}
	if err := f.st.SaveSeen(ctx, v, naming.Version, seen); err != nil {
		f.t.Fatal(err)
	}
	known, err := f.st.KnownFiles(ctx, v.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, x := range files {
		k := known[x.name]
		if x.tech.Codec != "" {
			if err := f.st.SaveTechnical(ctx, store.Unexamined{ID: k.ID, Path: k.Path, Size: k.Size, ModTime: k.ModTime}, domain.ProbeOK, "", 1, x.tech); err != nil {
				f.t.Fatal(err)
			}
		}
		if x.id > 0 {
			if err := f.st.AssignFound(ctx, []int64{k.ID}, &media.Title{Kind: media.MediaMovie, TMDBID: x.id, Name: fmt.Sprint("Movie ", x.id), Year: 2000}, ""); err != nil {
				f.t.Fatal(err)
			}
		}
	}
	if err := f.st.ConcludeScan(ctx, v.ID, nil, nil, ""); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) points(place string) []store.SizePoint {
	f.t.Helper()
	all, err := f.st.SizePoints(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	return all[place]
}

func (f *fixture) measure() {
	f.t.Helper()
	if err := f.Measure(f.t.Context()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) report(who domain.Actor, q Query) Report {
	f.t.Helper()
	r, err := f.Report(f.t.Context(), who, q)
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}

// deleted writes a deletion into the journal.
func (f *fixture) deleted(path string, size int64) {
	f.t.Helper()
	ctx, at := f.t.Context(), time.Date(2026, 5, 11, 9, 0, 0, 0, time.UTC)
	if err := f.st.AddPlan(ctx, domain.Plan{ID: "p", Kind: domain.PlanVersions, CreatedAt: at, Steps: []domain.Step{{Kind: domain.StepDelete, Source: path, Stamp: domain.Stamp{Size: size}, Needs: -1}}}); err != nil {
		f.t.Fatal(err)
	}
	if err := f.st.EndPlan(ctx, "p", domain.PlanDone, ""); err != nil {
		f.t.Fatal(err)
	}
	p, err := f.st.Plan(ctx, "p")
	if err != nil {
		f.t.Fatal(err)
	}
	step := p.Steps[0]
	step.State, step.FinishedAt = domain.StepDone, at
	if err := f.st.SaveStep(ctx, step); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) later(by time.Duration) {
	now := f.now
	f.now = func() time.Time { return now().Add(by) }
}

// What could not be read completely leaves a gap, and never a zero.
func TestOnlyCompleteReadingsAreMeasured(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	movies := f.folder("movies", domain.RoleMovies, false, file{name: "a.mkv", size: 100}, file{name: "b.mkv", size: 50})
	empty := f.folder("docs", domain.RoleDocs, false)
	f.folder("incoming", domain.RoleDownload, false, file{name: "c.mkv", size: 7})
	f.folder("other", domain.RoleOther, true, file{name: "d.mkv", size: 8})
	f.measure()
	f.measure()
	if got := f.points("movies"); len(got) != 1 || got[0].Bytes != 150 || got[0].Files != 2 || got[0].Imported {
		t.Errorf("%+v", got)
	}
	// Nothing was ever found there: the drive may not be mounted yet.
	if got := f.points("docs"); len(got) != 0 {
		t.Errorf("an empty library: %+v", got)
	}
	if len(f.points("incoming"))+len(f.points("other")) != 0 {
		t.Error("what is no library was measured")
	}
	ctx := t.Context()
	for name, problem := range map[string]string{"a drive that is not mounted": domain.ProblemEmpty, "a part": domain.ProblemPartial, "a suspicious loss": domain.ProblemVanished, "no answer": domain.ProblemTimeout} {
		if err := f.st.ConcludeScan(ctx, movies, nil, nil, problem); err != nil {
			t.Fatal(err)
		}
		f.later(24 * time.Hour)
		f.measure()
		if got := f.points("movies"); len(got) != 1 {
			t.Errorf("%s: %+v", name, got)
		}
	}
	// A reading that is too old says nothing about today either.
	if err := f.st.ConcludeScan(ctx, movies, nil, nil, ""); err != nil {
		t.Fatal(err)
	}
	f.measure()
	if got := f.points("movies"); len(got) != 1 {
		t.Errorf("four days after the reading: %+v", got)
	}
	// Files in doubt are neither there nor gone.
	known, err := f.st.KnownFiles(ctx, movies)
	if err != nil {
		t.Fatal(err)
	}
	f.now = time.Now
	if err := f.st.ConcludeScan(ctx, movies, nil, []int64{known["a.mkv"].ID}, ""); err != nil {
		t.Fatal(err)
	}
	if err := f.st.DropSizes(ctx, "movies", []string{f.today().Format(time.DateOnly)}); err != nil {
		t.Fatal(err)
	}
	f.measure()
	if got := f.points("movies"); len(got) != 0 {
		t.Errorf("with a file in doubt: %+v", got)
	}
	if id := f.report(f.admin, Query{Folder: empty}).Query.Folder; id != empty {
		t.Error(id)
	}
}

// Nobody has to open a page: reading a folder measures it.
func TestReadingMeasures(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if err := os.MkdirAll(filepath.Join(f.root, "movies"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "movies", "a.mkv"), make([]byte, 1234), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := f.files.AddFolder(t.Context(), f.admin, "movies", domain.RoleMovies, false); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); f.queue.Run(ctx) }()
	defer func() { stop(); <-done }()
	for range 400 {
		if got := f.points("movies"); len(got) == 1 {
			if got[0].Bytes != 1234 {
				t.Errorf("%+v", got)
			}
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Error("it was never measured")
}

// Whatever is in a hidden folder changes nothing for anybody else.
func TestHiddenFoldersAreInNoSum(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	tech := domain.Technical{Codec: "hevc", Width: 3840, Height: 2160, Range: domain.RangePQ, Duration: 6000, Audio: []domain.Track{{Language: "de"}, {Language: "en"}, {Language: "de"}}}
	movies := f.folder("movies", domain.RoleMovies, false, file{"a.mkv", 100, tech, 1}, file{"b.mkv", 50, domain.Technical{Codec: "h264", Width: 1920, Height: 800}, 2})
	f.measure()
	seed := func(place string, by int64) {
		var list []store.SizePoint
		for i := range 100 {
			list = append(list, store.SizePoint{Place: place, Day: f.today().AddDate(0, 0, -i).Format(time.DateOnly), Bytes: int64(1000-i) * by, Files: 1})
		}
		if err := f.st.SaveSizes(t.Context(), list); err != nil {
			t.Fatal(err)
		}
	}
	seed("movies", 1)
	see := func(who domain.Actor) string {
		var all []string
		for _, period := range []string{PeriodQuarter, "", PeriodAll} {
			for _, folder := range []int64{0, movies, 2, 99} {
				r := f.report(who, Query{Folder: folder, Period: period})
				for i := range r.Folders {
					r.Folders[i].ScannedAt, r.Folders[i].AttemptedAt = time.Time{}, time.Time{}
				}
				for i := range r.Libraries {
					r.Libraries[i].ScannedAt, r.Libraries[i].AttemptedAt = time.Time{}, time.Time{}
				}
				all = append(all, fmt.Sprintf("%+v", r))
			}
		}
		return strings.Join(all, "\n")
	}
	before, admin := see(f.viewer), see(f.admin)
	f.folder("vault", domain.RoleMovies, true, file{"secret.mkv", 7777, tech, 3}, file{"a2.mkv", 999, tech, 1})
	seed("vault", 7)
	if _, _, err := f.st.ImportSizes(t.Context(), nil, []store.ImportedSaving{{Key: "k", Place: "vault", Bytes: 5555, At: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	if after := see(f.viewer); after != before {
		t.Errorf("others learn something:\n%s\n\n%s", before, after)
	}
	if see(f.admin) == admin {
		t.Error("administrators do not see it")
	}
	if r := f.report(f.viewer, Query{}); len(r.Drives) != 0 {
		t.Errorf("free space and the sizes tell what is hidden: %+v", r.Drives)
	}
	if _, err := f.Report(t.Context(), domain.UserActor(domain.User{ID: 3}), Query{}); !errors.Is(err, domain.ErrForbidden) {
		t.Error(err)
	}
	// The folder is removed. What it was still stays with administrators, also if it comes back for all.
	folders, err := f.st.Folders(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range folders {
		if v.AdminOnly {
			if err := f.st.RemoveFolder(t.Context(), v.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.folder("vault", domain.RoleMovies, false)
	if r := f.report(f.viewer, Query{}); len(f.points("vault")) != 0 || r.Gained.Total().Files != 0 {
		t.Errorf("%+v", r.Gained)
	}
}

// 4K: 100 + 30, 1080p: 50, unknown: 20. Two files speak German, one English.
func TestThePartsAddUp(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	uhd := domain.Technical{Codec: "hevc", Width: 3840, Height: 1600, Range: domain.RangePQ, Duration: 6000, Audio: []domain.Track{{Language: "de"}, {Language: "en"}, {Language: "de"}}}
	hd := domain.Technical{Codec: "h264", Width: 1920, Height: 1080, Range: domain.RangeSDR, Duration: 6000, Audio: []domain.Track{{Language: "de"}}}
	f.folder("movies", domain.RoleMovies, false, file{"a.mkv", 100, uhd, 1}, file{"b.mp4", 50, hd, 1}, file{"c.MKV", 20, domain.Technical{}, 0})
	f.folder("docs", domain.RoleDocs, false, file{"d.mkv", 30, domain.Technical{Codec: "av1", Width: 3840, Height: 2160, Duration: 60}, 2})
	f.folder("incoming", domain.RoleDownload, false, file{"e.mkv", 1000, hd, 2})
	r := f.report(f.viewer, Query{})
	share := func(value string, files int, bytes int64) inventory.Share {
		return inventory.Share{Value: value, Files: files, Bytes: bytes}
	}
	for name, v := range map[string]struct{ got, want []inventory.Share }{
		"resolution": {r.Lines, []inventory.Share{share("2160", 2, 130), share("1080", 1, 50), share("-", 1, 20)}},
		"codec":      {r.Codecs, []inventory.Share{share("hevc", 1, 100), share("h264", 1, 50), share("av1", 1, 30), share("-", 1, 20)}},
		"range":      {r.Ranges, []inventory.Share{share(domain.RangePQ, 1, 100), share(domain.RangeSDR, 1, 50), share("-", 2, 50)}},
		"language":   {r.Languages, []inventory.Share{share("de", 2, 150), share("en", 1, 100), share("-", 2, 50)}},
	} {
		if !slices.Equal(v.got, v.want) {
			t.Errorf("%s: %+v", name, v.got)
		}
	}
	if r.Files != 4 || r.Bytes != 200 || len(r.Titles) != 2 || r.Titles[0].Bytes != 150 || r.Titles[1].Bytes != 30 || r.Libraries[0].Path != "movies" {
		t.Errorf("%d files, %d bytes, %+v", r.Files, r.Bytes, r.Titles)
	}
	// Every line leads to exactly its files.
	for name, q := range map[string]struct {
		shares []inventory.Share
		query  func(string) inventory.FileQuery
	}{
		"resolution": {r.Lines, func(v string) inventory.FileQuery { return inventory.FileQuery{Lines: []string{v}} }},
		"codec":      {r.Codecs, func(v string) inventory.FileQuery { return inventory.FileQuery{Codecs: []string{v}} }},
		"range":      {r.Ranges, func(v string) inventory.FileQuery { return inventory.FileQuery{Ranges: []string{v}} }},
		"language":   {r.Languages, func(v string) inventory.FileQuery { return inventory.FileQuery{Languages: []string{v}} }},
	} {
		for _, s := range q.shares {
			query := q.query(s.Value)
			query.Library = true
			l, err := f.files.Files(t.Context(), f.viewer, query)
			if err != nil || l.Total != s.Files || l.Size != s.Bytes {
				t.Errorf("%s %s: %d files with %d, want %+v (%v)", name, s.Value, l.Total, l.Size, s, err)
			}
		}
	}
	for name, c := range map[string]struct {
		q    inventory.FileQuery
		want []string
	}{
		"two codecs":     {inventory.FileQuery{Codecs: []string{"hevc", "av1"}}, []string{"d.mkv", "a.mkv"}},
		"and a format":   {inventory.FileQuery{Codecs: []string{"hevc", "h264"}, Formats: []string{"mp4"}}, []string{"b.mp4"}},
		"a size":         {inventory.FileQuery{Least: 30, Most: 50}, []string{"d.mkv", "b.mp4"}},
		"largest first":  {inventory.FileQuery{Library: true, Sort: inventory.SortSize}, []string{"a.mkv", "b.mp4", "d.mkv", "c.MKV"}},
		"smallest first": {inventory.FileQuery{Library: true, Sort: inventory.SortSize, Reverse: true}, []string{"c.MKV", "d.mkv", "b.mp4", "a.mkv"}},
		"nobody asked":   {inventory.FileQuery{Codecs: []string{"av1"}, Better: true}, []string{"d.mkv"}}, // without the module it is no filter
	} {
		l, err := f.files.Files(t.Context(), f.viewer, c.q)
		var got []string
		for _, r := range l.Rows {
			got = append(got, r.Path)
		}
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
}

func TestEmptyAndHuge(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if r := f.report(f.admin, Query{}); r.Files != 0 || len(r.Chart)+len(r.Months)+len(r.Drives) != 0 {
		t.Errorf("%+v", r)
	}
	f.folder("docs", domain.RoleDocs, false)
	f.measure()
	if r := f.report(f.admin, Query{}); len(r.Chart) != 0 || len(r.Lines) != 0 || len(r.Libraries) != 1 {
		t.Errorf("%+v", r.Chart)
	}
	// With eight times as many files it may take about eight times as long. The comparison is
	// the same on every computer, and something that gets slower faster than that is noticed.
	const few, all = 500, 4_000
	var sum int64
	fill := func(name string, from, to int) {
		var many []file
		for i := from; i < to; i++ {
			size := int64(1<<40 + i)
			sum += size
			many = append(many, file{name: fmt.Sprintf("%05d.mkv", i), size: size})
		}
		f.folder(name, domain.RoleMovies, false, many...)
		f.measure()
	}
	fastest := func(files int) time.Duration {
		best := time.Hour
		for i := range 3 {
			f.folder(fmt.Sprintf("docs-%d-%d", files, i), domain.RoleDocs, false) // nothing is known from before then
			begin := time.Now()
			r := f.report(f.viewer, Query{})
			best = min(best, time.Since(begin))
			if r.Bytes != sum || r.Chart[len(r.Chart)-1].Bytes != sum {
				t.Errorf("%d files: %d", files, r.Bytes)
			}
		}
		return best
	}
	fill("movies", 0, few)
	short := fastest(few)
	fill("more", few, all)
	long := fastest(all)
	t.Logf("%s for %d files, %s for %d", short, few, long, all)
	if long > 3*all/few*short+100*time.Millisecond || long > 30*time.Second {
		t.Errorf("%s for %d files, but %s for %d", short, few, long, all)
	}
}

func TestDrivesThatInventNumbers(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		d    drive
		fine bool
	}{
		"a drive":         {drive{Space: disk.Space{Kind: disk.Local, Capacity: 1000, Used: 700, Free: 250}, known: 600}, true},
		"a server":        {drive{Space: disk.Space{Kind: disk.Shared, Capacity: 1000, Used: 700, Free: 300}, known: 700}, true},
		"always empty":    {drive{Space: disk.Space{Kind: disk.Shared, Capacity: 1 << 50, Used: 0, Free: 1 << 50}, known: 600}, false},
		"less than known": {drive{Space: disk.Space{Kind: disk.Shared, Capacity: 1000, Used: 300, Free: 700}, known: 600}, false},
		"more than all":   {drive{Space: disk.Space{Kind: disk.Local, Capacity: 1000, Used: 700, Free: 900}, known: 1}, false},
		"no size":         {drive{Space: disk.Space{Kind: disk.Shared}}, false},
		"not known":       {drive{Space: disk.Space{Capacity: 1000, Used: 700, Free: 300}}, false},
		"too large":       {drive{Space: disk.Space{Kind: disk.Shared, Capacity: -1, Used: -1, Free: -1}}, false},
	} {
		if c.d.plausible() != c.fine {
			t.Errorf("%s: %v", name, !c.fine)
		}
	}
	// The temporary directory is on a real drive.
	f := newFixture(t)
	id := f.folder("movies", domain.RoleMovies, false)
	folders, err := f.st.Folders(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	space, err := f.disk.Space(t.Context(), "movies")
	if err != nil || space.Device == 0 {
		t.Fatalf("%+v %v", space, err)
	}
	drives, _, _ := f.drives(t.Context(), folders)
	if d := drives[id]; space.Kind != disk.Unknown && (d == nil || d.Free <= 0 || d.Free > d.Capacity) {
		t.Errorf("%+v", d)
	}
}

// enhancer writes a database like the program does, with more in it than is read.
func enhancer(t *testing.T, sql_ string) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "enhancer.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE folders(id INTEGER PRIMARY KEY,name TEXT NOT NULL,path TEXT NOT NULL UNIQUE,active INTEGER NOT NULL DEFAULT 1,problem TEXT NOT NULL DEFAULT '');
		CREATE TABLE media(folder_id INTEGER NOT NULL,path TEXT NOT NULL,size INTEGER NOT NULL);
		CREATE TABLE schedule(id INTEGER PRIMARY KEY CHECK(id=1),enabled INTEGER NOT NULL,minutes INTEGER NOT NULL);
		CREATE TABLE snapshots(id INTEGER PRIMARY KEY,folder_id INTEGER NOT NULL,at TEXT NOT NULL,summary TEXT NOT NULL);
		CREATE TABLE replacements(order_id INTEGER PRIMARY KEY,observation_id INTEGER NOT NULL UNIQUE,original_folder INTEGER NOT NULL,original_path TEXT NOT NULL,original_size INTEGER NOT NULL,original_modified INTEGER NOT NULL,
			new_folder INTEGER NOT NULL,new_path TEXT NOT NULL,new_size INTEGER NOT NULL,at TEXT NOT NULL);
		CREATE TABLE variant_removals(observation_id INTEGER PRIMARY KEY,folder_id INTEGER NOT NULL,path TEXT NOT NULL,size INTEGER NOT NULL,at TEXT NOT NULL);` + sql_); err != nil {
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

func (f *fixture) preview(data []byte) Import {
	f.t.Helper()
	p, err := f.PreviewImport(f.t.Context(), f.admin, bytes.NewReader(data), strings.NewReader(""))
	if err != nil {
		f.t.Fatal(err)
	}
	return p
}

func targetsOf(p Import) map[int64]int64 {
	out := map[int64]int64{}
	for _, v := range p.Folders {
		out[v.ID] = v.Target
	}
	return out
}

func TestTakingOverEnhancer(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	f.zone = func() *time.Location { return berlin }
	start := time.Date(2026, 5, 20, 12, 0, 0, 0, time.UTC)
	f.now = func() time.Time { return start }
	movies := f.folder("media/Filme", domain.RoleMovies, false, file{name: "x.mkv", size: 1000})
	series := f.folder("media/shows", domain.RoleSeries, false)
	own := []store.SizePoint{{Place: "media/Filme", Day: "2026-05-18", Bytes: 1000, Files: 1}, {Place: "media/Filme", Day: "2026-05-20", Bytes: 1010, Files: 1}}
	if err := f.st.SaveSizes(t.Context(), own); err != nil {
		t.Fatal(err)
	}
	data := enhancer(t, `
		INSERT INTO folders(id, name, path, active) VALUES(1, 'Filme', 'filme', 1), (2, 'Serien', 'serien', 0), (3, 'Nie gelesen', 'x', 1);
		INSERT INTO snapshots(folder_id, at, summary) VALUES
			(1, '2026-05-14T10:00:00Z', '{"Count":3,"Bytes":900,"Failed":0,"Groups":{"Codec":{"hevc":3}}}'),
			(1, '2026-05-14T21:30:00Z', '{"Count":4,"Bytes":910}'),
			(1, '2026-05-14T22:30:00Z', '{"Count":5,"Bytes":920}'), -- the 15th in Berlin
			(1, '2026-05-16T10:00:00Z', '{"Count":0,"Bytes":0}'),
			(1, '2026-05-17T10:00:00Z', '{"Count":5,"Bytes":940}'),
			(1, '2026-05-18T10:00:00Z', '{"Count":5,"Bytes":950}'),
			(1, '2026-05-19T10:00:00Z', '{"Count":5,"Bytes":960}'),
			(1, 'yesterday', '{"Bytes":1}'), (1, '2026-05-17T11:00:00Z', 'nonsense'), (1, '2026-05-17T11:00:00Z', '{"Bytes":-5}'), (1, '2126-05-17T11:00:00Z', '{"Bytes":5}'),
			(2, '2026-05-01T10:00:00Z', '{"Count":1,"Bytes":5000}'),
			(9, '2026-05-01T10:00:00Z', '{"Count":1,"Bytes":5000}');
		INSERT INTO replacements VALUES(1, 1, 1, 'old.mkv', 80, 0, 1, 'new.mkv', 30, '2026-05-10T10:00:00Z'), (2, 2, 1, 'worse.mkv', 10, 0, 1, 'new.mkv', 15, '2026-05-10T10:00:00Z');
		INSERT INTO variant_removals VALUES(1, 1, 'copy.mkv', 40, '2026-06-30T22:30:00Z'), (2, 1, 'twice.mkv', 70, '2026-05-11T10:00:00Z');`)
	f.deleted("media/Filme/twice.mkv", 70)
	before := f.report(f.admin, Query{}).Gained.Total()
	p := f.preview(data)
	if len(p.Folders) != 2 || p.Broken != 5 || p.Folders[0].Target != movies || p.Folders[1].Target != 0 || len(p.Targets) != 2 {
		t.Fatalf("%+v", p)
	}
	v := p.Folders[0]
	if v.Days != 6 || v.Empty != 1 || v.New != 3 || v.Later != 2 || v.Present != 0 || v.First != day("2026-05-14") || v.Last != day("2026-05-19") || v.Bytes != 960 || v.Differs {
		t.Errorf("%+v", v)
	}
	if v.Savings != 3 || v.NewSave != 2 || v.NewGain != 50-5 || v.Counted != 1 {
		t.Errorf("%+v", v)
	}
	if len(f.points("media/Filme")) != 2 {
		t.Error("the preview stores something")
	}
	// Other folders have to be shown first.
	other := map[int64]int64{1: movies, 2: series}
	if _, same, err := f.ApplyImport(t.Context(), f.admin, p.ID, other); err != nil || same {
		t.Errorf("%v %v", same, err)
	}
	if _, err := f.ChooseImport(t.Context(), f.admin, p.ID, map[int64]int64{1: movies, 2: movies}); !errors.Is(err, ErrTwice) {
		t.Error(err)
	}
	for _, who := range []domain.Actor{f.viewer, domain.UserActor(domain.User{ID: 7, Role: domain.RoleAdmin})} {
		if _, _, err := f.ApplyImport(t.Context(), who, p.ID, targetsOf(p)); err == nil {
			t.Errorf("%d takes over what somebody else has uploaded", who.UserID)
		}
	}
	p, err = f.ChooseImport(t.Context(), f.admin, p.ID, other)
	if err != nil || p.Folders[1].New != 1 {
		t.Fatalf("%+v %v", p, err)
	}
	done, same, err := f.ApplyImport(t.Context(), f.admin, p.ID, targetsOf(p))
	if err != nil || !same || done != (Imported{Days: 4, Events: 2}) {
		t.Fatalf("%+v %v %v", done, same, err)
	}
	var got []string
	for _, x := range f.points("media/Filme") {
		got = append(got, fmt.Sprint(x.Day, " ", x.Bytes, " ", x.Imported))
	}
	want := []string{"2026-05-14 910 true", "2026-05-15 920 true", "2026-05-17 940 true", "2026-05-18 1000 false", "2026-05-20 1010 false"}
	if !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	r := f.report(f.admin, Query{Folder: movies})
	if gained := r.Gained.Total(); gained.Files != before.Files+2 || gained.Bytes != before.Bytes+45 || r.Gained.Earlier.Bytes != 45 {
		t.Errorf("%+v", r.Gained)
	}
	// 910 to 940 and 1000 to 1010, without the jump between the programs.
	if len(r.Months) != 1 || r.Months[0].Bytes != 40 || len(r.Starts) != 1 || !r.Starts[0].Other || r.Starts[0].Day != day("2026-05-18") {
		t.Errorf("%+v, %+v", r.Months, r.Starts)
	}
	// The same copy a second time brings nothing.
	again := f.preview(data)
	if again.Folders[0].New+again.Folders[0].NewSave != 0 || again.Folders[0].Present != 3 {
		t.Errorf("%+v", again.Folders[0])
	}
	if done, _, err := f.ApplyImport(t.Context(), f.admin, again.ID, targetsOf(again)); err != nil || done != (Imported{}) {
		t.Errorf("%+v %v", done, err)
	}
	if _, _, err := f.ApplyImport(t.Context(), f.admin, again.ID, targetsOf(again)); !errors.Is(err, domain.ErrNotFound) {
		t.Error(err)
	}
	if err := f.ForgetImport(t.Context(), f.viewer); !errors.Is(err, domain.ErrForbidden) {
		t.Error(err)
	}
	if err := f.ForgetImport(t.Context(), f.admin); err != nil {
		t.Fatal(err)
	}
	if got := f.points("media/Filme"); len(got) != 2 || f.report(f.admin, Query{}).Gained.Total() != before {
		t.Errorf("%+v", got)
	}
}

// The file is uploaded, so it can contain anything.
func TestPreparedDatabasesOfEnhancer(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.folder("filme", domain.RoleMovies, false)
	endless := `WITH RECURSIVE x(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM x)`
	for name, c := range map[string]string{
		"no database":     "",
		"an endless one":  `DROP TABLE snapshots; INSERT INTO folders(id, name, path) VALUES(1, 'Filme', 'filme'); CREATE VIEW snapshots AS ` + endless + ` SELECT n AS id, 1 AS folder_id, '2026-01-01T00:00:00Z' AS at, '{"Bytes":1}' AS summary FROM x;`,
		"a huge value":    `INSERT INTO folders(id, name, path) VALUES(1, 'Filme', 'filme'); DROP TABLE snapshots; CREATE TABLE snapshots(id INTEGER, folder_id INTEGER, at TEXT, summary TEXT AS (printf('%.*c', 100000000, 'x'))); INSERT INTO snapshots(id, folder_id, at) VALUES(1, 1, '2026-01-01T00:00:00Z');`,
		"a computed path": `INSERT INTO folders(id, name, path) VALUES(1, 'Filme', 'filme'); DROP TABLE variant_removals; CREATE TABLE variant_removals(observation_id INTEGER PRIMARY KEY, folder_id INTEGER DEFAULT 1, size INTEGER DEFAULT 1, at TEXT DEFAULT '2026-01-01T00:00:00Z', path TEXT AS (printf('%.*c', 5000, 'x'))); WITH RECURSIVE x(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM x WHERE n < 50000) INSERT INTO variant_removals(observation_id) SELECT n FROM x;`,
		"long names":      `INSERT INTO folders(id, name, path) VALUES(1, 'Filme', 'filme'); WITH RECURSIVE x(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM x WHERE n < 4000) INSERT INTO variant_removals SELECT n, 1, printf('%.*c', 5000, 'x'), 1, '2026-01-01T00:00:00Z' FROM x;`,
		"too much":        `INSERT INTO folders(id, name, path) VALUES(1, 'Filme', 'filme'); WITH RECURSIVE x(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM x WHERE n < 2000) INSERT INTO variant_removals SELECT n, 1, n, 9007199254740992, '2026-01-01T00:00:00Z' FROM x;`,
		"a virtual table": `INSERT INTO folders(id, name, path) VALUES(1, 'Filme', 'filme'); DROP TABLE snapshots; CREATE VIRTUAL TABLE snapshots USING fts5(id, folder_id, at, summary); INSERT INTO snapshots VALUES(1, 1, '2026-01-01T00:00:00Z', '{"Bytes":1}');`,
		"many folders":    `WITH RECURSIVE x(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM x WHERE n < 500) INSERT INTO folders(id, name, path) SELECT n, n, n FROM x;`,
		"other types":     `INSERT INTO folders(id, name, path) VALUES(1, x'00ff', x'00'); INSERT INTO snapshots(folder_id, at, summary) VALUES('x', x'00', x'00');`,
		"nothing in it":   `INSERT INTO folders(id, name, path) VALUES(1, 'Filme', 'filme');`,
	} {
		data := []byte("SQLite format 3\x00 and nothing else")
		if c != "" {
			data = enhancer(t, c)
		}
		begin := time.Now()
		if _, err := f.PreviewImport(t.Context(), f.admin, bytes.NewReader(data), strings.NewReader("")); !errors.Is(err, ErrForeign) {
			t.Errorf("%s: %v", name, err)
		}
		if took := time.Since(begin); took > 10*time.Second {
			t.Errorf("%s: %s", name, took)
		}
	}
	// Sizes nobody can have, paths that lead elsewhere and text that is no name change nothing.
	p := f.preview(enhancer(t, `INSERT INTO folders(id, name, path) VALUES(1, '<b>Filme</b>', '../../filme');
		INSERT INTO snapshots(folder_id, at, summary) VALUES(1, '2026-01-01T00:00:00Z', '{"Bytes":9e300}'), (1, '2026-01-02T00:00:00Z', '{"Bytes":"12"}'), (1, '2026-01-03T00:00:00Z', '{"Bytes":1.5}'), (1, '2026-01-04T00:00:00Z', '{"Bytes":[1]}'), (1, '2026-01-05T00:00:00Z', '{"Bytes":12,"Count":"x"}');
		INSERT INTO variant_removals VALUES(1, 1, '../../../etc/passwd', 9223372036854775807, '2026-01-01T00:00:00Z'), (2, 1, 'a', -5, '2026-01-01T00:00:00Z'), (3, 1, 'b', 'x', '2026-01-01T00:00:00Z');`))
	if v := p.Folders[0]; v.Days != 1 || v.Bytes != 12 || v.Savings != 0 || p.Broken != 7 {
		t.Errorf("%+v, %d broken", v, p.Broken)
	}
	if _, err := f.PreviewImport(t.Context(), f.viewer, strings.NewReader(""), strings.NewReader("")); !errors.Is(err, domain.ErrForbidden) {
		t.Error(err)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(f.st.Path()), "import-*")); len(left) != 0 {
		t.Error(left)
	}
}

// Whatever goes wrong between two readings leaves a gap as well.
func TestNothingIsMeasuredInBetween(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	movies := f.folder("movies", domain.RoleMovies, false, file{name: "a.mkv", size: 100})
	f.measure()
	next := func(name string, want int) {
		t.Helper()
		f.later(time.Hour)
		if err := f.st.DropSizes(ctx, "movies", []string{f.today().Format(time.DateOnly)}); err != nil {
			t.Fatal(err)
		}
		f.measure()
		if got := f.points("movies"); len(got) != want {
			t.Errorf("%s: %+v", name, got)
		}
	}
	// A reading was interrupted: a file that was renamed is there twice by now.
	if err := f.st.BeginScan(ctx, movies); err != nil {
		t.Fatal(err)
	}
	next("interrupted", 0)
	if err := f.st.ConcludeScan(ctx, movies, nil, nil, ""); err != nil {
		t.Fatal(err)
	}
	next("read again", 1)
	dir := filepath.Join(f.root, "movies")
	if err := os.Rename(filepath.Join(dir, "here"), filepath.Join(f.root, "here")); err != nil {
		t.Fatal(err)
	}
	next("the drive is gone", 0)
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	next("the folder is gone", 0)

	// The folder was removed after the list of folders was read.
	hidden := f.folder("vault", domain.RoleMovies, true, file{name: "b.mkv", size: 7})
	if err := f.st.RemoveFolder(ctx, hidden); err != nil {
		t.Fatal(err)
	}
	if err := f.st.Measure(ctx, []store.Measurement{{Folder: hidden, Place: "vault", Day: "2026-01-01"}}); err != nil {
		t.Fatal(err)
	}
	if got := f.points("vault"); len(got) != 0 {
		t.Errorf("%+v", got)
	}
}

// Measurements are thinned out by then, which must not look like gaps.
func TestOldHistoryHasNoGaps(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.folder("movies", domain.RoleMovies, false, file{name: "a.mkv", size: 100})
	begin := day("2022-01-31")
	for _, age := range []int{179, 181, 365, 729, 730, 731, 800, 900, 1095, 1096, 1500} {
		var list []store.SizePoint
		for i := range age + 1 {
			list = append(list, store.SizePoint{Place: "movies", Day: begin.AddDate(0, 0, i).Format(time.DateOnly), Bytes: int64(1000 + i)})
		}
		if err := f.st.SaveSizes(t.Context(), list); err != nil {
			t.Fatal(err)
		}
		f.now = func() time.Time { return begin.AddDate(0, 0, age).Add(12 * time.Hour) }
		if err := f.thin(t.Context()); err != nil {
			t.Fatal(err)
		}
		for _, period := range []string{PeriodQuarter, PeriodYear, PeriodAll} {
			for _, v := range f.report(f.admin, Query{Period: period}).Chart {
				if !v.Known {
					t.Errorf("%d days, %s: a gap at %s", age, period, v.Day.Format(time.DateOnly))
				}
			}
		}
	}
}

// The parts of a pool only know what is in them, but what is free is free for all of them.
func TestPools(t *testing.T) {
	t.Parallel()
	part := func(device uint64, used, free int64, pooled bool) *drive {
		return &drive{Space: disk.Space{Device: device, Kind: disk.Local, Pooled: pooled, Used: used, Free: free, Capacity: used + free}}
	}
	// Something is written while they are asked.
	a, b, c, d := part(1, 10_000, 5000, true), part(2, 1000, 4995, true), part(3, 10_000, 6000, true), part(4, 10_000, 5000, false)
	got := poolsOf([]*drive{a, b, c, d})
	if got[a] != got[b] || got[a] == got[c] || got[a] == got[d] || got[a].Used != 11_000 || got[a].Capacity != 15_995 || got[d].Capacity != 15_000 {
		t.Errorf("%+v %+v %+v", got[a], got[c], got[d])
	}
	// Folders on one file system that gives its parts numbers of their own.
	if again := part(9, 10_003, 4997, true); !a.same(again.Space) || a.same(b.Space) || a.same(c.Space) || a.same(d.Space) {
		t.Error("what is one file system?")
	}
}

// The estimate would be too good without the library that grows.
func TestOutlookNeedsEveryLibrary(t *testing.T) {
	t.Parallel()
	now := day("2026-06-30")
	series := func(id int64, name string, last int, daily int64) Series {
		s := Series{Folder: id, Name: name}
		for i := 100; i >= last; i-- {
			s.Points = append(s.Points, Point{Day: now.AddDate(0, 0, -i), Bytes: 1000 + int64(100-i)*daily})
		}
		return s
	}
	library := func(id int64, files int) Library {
		return Library{FolderState: inventory.FolderState{Folder: domain.Folder{ID: id, ScannedAt: now}, Files: files}}
	}
	key := "1:1"
	point := func(s Series, p Point) store.SizePoint {
		free := sql.NullInt64{Int64: 5000, Valid: s.Name != "doubtful"}
		return store.SizePoint{Place: s.Name, Day: p.Day.Format(time.DateOnly), Bytes: p.Bytes, Drive: key, Free: free, Capacity: free}
	}
	for name, c := range map[string]struct {
		libraries []Library
		list      []Series
		enough    bool
	}{
		"a gap":          {[]Library{library(1, 1), library(2, 1)}, []Series{series(1, "a", 2, 50), series(2, "b", 0, 0)}, true},
		"renamed":        {[]Library{library(1, 1), library(2, 1)}, []Series{series(1, "renamed", 2, 50), series(2, "b", 0, 0)}, false},
		"doubtful":       {[]Library{library(1, 1), library(2, 1)}, []Series{series(1, "doubtful", 0, 50), series(2, "b", 0, 0)}, false},
		"both":           {[]Library{library(1, 1), library(2, 1)}, []Series{series(1, "a", 0, 50), series(2, "b", 0, 0)}, true},
		"one is stale":   {[]Library{library(1, 1), library(2, 1)}, []Series{series(1, "a", 8, 50), series(2, "b", 0, 0)}, false},
		"one is missing": {[]Library{library(1, 1), library(2, 1)}, []Series{series(2, "b", 0, 0)}, false},
		"one is empty":   {[]Library{library(1, 0), library(2, 1)}, []Series{series(2, "b", 0, 0)}, true},
	} {
		all := map[string][]store.SizePoint{}
		for _, s := range c.list {
			for _, p := range s.Points {
				if key = "1:1"; s.Name == "renamed" {
					key = "1:2" // the system was started again meanwhile
				}
				all[s.Name] = append(all[s.Name], point(s, p))
			}
		}
		got := drivesOf(c.libraries, c.list, all, now)
		if len(got) != 1 || got[0].Outlook.Enough != c.enough {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// A file is gone only once, and a number about two folders is for those who see both.
func TestSavingsCountOnceAndForThoseWhoSeeBoth(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	movies := f.folder("filme", domain.RoleMovies, false, file{name: "a.mkv", size: 1000})
	vault := f.folder("tresor", domain.RoleMovies, true, file{name: "b.mkv", size: 1000})
	folders := `INSERT INTO folders(id, name, path) VALUES(1, 'Filme', 'filme'), (2, 'Tresor', 'tresor'), (3, 'Weg', 'weg');
		INSERT INTO variant_removals VALUES(1, 1, 'a.mkv', 80, '2026-05-10T10:00:00Z');`
	apply := func(sql_ string) Import {
		t.Helper()
		p := f.preview(enhancer(t, folders+sql_))
		if _, _, err := f.ApplyImport(t.Context(), f.admin, p.ID, targetsOf(p)); err != nil {
			t.Fatal(err)
		}
		return p
	}
	sees := func(who domain.Actor, want int64) {
		t.Helper()
		if got := f.report(who, Query{}).Gained.Total().Bytes; got != want {
			t.Errorf("%d gained, want %d", got, want)
		}
	}
	if v := apply("").Folders[0]; v.NewSave != 1 || v.NewGain != 80 {
		t.Errorf("%+v", v)
	}
	sees(f.viewer, 80)
	// The order of the same file was confirmed later.
	replaced := `INSERT INTO replacements VALUES(1, 1, 1, 'a.mkv', 80, 0, 1, 'a2.mkv', 30, '2026-05-11T10:00:00Z');`
	if v := apply(replaced).Folders[0]; v.Savings != 1 || v.NewSave != 1 || v.NewGain != -30 {
		t.Errorf("%+v", v)
	}
	sees(f.viewer, 50)
	// An older copy knows less.
	if v := apply("").Folders[0]; v.NewSave != 0 {
		t.Errorf("%+v", v)
	}
	sees(f.viewer, 50)
	// The new files are in a hidden folder, and in one that is not known here.
	apply(replaced + `INSERT INTO replacements VALUES(2, 2, 1, 'c.mkv', 500, 0, 2, 'c.mkv', 100, '2026-05-11T10:00:00Z'), (3, 3, 1, 'd.mkv', 5000, 0, 3, 'd.mkv', 1000, '2026-05-11T10:00:00Z');`)
	sees(f.viewer, 50)
	sees(f.admin, 4450)
	if err := f.st.RemoveFolder(t.Context(), vault); err != nil {
		t.Fatal(err)
	}
	f.folder("tresor", domain.RoleMovies, false)
	sees(f.viewer, 50)
	if err := f.st.RemoveFolder(t.Context(), movies); err != nil {
		t.Fatal(err)
	}
	sees(f.viewer, 0)
}
