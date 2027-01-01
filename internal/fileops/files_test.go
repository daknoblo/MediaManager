//go:build unix

package fileops

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/disk"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/tasks"
)

// media is a small library with a download folder. MM_TEST_DRIVE puts it on another
// drive, such as a network drive.
type library struct {
	dir string // everything of this one
	*Files
	t      *testing.T
	st     *store.Store
	cfg    *config.Manager
	root   string
	person domain.Actor
	// known are the contents of all files there ever were, by name of the first place.
	known map[string]string
	// reserves says that a reserved name is no surprise.
	reserves bool
	// may are contents that somebody confirmed to delete.
	may map[string]bool
}

const (
	movie     = "downloads/Glasshouse.2015.1080p-GRP/Glasshouse.2015.1080p-GRP.mkv"
	sub       = "downloads/Glasshouse.2015.1080p-GRP/Glasshouse.2015.1080p-GRP.de.srt"
	sample    = "downloads/Glasshouse.2015.1080p-GRP/Sample/glasshouse-sample.mkv"
	entry     = "downloads/Glasshouse.2015.1080p-GRP"
	place     = "movies/Glasshouse (2015)"
	old       = "movies/Glasshouse (2015)/Glasshouse.2015.720p.mkv"
	bystander = "movies/Glasshouse (2015)/Unrelated.txt"
)

func body(name string, size int) string {
	line := "content of " + name + "\n"
	return strings.Repeat(line, size/len(line)+1)[:size]
}

// blank is a database with folders and an account, made once because that takes longer
// than most tests.
var blank = sync.OnceValues(func() (map[string][]byte, error) {
	dir, err := os.MkdirTemp("", "mm-blank-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	ctx := context.Background()
	st, err := store.Open(filepath.Join(dir, "mediamanager.db"))
	if err != nil {
		return nil, err
	}
	cfg, err := config.LoadStore(dir, st)
	if err != nil {
		return nil, err
	}
	if _, err := cfg.UpdateGlobals(func(s *config.Settings) error { s.Safety = config.SafetySettings{}; return nil }); err != nil {
		return nil, err
	}
	for folder, role := range folders {
		if _, err := st.AddFolder(ctx, domain.Folder{Path: folder, Role: role}, func([]domain.Folder) error { return nil }); err != nil {
			return nil, err
		}
	}
	if _, err := st.CreateUser(ctx, "sorter@example.com", domain.UserChange{Role: domain.RoleUser, Modules: []domain.Permission{domain.LibraryView, domain.Sort, domain.Delete}}); err != nil {
		return nil, err
	}
	if err := st.Close(); err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	for _, name := range []string{"mediamanager.db", "master.key"} {
		if out[name], err = os.ReadFile(filepath.Join(dir, name)); err != nil {
			return nil, err
		}
	}
	return out, nil
})

var folders = map[string]domain.FolderRole{"downloads": domain.RoleDownload, "movies": domain.RoleMovies, "series": domain.RoleSeries, "papers": domain.RoleOther}

func newLibrary(t *testing.T) *library {
	t.Helper()
	dir := t.TempDir()
	prepared, err := blank()
	if err != nil {
		t.Fatal(err)
	}
	for name, raw := range prepared {
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(filepath.Join(dir, "mediamanager.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg, err := config.LoadStore(dir, st)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "media")
	if drive := os.Getenv("MM_TEST_DRIVE"); drive != "" {
		if root, err = os.MkdirTemp(drive, "mm-test-"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(root) })
	}
	for folder := range folders {
		if err := os.MkdirAll(filepath.Join(root, folder), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	l := &library{t: t, dir: dir, st: st, cfg: cfg, root: root, known: map[string]string{}, may: map[string]bool{}}
	users, err := st.Users(t.Context())
	if err != nil || len(users) != 1 {
		t.Fatal(users, err)
	}
	l.person = domain.UserActor(users[0])
	l.start()
	return l
}

// drop frees the space of a run that went well. A test makes thousands of them, and none is
// needed any more.
func (l *library) drop() {
	_ = l.st.Close()
	_ = os.RemoveAll(l.root)
	_ = os.RemoveAll(l.dir)
}

// start is a new process with the same database and drive.
func (l *library) start() {
	queue := tasks.New(l.st, l.cfg.Gate(), nil)
	l.Files = NewFiles(New(l.cfg), l.st, l.root, queue, nil, slog.New(slog.DiscardHandler))
	l.settle, l.drive.pauses, l.drive.patience = 0, nil, time.Millisecond
	if os.Getenv("MM_TEST_DRIVE") != "" {
		l.settle = 1200 * time.Millisecond // as long as a network drive remembers
	}
}

func (l *library) put(name string, size int) {
	l.t.Helper()
	at := filepath.Join(l.root, name)
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		l.t.Fatal(err)
	}
	text := body(name, size)
	if err := os.WriteFile(at, []byte(text), 0o644); err != nil {
		l.t.Fatal(err)
	}
	when := time.Now().Add(-time.Duration(len(l.known)+1) * time.Hour)
	if err := os.Chtimes(at, when, when); err != nil {
		l.t.Fatal(err)
	}
	l.known[name] = text
}

// usual fills the library with what most tests need.
func (l *library) usual() {
	l.put(movie, 150_000)
	l.put(sub, 90)
	l.put(sample, 9_000)
	l.put(old, 140_000)
	l.put(bystander, 40)
}

func (l *library) content() map[string]string {
	l.t.Helper()
	out := map[string]string{}
	read := func() error {
		clear(out)
		return filepath.WalkDir(l.root, func(p string, e fs.DirEntry, err error) error {
			if err != nil || !e.Type().IsRegular() || ghost(e.Name()) {
				if errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				return err
			}
			raw, err := os.ReadFile(p)
			for range 60 {
				if !errors.Is(err, unix.EINVAL) {
					break
				}
				time.Sleep(50 * time.Millisecond) // a network drive says so about a file with two names
				raw, err = os.ReadFile(p)
			}
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(l.root, p)
			out[filepath.ToSlash(rel)] = string(raw)
			return nil
		})
	}
	err := read()
	for range 100 {
		if err == nil || os.Getenv("MM_TEST_BREAK") == "" {
			break
		}
		time.Sleep(100 * time.Millisecond) // the drive is coming back
		err = read()
	}
	if err != nil {
		l.t.Fatal(err)
	}
	return out
}

// sound checks what has to be true at every single moment: nothing is lost that nobody
// agreed to lose, and no visible name stands for half a file.
func (l *library) sound(when string) {
	l.t.Helper()
	there := map[string]bool{}
	whole := map[string]bool{}
	for _, text := range l.known {
		whole[text] = true
	}
	for name, text := range l.content() {
		there[text] = true
		if !whole[text] && !Own(path.Base(name)) && (!l.reserves || !strings.HasPrefix(text, "MediaManager keeps this name free")) {
			l.t.Fatalf("%s: %s has %d bytes nobody put there", when, name, len(text))
		}
	}
	for name, text := range l.known {
		if !there[text] && !l.may[name] {
			l.t.Fatalf("%s: the content of %s is lost; there are %v", when, name, slices.Sorted(maps.Keys(l.content())))
		}
	}
}

// watch is sound after every access that can have changed something.
func (l *library) watch(when, op string, after bool) {
	l.t.Helper()
	switch op {
	case "rename", "link", "hide", "unlink", "create", "write", "close", "rmdir", "reserve", "replace":
		if after {
			l.sound(when + ", " + op)
		}
	}
}

// clean checks that nothing is left behind.
func (l *library) clean(when string) {
	l.t.Helper()
	for name := range l.content() {
		if Own(path.Base(name)) {
			l.t.Fatalf("%s: %s is left", when, name)
		}
	}
}

func (l *library) confirm(steps ...domain.Step) string {
	l.t.Helper()
	p, reason, err := l.Propose(l.t.Context(), l.person, domain.PlanSort, "1", steps)
	if err != nil || reason != "" {
		l.t.Fatal(reason, err)
	}
	if _, reason, err := l.Confirm(l.t.Context(), l.person, p.ID); err != nil || reason != "" {
		l.t.Fatal(reason, err)
	}
	return p.ID
}

func (l *library) plan(id string) domain.Plan {
	l.t.Helper()
	p, err := l.st.Plan(l.t.Context(), id)
	if err != nil {
		l.t.Fatal(err)
	}
	return p
}

func move(from, to string) domain.Step {
	return domain.Step{Kind: domain.StepMove, Source: from, Target: to, Needs: -1}
}

func remove(at string, needs int, stays ...string) domain.Step {
	s := domain.Step{Kind: domain.StepDelete, Source: at, Needs: needs}
	for _, v := range stays {
		s.Survivors = append(s.Survivors, domain.Survivor{Path: v})
	}
	return s
}

func tidy(at string) domain.Step { return domain.Step{Kind: domain.StepTidy, Source: at, Needs: -1} }

const newer = place + "/Glasshouse.2015.1080p-GRP.mkv"

type scenario struct {
	name    string
	steps   func() []domain.Step
	deletes []string
	// drive changes what the drive can do.
	drive func(op, at string) error
	want  map[string]string // where contents are in the end
}

func noRename(op, _ string) error {
	if op == "rename" {
		return errUnsupported
	}
	return nil
}

func otherDrive(op, at string) error {
	if from, to, ok := strings.Cut(at, pathPair); ok && (op == "rename" || op == "link") && strings.Split(from, "/")[0] != strings.Split(to, "/")[0] {
		return errCross
	}
	return nil
}

// noNames is a drive that can neither rename exclusively nor give a file two names.
func noNames(op, _ string) error {
	if op == "rename" || op == "link" {
		return errUnsupported
	}
	return nil
}

func plainAndOther(op, at string) error {
	if err := otherDrive(op, at); err != nil {
		return err
	}
	return noNames(op, at)
}

func bothOdd(op, at string) error {
	if err := otherDrive(op, at); err != nil {
		return err
	}
	return noRename(op, at)
}

func scenarios() []scenario {
	sorting := func() []domain.Step {
		return []domain.Step{move(movie, newer), move(sub, place+"/Glasshouse.2015.1080p-GRP.de.srt"), remove(sample, 0), tidy(entry)}
	}
	sorted := map[string]string{newer: movie, place + "/Glasshouse.2015.1080p-GRP.de.srt": sub, old: old, bystander: bystander}
	replacing := func() []domain.Step {
		return []domain.Step{move(movie, newer), remove(old, 0, newer), tidy(entry)}
	}
	replaced := map[string]string{newer: movie, bystander: bystander, sub: sub, sample: sample}
	aside := place + "/Glasshouse.2015.720p [new].mkv"
	sameName := func() []domain.Step {
		swap := move(aside, old)
		swap.Needs = 1
		return []domain.Step{move(movie, aside), remove(old, 0, aside), swap}
	}
	swapped := map[string]string{old: movie, bystander: bystander, sub: sub, sample: sample}
	all := []scenario{
		{"sort", sorting, []string{sample}, nil, sorted},
		{"sort without exclusive rename", sorting, []string{sample}, noRename, sorted},
		{"sort to another drive", sorting, []string{sample}, otherDrive, sorted},
		{"sort to another drive without exclusive rename", sorting, []string{sample}, bothOdd, sorted},
		{"sort without exclusive names", sorting, []string{sample}, noNames, sorted},
		{"sort to another drive without exclusive names", sorting, []string{sample}, plainAndOther, sorted},
		{"replace under the same name without exclusive names", sameName, []string{old}, noNames, swapped},
		{"replace", replacing, []string{old}, nil, replaced},
		{"replace from another drive", replacing, []string{old}, otherDrive, replaced},
		{"replace under the same name", sameName, []string{old}, nil, swapped},
		{"replace under the same name without exclusive rename", sameName, []string{old}, noRename, swapped},
		{"delete a version", func() []domain.Step { return []domain.Step{remove(old, -1, movie)} }, []string{old}, nil,
			map[string]string{movie: movie, bystander: bystander, sub: sub, sample: sample}},
	}
	if os.Getenv("MM_TEST_DRIVE") != "" {
		// There the drive decides which way it goes.
		all = slices.DeleteFunc(all, func(s scenario) bool { return strings.Contains(s.name, "without exclusive rename") })
	}
	return all
}

type crash struct{}

// attempt runs what is left of a plan and reports whether the process survived.
func (l *library) attempt(id string) (err error, crashed bool) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(crash); !ok {
				panic(r)
			}
			crashed = true
		}
	}()
	return l.run(context.Background(), id), false
}

// Every access to the drive and every note in the journal is a place where something can
// go wrong. With MM_TEST_EVERY=1 all of them are tried, in every way, as CI does in a job
// of its own; otherwise every twentieth, starting anywhere.
func TestInterruptionsAtEveryStepLoseNothing(t *testing.T) {
	broken := []struct {
		name  string
		err   error // nil is a crash
		after bool  // the drive did it, but the answer got lost
		calls int   // how many accesses in a row
	}{
		{"crash before", nil, false, 1},
		{"crash after", nil, true, 1},
		{"error before", unix.EIO, false, 1},
		{"error although it happened", unix.EIO, true, 1},
		{"no answer although it happened", unix.ETIMEDOUT, true, 1},
		{"drive gone for a while", unix.EHOSTDOWN, false, 7},
		{"answers lost for a while", unix.ECONNRESET, true, 4},
	}
	for _, sc := range scenarios() {
		t.Run(sc.name, func(t *testing.T) {
			t.Parallel()
			// First without trouble, to know how many places there are.
			total := 0
			clean := newLibrary(t)
			clean.usual()
			clean.reserves = strings.Contains(sc.name, "without exclusive names")
			id := clean.confirm(sc.steps()...)
			for _, name := range sc.deletes {
				clean.may[name] = true
			}
			clean.drive.fault = func(op, at string, after bool) error {
				total++
				clean.watch(op, op, after)
				if !after && sc.drive != nil {
					return sc.drive(op, at)
				}
				return nil
			}
			if err, _ := clean.attempt(id); err != nil {
				t.Fatal(err)
			}
			check := func(l *library, when string) {
				l.sound(when)
				l.clean(when)
				got := l.content()
				if len(got) != len(sc.want) {
					t.Fatalf("%s: there are %v", when, slices.Sorted(maps.Keys(got)))
				}
				for at, from := range sc.want {
					if got[at] != l.known[from] {
						t.Fatalf("%s: %s is not what was %s", when, at, from)
					}
				}
			}
			check(clean, "without trouble")
			if p := clean.plan(id); p.State != domain.PlanDone {
				t.Fatalf("%+v", p)
			}
			step := 20
			if os.Getenv("MM_TEST_EVERY") != "" {
				step = 1
			} else if os.Getenv("MM_TEST_DRIVE") != "" {
				step = max(1, total/2) // the runner waits there again and again until the system forgets
			}
			for _, b := range broken {
				for at := 1 + rand.IntN(step); at <= total; at += step {
					when := fmt.Sprintf("%s at access %d of %d", b.name, at, total)
					l := newLibrary(t)
					l.usual()
					l.reserves = clean.reserves
					id := l.confirm(sc.steps()...)
					for _, name := range sc.deletes {
						l.may[name] = true
					}
					n := 0
					fault := func(op, place string, after bool) error {
						n++
						l.watch(when, op, after)
						if n >= at && n < at+b.calls && (b.after == after || b.calls > 1) && op != "save" || (n == at && b.err == nil) {
							if b.err == nil {
								panic(crash{})
							}
							return b.err
						}
						if !after && sc.drive != nil {
							return sc.drive(op, place)
						}
						return nil
					}
					l.drive.fault = fault
					for tries := 0; ; tries++ {
						if tries > 20 {
							t.Fatalf("%s: it never ends, %+v", when, l.plan(id))
						}
						err, crashed := l.attempt(id)
						l.sound(when)
						if crashed {
							l.start()
							l.drive.fault = fault
							continue
						}
						if err == nil {
							break
						}
						if !tasks.Waits(err) {
							t.Fatalf("%s: %v", when, err)
						}
					}
					if p := l.plan(id); p.State != domain.PlanDone {
						t.Fatalf("%s: %s, %+v", when, p.State, p.Steps)
					}
					check(l, when)
					l.drop()
				}
			}
		})
	}
}

// Another program works in the same folders, the connection breaks and the process dies,
// all at random. Whatever existed still exists, unless it was confirmed to go.
func TestNothingIsEverLost(t *testing.T) {
	runs := 400
	if testing.Short() || os.Getenv("MM_TEST_DRIVE") != "" {
		runs = 20
	}
	seed := uint64(time.Now().UnixNano())
	if v := os.Getenv("MM_TEST_SEED"); v != "" {
		_, _ = fmt.Sscan(v, &seed)
	}
	for run := range runs {
		name := fmt.Sprintf("MM_TEST_SEED=%d", seed+uint64(run))
		rnd := rand.New(rand.NewPCG(seed+uint64(run), 7))
		l := newLibrary(t)
		var files []string
		for i := range 3 + rnd.IntN(5) {
			at := fmt.Sprintf("downloads/Entry %d/File %d.mkv", rnd.IntN(3), i)
			if rnd.IntN(3) == 0 {
				at = fmt.Sprintf("movies/Title %d (2015)/File %d.mkv", rnd.IntN(3), i)
			}
			l.put(at, 1+rnd.IntN(150_000))
			files = append(files, at)
		}
		target := func() string {
			return fmt.Sprintf("movies/Title %d (2015)/%s %d.mkv", rnd.IntN(4), []string{"File", "FILE"}[rnd.IntN(2)], rnd.IntN(9))
		}
		var steps []domain.Step
		for _, at := range files {
			switch rnd.IntN(4) {
			case 0:
				var stays []string
				for _, o := range files {
					if o != at && rnd.IntN(2) == 0 {
						stays = append(stays, o)
					}
				}
				if len(stays) > 0 || strings.HasPrefix(at, "downloads/") {
					steps = append(steps, remove(at, -1, stays...))
				}
			case 1, 2:
				if strings.HasPrefix(at, "downloads/") {
					steps = append(steps, move(at, target()))
				}
			}
		}
		steps = append(steps, tidy("downloads/Entry 1"))
		crossing, exclusive := rnd.IntN(4) == 0, rnd.IntN(4) != 0
		p, _, err := l.Propose(t.Context(), l.person, domain.PlanSort, "", steps)
		if errors.Is(err, ErrPlan) {
			continue // two files to the same place, or what has to stay would go
		}
		if err != nil {
			t.Fatal(name, err)
		}
		for _, s := range p.Steps {
			if s.Kind == domain.StepDelete {
				l.may[s.Source] = true
			}
		}
		if _, _, err := l.Confirm(t.Context(), l.person, p.ID); err != nil {
			t.Fatal(name, err)
		}
		trouble := 25
		others := 0
		var journal []string
		fault := func(op, at string, after bool) error {
			journal = append(journal, fmt.Sprint(op, " ", at, " ", after))
			l.watch(name, op, after)
			if trouble > 0 && rnd.IntN(12) == 0 {
				trouble--
				switch rnd.IntN(5) {
				case 0:
					panic(crash{})
				case 1:
					if op != "save" {
						return unix.EIO
					}
				case 2:
					if op != "save" {
						return unix.ETIMEDOUT
					}
				default:
					// Another program moves or adds files, wherever it likes.
					others++
					there := l.content()
					names := slices.DeleteFunc(slices.Sorted(maps.Keys(there)), func(n string) bool { return Own(path.Base(n)) })
					if len(names) == 0 {
						break
					}
					from := names[rnd.IntN(len(names))]
					to := target()
					if rnd.IntN(2) == 0 {
						to = from + " moved"
					}
					if _, err := os.Lstat(filepath.Join(l.root, to)); err == nil {
						break
					}
					_ = os.MkdirAll(filepath.Join(l.root, path.Dir(to)), 0o755)
					if rnd.IntN(3) == 0 {
						key := fmt.Sprintf("something else %d", others)
						l.known[key] = body(key, 1+rnd.IntN(3000))
						if err := os.WriteFile(filepath.Join(l.root, to), []byte(l.known[key]), 0o644); err != nil {
							t.Fatal(name, err)
						}
					} else if err := os.Rename(filepath.Join(l.root, from), filepath.Join(l.root, to)); err != nil {
						t.Fatal(name, err)
					}
					journal = append(journal, fmt.Sprint("another program: ", from, " to ", to))
				}
			}
			if !after && crossing {
				if err := otherDrive(op, at); err != nil {
					return err
				}
			}
			if !after && !exclusive {
				return noRename(op, at)
			}
			return nil
		}
		l.drive.fault = fault
		for tries := 0; ; tries++ {
			err, crashed := l.attempt(p.ID)
			if crashed {
				l.start()
				l.drive.fault = fault
				continue
			}
			if err == nil {
				break
			}
			if !tasks.Waits(err) || tries > 60 {
				t.Fatal(name, err, strings.Join(journal, "\n"))
			}
		}
		l.sound(name)
		l.clean(name)
		// What is recorded as deleted is gone, and what is recorded as moved arrived.
		left := map[string]bool{}
		for _, text := range l.content() {
			left[text] = true
		}
		for _, s := range l.plan(p.ID).Steps {
			if s.Kind == domain.StepDelete && s.State == domain.StepDone && left[l.known[s.Source]] {
				t.Fatalf("%s: %s counts as deleted but is there\n%s", name, s.Source, strings.Join(journal, "\n"))
			}
			if s.Kind == domain.StepDelete && s.State == domain.StepFailed && s.Problem != domain.StopGone && !left[l.known[s.Source]] {
				t.Fatalf("%s: %s counts as kept but is gone: %+v\n%s", name, s.Source, s, strings.Join(journal, "\n"))
			}
		}
		l.drop()
	}
}

// Between looking and acting, anything can happen.
func TestRaces(t *testing.T) {
	write := func(l *library, at string) { l.put(at, 77) }
	for _, c := range []struct {
		name    string
		steps   []domain.Step
		on      string // operation before which it happens
		do      func(*library)
		problem string
	}{
		{"the target appears", []domain.Step{move(movie, newer)}, "rename", func(l *library) { write(l, newer) }, domain.StopExists},
		{"the target appears in other letters", []domain.Step{move(movie, newer)}, "save", func(l *library) { write(l, place+"/GLASSHOUSE.2015.1080P-grp.mkv") }, domain.StopExists},
		{"the source is written to", []domain.Step{move(movie, "movies/New (2015)/a.mkv")}, "mkdir", func(l *library) {
			delete(l.known, movie)
			l.put(movie, 150_001)
		}, domain.StopChanged},
		{"the source disappears", []domain.Step{move(movie, "movies/New (2015)/a.mkv")}, "mkdir", func(l *library) {
			if err := os.Rename(filepath.Join(l.root, movie), filepath.Join(l.root, "movies/elsewhere.mkv")); err != nil {
				t.Fatal(err)
			}
		}, domain.StopGone},
		{"what is deleted is replaced", []domain.Step{remove(old, -1, movie)}, "rename", func(l *library) {
			l.may[old] = true // by the other program
			l.known["later"] = body("later", 140_000)
			if err := os.WriteFile(filepath.Join(l.root, old), []byte(l.known["later"]), 0o644); err != nil {
				t.Fatal(err)
			}
		}, domain.StopChanged},
		{"the replacement disappears at the last moment", []domain.Step{remove(old, -1, movie)}, "rename", func(l *library) {
			l.may[movie] = true // by the other program
			if err := os.Remove(filepath.Join(l.root, movie)); err != nil {
				t.Fatal(err)
			}
		}, domain.StopLast},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newLibrary(t)
			l.usual()
			id := l.confirm(c.steps...)
			done := false
			l.drive.fault = func(op, _ string, after bool) error {
				if !done && !after && op == c.on {
					done = true
					c.do(l)
				}
				return nil
			}
			if err, _ := l.attempt(id); err != nil {
				t.Fatal(err)
			}
			l.drive.fault = nil
			l.sound(c.name)
			l.clean(c.name)
			if s := l.plan(id).Steps[0]; s.Problem != c.problem {
				t.Fatalf("%+v", s)
			}
		})
	}
}

// The same directory can be reachable twice. Then the file that is to stay is the one
// that is deleted.
func TestTwoPathsToTheSameFile(t *testing.T) {
	l := newLibrary(t)
	l.usual()
	twin := "movies/Second name/twin.mkv"
	if err := os.MkdirAll(filepath.Join(l.root, path.Dir(twin)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(l.root, old), filepath.Join(l.root, twin)); err != nil {
		t.Skip(err)
	}
	id := l.confirm(remove(old, -1, twin))
	l.drive.fault = func(op, at string, after bool) error {
		if from, to, _ := strings.Cut(at, pathPair); (op == "rename" || op == "hide") && after {
			// What a second mount of the same directory would do.
			switch {
			case from == old:
				return os.Rename(filepath.Join(l.root, twin), filepath.Join(l.root, twin+".away"))
			case to == old:
				return os.Rename(filepath.Join(l.root, twin+".away"), filepath.Join(l.root, twin))
			}
		}
		return nil
	}
	if err, _ := l.attempt(id); err != nil {
		t.Fatal(err)
	}
	if s := l.plan(id).Steps[0]; s.State != domain.StepFailed || s.Problem != domain.StopLast {
		t.Fatalf("%+v", s)
	}
	if got := l.content(); got[old] != l.known[old] {
		t.Fatal("the last version is gone")
	}
}

// The connection to a real network drive breaks. MM_TEST_BREAK is a command that breaks it
// for a moment, see scripts/network-drive-test.sh.
func TestTheConnectionBreaks(t *testing.T) {
	command := os.Getenv("MM_TEST_BREAK")
	if command == "" {
		t.Skip("needs a network drive")
	}
	for _, sc := range scenarios() {
		t.Run(sc.name, func(t *testing.T) {
			total, l := 0, newLibrary(t)
			l.usual()
			count := l.confirm(sc.steps()...)
			l.drive.fault = func(op, at string, after bool) error {
				total++
				if !after && sc.drive != nil {
					return sc.drive(op, at)
				}
				return nil
			}
			if err, _ := l.attempt(count); err != nil {
				t.Fatal(err)
			}
			for range 4 {
				at := 1 + rand.IntN(total)
				l := newLibrary(t)
				l.usual()
				l.reserves = strings.Contains(sc.name, "without exclusive names")
				id := l.confirm(sc.steps()...)
				for _, name := range sc.deletes {
					l.may[name] = true
				}
				n, broken := 0, ""
				l.drive.fault = func(op, place string, after bool) error {
					if n++; n == at {
						broken = fmt.Sprintf("%s %s (%d of %d, after: %v)", op, place, n, total, after)
						if out, err := exec.Command("sh", "-c", command).CombinedOutput(); err != nil {
							t.Errorf("%s: %v", out, err)
						}
					}
					if !after && sc.drive != nil {
						return sc.drive(op, place)
					}
					return nil
				}
				err, deadline := error(nil), time.Now().Add(2*time.Minute)
				for {
					if err, _ = l.attempt(id); err == nil || !tasks.Waits(err) || time.Now().After(deadline) {
						break
					}
					time.Sleep(200 * time.Millisecond)
				}
				t.Log(broken)
				if p := l.plan(id); err != nil || p.State != domain.PlanDone {
					t.Fatalf("%s: %v %+v", broken, err, p)
				}
				l.sound(broken)
				l.clean(broken)
				got := l.content()
				for place, from := range sc.want {
					if got[place] != l.known[from] {
						t.Fatalf("%s: %s is not what was %s", broken, place, from)
					}
				}
			}
		})
	}
}

func TestPlansThatAreRefused(t *testing.T) {
	l := newLibrary(t)
	l.usual()
	l.put("papers/letter.txt", 20)
	if err := os.Symlink(filepath.Join(l.root, "papers"), filepath.Join(l.root, "downloads", "link")); err != nil {
		t.Log(err) // then the names are just missing
	}
	if err := os.Symlink(filepath.Join(l.root, "papers/letter.txt"), filepath.Join(l.root, "downloads", "letter.mkv")); err != nil {
		t.Log(err)
	}
	for name, steps := range map[string][]domain.Step{
		"nothing":                          {},
		"upwards":                          {move("downloads/../papers/letter.txt", place+"/x.txt")},
		"an absolute path":                 {move("/etc/hosts", place+"/x.txt")},
		"out of the root":                  {move(movie, "movies/../../x.mkv")},
		"from another folder":              {move("papers/letter.txt", place+"/x.txt")},
		"into another folder":              {move(movie, "papers/x.mkv")},
		"into the download folder":         {move(movie, "downloads/x.mkv")},
		"over the folder itself":           {move(movie, "movies")},
		"a folder in other letters":        {move(movie, "MOVIES/x.mkv")},
		"across the library":               {move(old, "series/x.mkv")},
		"through a link":                   {move("downloads/link/letter.txt", place+"/x.txt")},
		"a link":                           {move("downloads/letter.mkv", place+"/x.mkv")},
		"a directory":                      {move(entry, place+"/x")},
		"two files to one place":           {move(movie, newer), move(sample, place+"/GLASSHOUSE.2015.1080p-GRP.MKV")},
		"what was just moved":              {move(movie, newer), remove(newer, -1, old)},
		"one file twice":                   {move(movie, newer), remove(movie, -1)},
		"the library without a rest":       {remove(old, -1)},
		"what has to stay":                 {remove(old, -1, movie), remove(movie, -1)},
		"itself as the rest":               {remove(old, -1, old)},
		"something of ours":                {move(movie, place+"/.mm-x.old")},
		"a step that comes later":          {remove(sample, 1), move(movie, newer)},
		"a missing file":                   {remove("downloads/none.mkv", -1)},
		"a rule although a person decides": {{Kind: domain.StepDelete, Source: sample, Needs: -1, Rule: "sample"}},
	} {
		if _, _, err := l.Propose(t.Context(), l.person, domain.PlanSort, "", steps); !errors.Is(err, ErrPlan) && !errors.Is(err, ErrStale) && !errors.Is(err, disk.ErrLink) {
			t.Errorf("%s: %v", name, err)
		}
	}
	l.sound("refused")
}

// Files only move inside the library if a person gives the directory of a title another name.
func TestOnlyThePlaceOfATitleChanges(t *testing.T) {
	l := newLibrary(t)
	l.usual()
	ref, aside := domain.RefTitle+"movie/1", "movies/Another Name (2015)"
	name := old[strings.LastIndex(old, "/")+1:]
	for what, c := range map[string]struct {
		actor domain.Actor
		kind  domain.PlanKind
		ref   string
		step  domain.Step
	}{
		"without the reason":    {l.person, domain.PlanSort, "1", move(old, aside+"/"+name)},
		"another kind of plan":  {l.person, domain.PlanVersions, ref, move(old, aside+"/"+name)},
		"by itself":             {domain.SystemActor(), domain.PlanSort, ref, move(old, aside+"/"+name)},
		"another name":          {l.person, domain.PlanSort, ref, move(old, aside+"/other.mkv")},
		"another folder":        {l.person, domain.PlanSort, ref, move(old, "series/Another Name/"+name)},
		"out of the library":    {l.person, domain.PlanSort, ref, move(old, "downloads/"+name)},
		"upwards":               {l.person, domain.PlanSort, ref, move(old, "movies/../papers/"+name)},
		"a deletion on the way": {l.person, domain.PlanSort, ref, remove(old, -1)},
	} {
		if _, _, err := l.Propose(t.Context(), c.actor, c.kind, c.ref, []domain.Step{c.step}); !errors.Is(err, ErrPlan) && !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if _, reason, err := l.Propose(t.Context(), l.person, domain.PlanSort, ref, []domain.Step{move(old, aside+"/"+name)}); err != nil || reason != "" {
		t.Errorf("%q, %v", reason, err)
	}
	l.sound("refused")
}

// The application itself may only delete what is certainly worth nothing, and only after
// what it came with is safe.
func TestWhatMayBeDeletedWithoutAPerson(t *testing.T) {
	l := newLibrary(t)
	l.usual()
	episode := entry + "/Neon.Harbour.S01E02.mkv"
	archive := entry + "/extras.rar"
	big := entry + "/Sample/big-sample.mkv"
	l.put(episode, 9_000)
	l.put(archive, 900)
	l.put(big, 100_000)
	l.put(entry+"/note.txt", 90)
	auto := func(at, rule string, needs int, stays ...string) []domain.Step {
		s := remove(at, needs, stays...)
		s.Rule = rule
		if rule == "sample" {
			s.Note.Tech = &domain.Technical{Duration: 60}
		}
		return []domain.Step{move(movie, newer), s}
	}
	system := domain.SystemActor()
	for name, c := range map[string]struct {
		steps []domain.Step
		ok    bool
	}{
		"a sample":                     {auto(sample, "sample", 0, newer), true},
		"a note":                       {auto(entry+"/note.txt", "junk", 0, newer), true},
		"another rule":                 {auto(sample, "junk", 0, newer), false},
		"no rule":                      {auto(sample, "", 0, newer), false},
		"an episode":                   {auto(episode, "sample", 0, newer), false},
		"an archive":                   {auto(archive, "junk", 0, newer), false},
		"a sample as large as a movie": {auto(big, "sample", 0, newer), false},
		"nothing that is safe":         {auto(sample, "sample", 0), false},
		"before anything is safe":      {auto(sample, "sample", -1, newer), false},
		"because of an older file":     {auto(sample, "sample", 0, old), false},
		"from the library":             {auto(old, "sample", 0, newer), false},
	} {
		_, _, err := l.Propose(t.Context(), system, domain.PlanSort, "", c.steps)
		if (err == nil) != c.ok || (!c.ok && !errors.Is(err, ErrPlan)) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The movie does not arrive, so the sample stays.
	p, _, err := l.Propose(t.Context(), system, domain.PlanSort, "", auto(sample, "sample", 0, newer))
	if err != nil {
		t.Fatal(err)
	}
	l.put(newer, 50)
	if _, _, err := l.Confirm(t.Context(), system, p.ID); err != nil {
		t.Fatal(err)
	}
	if err, _ := l.attempt(p.ID); err != nil {
		t.Fatal(err)
	}
	if got := l.plan(p.ID); got.State != domain.PlanFailed || got.Steps[1].Problem != domain.StopNeeds {
		t.Fatalf("%+v", got)
	}
	l.sound("the movie did not arrive")
}

// Who may do what is decided when it is shown, when it is confirmed and once more when
// it happens.
func TestPermissionsAndModesApplyUntilTheLastMoment(t *testing.T) {
	l := newLibrary(t)
	l.usual()
	before := l.content()
	safety := func(s config.SafetySettings) {
		if _, err := l.cfg.UpdateGlobals(func(c *config.Settings) error { c.Safety = s; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	same := func(when string) {
		t.Helper()
		if !maps.Equal(before, l.content()) {
			t.Fatalf("%s: something changed", when)
		}
	}
	safety(config.SafetySettings{WhatIf: true, LoadInPreview: true})
	p, reason, err := l.Propose(t.Context(), l.person, domain.PlanSort, "", []domain.Step{move(movie, newer)})
	if err != nil || reason != WhatIf {
		t.Fatal(reason, err)
	}
	if _, reason, err = l.Confirm(t.Context(), l.person, p.ID); err != nil || reason != WhatIf {
		t.Fatal(reason, err)
	}
	if err, _ := l.attempt(p.ID); err != nil {
		t.Fatal(err)
	}
	same("preview mode")
	safety(config.SafetySettings{})
	if _, _, err := l.Confirm(t.Context(), domain.SystemActor(), p.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("somebody else confirmed it: %v", err)
	}
	if _, _, err := l.Confirm(t.Context(), l.person, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.Confirm(t.Context(), l.person, p.ID); !errors.Is(err, ErrStale) {
		t.Fatalf("confirmed twice: %v", err)
	}
	safety(config.SafetySettings{WhatIf: true})
	if err, _ := l.attempt(p.ID); !tasks.Waits(err) {
		t.Fatal(err)
	}
	same("preview mode after the confirmation")
	if got := l.plan(p.ID); got.State != domain.PlanConfirmed || got.Problem != domain.StopWhatIf {
		t.Fatalf("%+v", got)
	}
	safety(config.SafetySettings{})
	if err := l.st.UpdateUser(t.Context(), l.person.UserID, domain.UserChange{Disabled: true}); err != nil {
		t.Fatal(err)
	}
	if err, _ := l.attempt(p.ID); err != nil {
		t.Fatal(err)
	}
	same("the account was disabled")
	if got := l.plan(p.ID); got.State != domain.PlanFailed || got.Steps[0].Problem != domain.StopRights {
		t.Fatalf("%+v", got)
	}
}

func TestStrangeNames(t *testing.T) {
	long := strings.Repeat("ä", 110) // 220 bytes
	for _, name := range []string{"Who: is it? \"you\" <now> | * then.mkv", "trailing dot..mkv", " leading space.mkv", "CON.mkv", long + ".mkv", "-rf.mkv", "$(touch x).mkv", "new\nline.mkv"} {
		l := newLibrary(t)
		from := entry + "/" + name
		at := filepath.Join(l.root, from)
		_ = os.MkdirAll(filepath.Dir(at), 0o755)
		if err := os.WriteFile(at, []byte("content"), 0o644); err != nil {
			t.Logf("%q: %v", name, err)
			continue // this drive does not have such names
		}
		l.known[from] = "content"
		id := l.confirm(move(from, place+"/"+name), tidy(entry))
		if err, _ := l.attempt(id); err != nil {
			t.Fatal(err)
		}
		if p := l.plan(id); p.State != domain.PlanDone {
			t.Errorf("%q: %+v", name, p)
		}
		// Not from a list: some servers show other names than they accept.
		if raw, err := os.ReadFile(filepath.Join(l.root, place, name)); err != nil || string(raw) != "content" {
			t.Errorf("%q: %q, %v", name, raw, err)
		}
	}
	l := newLibrary(t)
	l.usual()
	id := l.confirm(move(movie, place+"/"+strings.Repeat("x", 300)+".mkv"))
	if err, _ := l.attempt(id); err != nil {
		t.Fatal(err)
	}
	if s := l.plan(id).Steps[0]; s.State != domain.StepFailed || s.Problem != domain.StopName {
		t.Errorf("%+v", s)
	}
	l.sound("a name that is too long")
	l.clean("a name that is too long")
}

func TestOnlyEmptyDirectoriesDisappear(t *testing.T) {
	l := newLibrary(t)
	l.put(entry+"/a/b/kept.txt", 10)
	for _, dir := range []string{"/a/empty/deep", "/x/y/z"} {
		if err := os.MkdirAll(filepath.Join(l.root, entry+dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// A file that arrives after the directory was found to be empty.
	l.drive.fault = func(op, at string, after bool) error {
		if op == "rmdir" && !after && at == entry+"/x/y/z" {
			l.put(entry+"/x/y/z/late.mkv", 30)
		}
		return nil
	}
	id := l.confirm(tidy(entry))
	if err, _ := l.attempt(id); err != nil {
		t.Fatal(err)
	}
	l.sound("tidy")
	if _, err := os.Stat(filepath.Join(l.root, entry, "a/empty")); !errors.Is(err, fs.ErrNotExist) {
		t.Error("an empty directory is left")
	}
}

// A file that has to be given back gets a visible name, however long its own is.
func TestGivingBackUnderAnotherName(t *testing.T) {
	for _, name := range []string{"x." + strings.Repeat("e", 230), strings.Repeat("ü", 120) + ".mkv", strings.Repeat("n", 240)} {
		l := newLibrary(t)
		l.put(movie, 150_000)
		at := entry + "/" + name
		l.put(at, 900)
		id := l.confirm(remove(at, -1, movie))
		did := false
		l.drive.fault = func(op, place string, after bool) error {
			if !did && (op == "rename" || op == "hide") && after {
				did = true
				l.may[movie] = true // by another program, which also takes the name
				if err := os.Remove(filepath.Join(l.root, movie)); err != nil {
					t.Fatal(err)
				}
				l.known["taken"] = "somebody else"
				if err := os.WriteFile(filepath.Join(l.root, at), []byte("somebody else"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			return nil
		}
		if err, _ := l.attempt(id); err != nil {
			t.Fatal(name, err)
		}
		l.sound(name)
		l.clean(name)
		if p := l.plan(id); p.State != domain.PlanFailed || len(l.content()) != 2 {
			t.Fatalf("%s: %+v", name, p)
		}
	}
}

// Another program creates a file of the same name at the same moment. Whoever is first,
// both files exist afterwards.
func TestNobodyIsOverwritten(t *testing.T) {
	l := newLibrary(t)
	moved := 0
	files := 150
	if os.Getenv("MM_TEST_DRIVE") != "" {
		files = 25
	}
	for i := range files {
		from, to := fmt.Sprintf("downloads/File %d.mkv", i), fmt.Sprintf("movies/File %d.mkv", i)
		l.put(from, 2000)
		id := l.confirm(move(from, to))
		longest := 300
		if os.Getenv("MM_TEST_DRIVE") != "" {
			longest = 8000
		}
		pause := time.Duration(rand.IntN(longest)) * time.Microsecond
		var once sync.Once
		theirs := make(chan bool, 1)
		l.drive.fault = func(op, _ string, after bool) error {
			if (op == "rename" || op == "link" || op == "reserve") && !after {
				once.Do(func() {
					go func() {
						time.Sleep(pause)
						f, err := os.OpenFile(filepath.Join(l.root, to), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
						if err == nil {
							_, _ = f.WriteString("theirs")
							err = f.Close()
						}
						theirs <- err == nil
					}()
				})
			}
			return nil
		}
		for l.plan(id).State == domain.PlanConfirmed {
			if err, _ := l.attempt(id); err != nil && !tasks.Waits(err) {
				t.Fatal(err)
			}
		}
		made, done := <-theirs, l.plan(id).State == domain.PlanDone
		raw, err := os.ReadFile(filepath.Join(l.root, to))
		_, still := os.Stat(filepath.Join(l.root, from))
		switch {
		case err != nil:
			t.Fatal(err)
		case made == done:
			t.Fatalf("%d: created by the other program: %v, moved: %v", i, made, done)
		case done && string(raw) != l.known[from], made && string(raw) != "theirs", made && still != nil:
			t.Fatalf("%d: a file is lost", i)
		case done:
			moved++
		}
	}
	t.Logf("%d of %d moved", moved, files)
}

// losing is a deletion that finds out at the last moment that the file has to stay.
func losing(t *testing.T) (*library, string) {
	t.Helper()
	l := newLibrary(t)
	l.usual()
	id := l.confirm(remove(old, -1, movie))
	gone := false
	l.drive.fault = func(op, _ string, after bool) error {
		if op == "unlink" || op == "rename" || op == "hide" {
			if after && !gone {
				gone = true
				l.may[movie] = true // by another program
				return os.Remove(filepath.Join(l.root, movie))
			}
		}
		return nil
	}
	return l, id
}

func (l *library) finish(id string) {
	l.t.Helper()
	for l.plan(id).State == domain.PlanConfirmed {
		if err, _ := l.attempt(id); err != nil && !tasks.Waits(err) {
			l.t.Fatal(err)
		}
	}
}

// A file that was about to be deleted and has to stay never keeps the name only the
// journal knows.
func TestAFileIsAlwaysGivenBack(t *testing.T) {
	t.Run("while another program uses it", func(t *testing.T) {
		l, id := losing(t)
		first, busy := l.drive.fault, 5
		l.drive.fault = func(op, at string, after bool) error {
			if from, _, _ := strings.Cut(at, pathPair); !after && op != "unlink" && strings.Contains(at, pathPair) && Own(path.Base(from)) && busy > 0 {
				busy--
				return unix.EBUSY
			}
			return first(op, at, after)
		}
		l.finish(id)
		l.sound("busy")
		l.clean("busy")
	})
	t.Run("although the folder is none any more", func(t *testing.T) {
		l, id := losing(t)
		first, broken := l.drive.fault, false
		l.drive.fault = func(op, at string, after bool) error {
			if err := first(op, at, after); err != nil || broken {
				return errors.Join(err, unix.EIO)
			}
			broken = (op == "rename" || op == "hide") && after
			return nil
		}
		if err, _ := l.attempt(id); !tasks.Waits(err) {
			t.Fatal(err)
		}
		if busy, err := l.st.FilesOnTheWay(t.Context(), "movies"); err != nil || !busy {
			t.Fatal("the folder could be given up", err)
		}
		if err := l.st.RemoveFolder(t.Context(), l.folder("movies")); err != nil {
			t.Fatal(err)
		}
		l.drive.fault = nil
		l.finish(id)
		l.sound("folder removed")
		l.clean("folder removed")
	})
	t.Run("after its directory was renamed", func(t *testing.T) {
		l, id := losing(t)
		first, did := l.drive.fault, false
		l.drive.fault = func(op, at string, after bool) error {
			err := first(op, at, after)
			if (op == "rename" || op == "hide") && after && !did {
				did = true
				return os.Rename(filepath.Join(l.root, place), filepath.Join(l.root, "movies/Elsewhere"))
			}
			return err
		}
		if err, _ := l.attempt(id); !tasks.Waits(err) {
			t.Fatal("another directory was taken for the one it began in", err)
		}
		l.now = func() time.Time { return time.Now().Add(strandedFor + time.Hour) }
		l.finish(id)
		l.drive.fault = nil
		l.sound("directory renamed")
		var strays []store.Stray
		for name := range l.content() {
			if original, ok := Stray(path.Base(name)); ok {
				if original != path.Base(old) {
					t.Errorf("the name is lost: %s", name)
				}
				strays = append(strays, store.Stray{Path: name, Size: 1})
			}
		}
		if len(strays) != 1 {
			t.Fatal(strays)
		}
		if err := l.st.SetStrays(t.Context(), l.folder("movies"), strays); err != nil {
			t.Fatal(err)
		}
		if reason, err := l.GiveBack(t.Context(), l.person, strays[0].Path); err != nil || reason != "" {
			t.Fatal(reason, err)
		}
		l.sound("given back")
		l.clean("given back")
		if list, err := l.Strays(t.Context(), l.person); err != nil || len(list) != 0 {
			t.Fatal(list, err)
		}
	})
}

func (l *library) folder(at string) int64 {
	l.t.Helper()
	folders, err := l.st.Folders(l.t.Context())
	if err != nil {
		l.t.Fatal(err)
	}
	return folders[slices.IndexFunc(folders, func(f domain.Folder) bool { return f.Path == at })].ID
}

// Without a person only what came with the video goes, and only once everything arrived.
func TestRemaindersOfOthersStay(t *testing.T) {
	l := newLibrary(t)
	second := entry + "/Glasshouse.2015.Part.Two.mkv"
	for name, size := range map[string]int{"downloads/films/Glasshouse.2015.mkv": 90_000, "downloads/films/Novel/chapter.txt": 90, "downloads/films/list.txt": 80, movie: 95_000, second: 91_000, entry + "/note.txt": 70} {
		l.put(name, size)
	}
	system := domain.SystemActor()
	rest := func(at string, needs int, stays ...string) domain.Step {
		s := remove(at, needs, stays...)
		s.Rule = "junk"
		return s
	}
	for _, at := range []string{"downloads/films/Novel/chapter.txt", "downloads/films/list.txt"} {
		_, _, err := l.Propose(t.Context(), system, domain.PlanSort, "", []domain.Step{move("downloads/films/Glasshouse.2015.mkv", place+"/a.mkv"), rest(at, 0, place+"/a.mkv")})
		if !errors.Is(err, ErrPlan) {
			t.Errorf("%s: %v", at, err)
		}
	}
	p, _, err := l.Propose(t.Context(), system, domain.PlanSort, "", []domain.Step{move(movie, newer), move(second, place+"/b.mkv"), rest(entry+"/note.txt", 0, newer, place+"/b.mkv")})
	if err != nil {
		t.Fatal(err)
	}
	delete(l.known, second)
	l.put(second, 91_001)
	if _, _, err := l.Confirm(t.Context(), system, p.ID); err != nil {
		t.Fatal(err)
	}
	l.finish(p.ID)
	if got := l.plan(p.ID); got.Steps[0].State != domain.StepDone || got.Steps[2].Problem != domain.StopNeeds {
		t.Fatalf("%+v", got.Steps)
	}
	l.sound("one of two arrived")
}

func TestNamesThatOnlyLookLikeOurs(t *testing.T) {
	for _, name := range []string{".mm-" + strings.Repeat("x", 236) + ".a.mkv.old", ".mm-x.a.mkv.old", ".mm-abcdefghijkl-0.old", ".mm-abcdefghijkl-0..old", "a.mkv.old"} {
		if original, ok := Stray(name); ok {
			t.Errorf("%s: %q", name, original)
		}
	}
	if got := beside("a/"+strings.Repeat("e", 9), strings.Repeat("x", 300)); got == "" {
		t.Error("no name")
	}
	if original, ok := Stray(asideName("abcdefghijkl-0", "Glasshouse (2015).mkv")); !ok || original != "Glasshouse (2015).mkv" {
		t.Error(original, ok)
	}
}

// Drives without exclusive names: a file of another program at the target is never
// touched, however empty it is.
func TestTakingANameTouchesNothingOfOthers(t *testing.T) {
	for _, text := range []string{"", "something"} {
		l := newLibrary(t)
		l.usual()
		l.reserves = true
		id := l.confirm(move(movie, newer))
		l.drive.fault = func(op, at string, after bool) error {
			if op == "reserve" && !after {
				return errors.Join(os.WriteFile(filepath.Join(l.root, newer), []byte(text), 0o644), noNames(op, at))
			}
			return noNames(op, at)
		}
		l.known["theirs"] = text
		l.finish(id)
		if got := l.content(); got[newer] != text || got[movie] != l.known[movie] {
			t.Fatalf("%q: %d bytes at the target", text, len(got[newer]))
		}
		if s := l.plan(id).Steps[0]; s.Problem != domain.StopExists {
			t.Fatalf("%+v", s)
		}
		l.clean(text)
	}
	// What was reserved is written to by somebody else.
	l := newLibrary(t)
	l.usual()
	l.reserves = true
	id := l.confirm(move(movie, newer))
	l.known["theirs"] = "somebody else"
	l.drive.fault = func(op, at string, after bool) error {
		if op == "reserve" && after {
			return os.WriteFile(filepath.Join(l.root, newer), []byte("somebody else"), 0o644)
		}
		return noNames(op, at)
	}
	l.finish(id)
	l.sound("written to")
	l.clean("written to")
	if got := l.content(); got[newer] != "somebody else" {
		t.Fatal(got[newer])
	}
}

// A program that still has a file open writes to it at the last moment. Then it is not the
// file any more that was to go.
func TestWhatIsWrittenAtTheLastMomentStays(t *testing.T) {
	for name, steps := range map[string][]domain.Step{"delete": {remove(old, -1, movie)}, "copy": {move(movie, newer)}} {
		l := newLibrary(t)
		l.usual()
		at := steps[0].Source
		var open *os.File
		id := l.confirm(steps...)
		hidden := false
		l.drive.fault = func(op, place string, after bool) error {
			if from, to, ok := strings.Cut(place, pathPair); ok && from == at && Own(path.Base(to)) {
				if !after {
					f, err := os.OpenFile(filepath.Join(l.root, at), os.O_WRONLY|os.O_APPEND, 0)
					if err != nil {
						return err
					}
					open = f
				}
				hidden = after
			} else if hidden && op == "print" && !after && open != nil && !Own(path.Base(place)) {
				// The last look at what has to stay.
				_, _ = open.WriteString("the rest")
				_ = open.Close()
				open = nil
			}
			return otherDrive(op, place)
		}
		text := l.known[at]
		delete(l.known, at)
		l.known["later"] = text + "the rest"
		l.known["copied"] = text
		l.may["copied"] = true
		l.finish(id)
		l.sound(name)
		l.clean(name)
	}
}

// The same is true if a person has decided it.
func TestWhatCameWithAVideoWaitsForIt(t *testing.T) {
	l := newLibrary(t)
	l.usual()
	id := l.confirm(move(movie, newer), remove(sample, -1))
	l.put(newer, 70)
	l.finish(id)
	if got := l.plan(id).Steps[1]; got.Problem != domain.StopNeeds {
		t.Fatalf("%+v", got)
	}
	l.sound("the video did not arrive")

	// Once it is in the library it has arrived, even if it still gets its final name.
	l = newLibrary(t)
	l.usual()
	aside := place + "/Glasshouse.2015.720p [new].mkv"
	swap := move(aside, old)
	swap.Needs = 1
	id = l.confirm(move(movie, aside), remove(old, 0, aside), remove(sample, -1), swap)
	l.may[old], l.may[sample] = true, true
	l.finish(id)
	if p := l.plan(id); p.State != domain.PlanDone {
		t.Fatalf("%+v", p.Steps)
	}
}

// A movie and its remake are often called the same. Whoever takes one for a version of the
// other, neither is a reason for the other to go.
func TestAFileOfAnotherYearIsNoReason(t *testing.T) {
	const remake = place + "/Glasshouse.2004.1080p.mkv"
	l := newLibrary(t)
	l.usual()
	l.put(remake, 90)
	const plain = "movies/plain.mkv"
	l.put(plain, 60)
	late := place + "/late.mkv" // the name it came with counts
	l.put("downloads/Glasshouse.2004.1080p-GRP/late.mkv", 80)
	for name, steps := range map[string][]domain.Step{
		"a version":          {remove(old, -1, remake)},
		"one of several":     {remove(old, -1, movie, remake)},
		"a replacement":      {move("downloads/Glasshouse.2004.1080p-GRP/late.mkv", late), remove(old, 0, late)},
		"a discarded remake": {remove(remake, -1, old)},
		"no year next to another one than the title": {{Kind: domain.StepDelete, Source: plain, Needs: -1, Survivors: []domain.Survivor{{Path: remake}}, Note: domain.StepNote{Title: "Glasshouse", Year: 2015}}},
	} {
		if _, _, err := l.Propose(t.Context(), l.person, domain.PlanVersions, "", steps); !errors.Is(err, ErrPlan) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// A plan from before is looked at once more, before and in the middle of the deletion.
	before := l.content()
	outdated := func(id string) {
		t.Helper()
		db, err := sql.Open("sqlite", "file:"+l.st.Path())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		// It is there and as it was, so only its name speaks against it.
		stamp, exists, err := l.Stamp(t.Context(), remake)
		if err != nil || !exists {
			t.Fatal(err)
		}
		raw, err := json.Marshal([]domain.Survivor{{Path: remake, Stamp: stamp}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`UPDATE file_steps SET survivors = ? WHERE plan_id = ?`, string(raw), id); err != nil {
			t.Fatal(err)
		}
	}
	for _, begun := range []bool{false, true} {
		id := l.confirm(remove(old, -1, movie))
		if begun {
			l.drive.fault = func(op, at string, after bool) error {
				if after && (op == "rename" || op == "hide") {
					panic(crash{})
				}
				return nil
			}
			if _, crashed := l.attempt(id); !crashed {
				t.Fatal("it was not interrupted")
			}
			l.drive.fault = nil
			l.start()
		}
		outdated(id)
		l.finish(id)
		if s := l.plan(id).Steps[0]; s.State != domain.StepFailed || s.Problem != domain.StopYear {
			t.Fatalf("begun %v: %+v", begun, s)
		}
		if !maps.Equal(before, l.content()) {
			t.Fatalf("begun %v: %v", begun, slices.Sorted(maps.Keys(l.content())))
		}
	}

	// What is gone already is not said to be there.
	id := l.confirm(remove(old, -1, movie))
	l.may[old] = true
	l.drive.fault = func(op, _ string, after bool) error {
		if after && op == "unlink" {
			panic(crash{})
		}
		return nil
	}
	if _, crashed := l.attempt(id); !crashed {
		t.Fatal("it was not interrupted")
	}
	l.drive.fault = nil
	l.start()
	outdated(id)
	l.finish(id)
	if s := l.plan(id).Steps[0]; s.State != domain.StepDone || s.Problem != "" {
		t.Fatalf("%+v", s)
	}

	// The same if the folder is not meant for that any more.
	l = newLibrary(t)
	l.usual()
	id = l.confirm(remove(old, -1, movie))
	l.may[old] = true
	l.drive.fault = func(op, _ string, after bool) error {
		if after && op == "unlink" {
			panic(crash{})
		}
		return nil
	}
	if _, crashed := l.attempt(id); !crashed {
		t.Fatal("it was not interrupted")
	}
	l.start()
	if db, err := sql.Open("sqlite", "file:"+l.st.Path()); err != nil {
		t.Fatal(err)
	} else if _, err := db.Exec(`UPDATE folders SET role = 'other' WHERE path = 'movies'`); err != nil {
		t.Fatal(err)
	} else {
		_ = db.Close()
	}
	l.finish(id)
	if s := l.plan(id).Steps[0]; s.State != domain.StepDone {
		t.Fatalf("%+v", s)
	}

	// A sidecar goes because of its video, whatever date it carries.
	l = newLibrary(t)
	l.usual()
	note := place + "/Glasshouse.2015.720p.2021-03-04.srt"
	l.put(note, 10)
	if _, _, err := l.Propose(t.Context(), l.person, domain.PlanVersions, "", []domain.Step{remove(old, -1, movie), remove(note, 0, movie)}); err != nil {
		t.Fatal(err)
	}
}

// A rename of a directory, interrupted at every access, on three kinds of drives.
func TestRenamingADirectorySurvivesInterruptions(t *testing.T) {
	name := old[strings.LastIndex(old, "/")+1:]
	side := bystander[strings.LastIndex(bystander, "/")+1:]
	dir := "movies/Another Name (2015)/"
	steps := func() []domain.Step {
		return []domain.Step{move(old, dir+name), move(bystander, dir+side), tidy(old[:strings.LastIndex(old, "/")])}
	}
	for mode, drive := range map[string]func(op, at string) error{"plain": func(string, string) error { return nil }, "link": noRename, "names": noNames} {
		run := func(at int) int {
			l := newLibrary(t)
			l.usual()
			l.reserves = mode == "names"
			p, _, err := l.Propose(t.Context(), l.person, domain.PlanSort, domain.RefTitle+"movie/1", steps())
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := l.Confirm(t.Context(), l.person, p.ID); err != nil {
				t.Fatal(err)
			}
			n := 0
			when := fmt.Sprintf("%s at %d", mode, at)
			fault := func(op, place string, after bool) error {
				n++
				l.watch(when, op, after)
				if n == at {
					panic(crash{})
				}
				if !after {
					return drive(op, place)
				}
				return nil
			}
			l.drive.fault = fault
			for tries := 0; tries < 20; tries++ {
				err, crashed := l.attempt(p.ID)
				l.sound(when)
				if crashed {
					l.start()
					l.drive.fault = fault
					continue
				}
				if err == nil {
					break
				}
				if !tasks.Waits(err) {
					t.Fatalf("%s: %v", when, err)
				}
			}
			q := l.plan(p.ID)
			got := l.content()
			if q.State != domain.PlanDone || got[dir+name] != l.known[old] || got[dir+side] != l.known[bystander] {
				t.Errorf("%s: %s", when, q.State)
			}
			l.drop()
			return n
		}
		total := run(0)
		if total < 10 {
			t.Fatalf("%s: only %d places", mode, total)
		}
		for at := 1; at <= total; at++ {
			run(at)
		}
	}
}
