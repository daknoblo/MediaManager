//go:build unix

package fileops

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	titled "github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/tasks"
)

const (
	alien     = "movies/Alien (1979)/Alien (1979).mkv"
	alienSub  = "movies/Alien (1979)/Alien (1979).de.srt"
	alienPic  = "movies/Alien (1979)/poster.jpg"
	aliens    = "movies/Aliens (1986)/Aliens (1986).mkv"
	alienDir  = "movies/Alien (1979)"
	alienFlat = "movies/Alien (1979) 2.mkv"
)

var alienTitle = titled.Title{Kind: titled.MediaMovie, TMDBID: 348, Name: "Alien", Year: 1979}

// know puts a video into the inventory, as a scan would.
func (l *library) know(at string, title titled.Title) {
	l.t.Helper()
	ctx := l.t.Context()
	folders, err := l.st.Folders(ctx)
	if err != nil {
		l.t.Fatal(err)
	}
	h := home(folders, at)
	rel := strings.TrimPrefix(at, h.Path+"/")
	info, err := os.Lstat(filepath.Join(l.root, at))
	if err != nil {
		l.t.Fatal(err)
	}
	name := naming.Parse(h.Role, rel)
	if err := l.st.SaveSeen(ctx, *h, naming.Version, []store.SeenFile{{Path: rel, Size: info.Size(), ModTime: info.ModTime().UnixNano(), Name: &name}}); err != nil {
		l.t.Fatal(err)
	}
	known, err := l.st.KnownFiles(ctx, h.ID)
	if err != nil {
		l.t.Fatal(err)
	}
	if err := l.st.AssignFound(ctx, []int64{known[rel].ID}, &title, ""); err != nil {
		l.t.Fatal(err)
	}
}

func (l *library) alien() {
	l.t.Helper()
	l.put(alien, 150_000)
	l.put(alienSub, 90)
	l.put(alienPic, 900)
	l.put(aliens, 120_000)
	l.know(alien, alienTitle)
	l.know(aliens, titled.Title{Kind: titled.MediaMovie, TMDBID: 679, Name: "Aliens", Year: 1986})
	l.allow("")
}

// allow has the guard say this.
func (l *library) allow(why string) {
	l.GuardTitles(func(context.Context, domain.Actor, domain.Plan) (string, error) { return why, nil })
}

func alienSteps() []domain.Step {
	video := remove(alien, -1)
	video.Note = domain.StepNote{TitleKind: titled.MediaMovie, TMDBID: 348, Title: "Alien", Year: 1979}
	return []domain.Step{video, remove(alienSub, 0), remove(alienPic, 0), tidy(alienDir)}
}

func (l *library) confirmTitles(steps []domain.Step) string {
	l.t.Helper()
	p, reason, err := l.Propose(l.t.Context(), l.person, domain.PlanTitles, "", steps)
	if err != nil || reason != "" {
		l.t.Fatal(reason, err)
	}
	if _, reason, err := l.ConfirmTitles(l.t.Context(), l.person, p.ID); err != nil || reason != "" {
		l.t.Fatal(reason, err)
	}
	return p.ID
}

// intact checks that the journal is right about every file, and that nothing else is missing.
func (l *library) intact(when, id string) {
	l.t.Helper()
	l.clean(when)
	got := l.content()
	gone := map[string]bool{}
	for _, s := range l.plan(id).Steps {
		if s.Kind != domain.StepDelete {
			continue
		}
		gone[s.Source] = s.State == domain.StepDone
		if s.State == domain.StepPlanned || s.State == domain.StepWorking || s.State == domain.StepUnclear {
			l.t.Fatalf("%s: %s is %s", when, s.Source, s.State)
		}
	}
	for name, text := range l.known {
		if (got[name] == text) == gone[name] {
			l.t.Fatalf("%s: %s, gone %v", when, name, gone[name])
		}
	}
}

func TestWholeTitle(t *testing.T) {
	l := newLibrary(t)
	l.alien()
	id := l.confirmTitles(alienSteps())
	if err, _ := l.attempt(id); err != nil {
		t.Fatal(err)
	}
	l.intact("without trouble", id)
	if p := l.plan(id); p.State != domain.PlanDone || len(l.content()) != 1 {
		t.Fatalf("%+v", p)
	}
	for at, there := range map[string]bool{alienDir: false, "movies": true} {
		if _, err := os.Stat(filepath.Join(l.root, at)); (err == nil) != there {
			t.Errorf("%s: %v", at, err)
		}
	}
}

// Only a person makes and confirms such a plan, and only by the way that asks for more than a
// click.
func TestNobodyElseDeletesTitles(t *testing.T) {
	l := newLibrary(t)
	l.alien()
	users, err := l.st.Users(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	everything := users[0]
	token := domain.Token{ID: 1, Name: "agent", UserID: everything.ID, Modules: []domain.Permission{domain.LibraryView, domain.Sort, domain.Delete, domain.Download}}
	if _, err := l.cfg.UpdateGlobals(func(c *config.Settings) error { c.Safety.AgentsMayDelete = true; return nil }); err != nil {
		t.Fatal(err)
	}
	everything.Role = domain.RoleAdmin
	viewer := users[0]
	viewer.Modules = []domain.Permission{domain.LibraryView, domain.Sort, domain.Download}
	for name, who := range map[string]domain.Actor{"an agent": domain.AgentActor(everything, token), "the application": domain.SystemActor(), "the command line": domain.OperatorActor(), "without the module": domain.UserActor(viewer)} {
		if _, _, err := l.Propose(t.Context(), who, domain.PlanTitles, "", alienSteps()); !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("%s: %v", name, err)
		}
		// Nor under another name.
		for _, kind := range []domain.PlanKind{domain.PlanVersions, domain.PlanSort, domain.PlanDownload} {
			if _, _, err := l.Propose(t.Context(), who, kind, "", alienSteps()[:1]); err == nil {
				t.Errorf("%s: %s", name, kind)
			}
		}
	}
	p, _, err := l.Propose(t.Context(), l.person, domain.PlanTitles, "", alienSteps())
	if err != nil {
		t.Fatal(err)
	}
	for name, who := range map[string]domain.Actor{"the person by a click": l.person, "an agent": domain.AgentActor(everything, token)} {
		if _, _, err := l.Confirm(t.Context(), who, p.ID); err == nil {
			t.Errorf("%s confirms", name)
		}
	}
	if _, _, err := l.ConfirmTitles(t.Context(), domain.AgentActor(everything, token), p.ID); err == nil {
		t.Error("an agent confirms")
	}
	l.now = func() time.Time { return time.Now().Add(titlesAge + time.Second) }
	if _, _, err := l.ConfirmTitles(t.Context(), l.person, p.ID); !errors.Is(err, ErrStale) {
		t.Errorf("too late: %v", err)
	}
	if err, _ := l.attempt(p.ID); err != nil || len(l.content()) != 4 {
		t.Error("it happened without a confirmation", err)
	}
}

// Whoever makes the plan, what does not certainly belong to the title is refused here.
func TestWhatIsNoPartOfATitle(t *testing.T) {
	l := newLibrary(t)
	l.alien()
	for _, name := range []string{alienDir + "/notes.txt", alienFlat, "movies/Alien (1979).srt", "movies/folder.jpg", "papers/list.txt", "downloads/Alien (1979).mkv"} {
		l.put(name, 50)
	}
	note := alienSteps()[0].Note
	with := func(s domain.Step, note domain.StepNote) domain.Step { s.Note = note; return s }
	other := note
	other.TMDBID = 679
	ruled := alienSteps()[0]
	ruled.Rule = naming.RestJunk
	stays := alienSteps()[0]
	stays.Survivors = []domain.Survivor{{Path: aliens}}
	for name, steps := range map[string][]domain.Step{
		"an unknown file":           append(alienSteps(), remove(alienDir+"/notes.txt", 0)),
		"a video nobody knows":      {with(remove(alienFlat, -1), note)},
		"a video of another title":  {with(remove(aliens, -1), note)},
		"under another name":        {with(remove(alien, -1), other)},
		"without a title":           {remove(alien, -1)},
		"a subtitle alone":          {remove(alienSub, -1)},
		"a subtitle elsewhere":      append(alienSteps(), remove("movies/Alien (1979).srt", 0)),
		"a picture of the library":  append(alienSteps(), remove("movies/folder.jpg", 0)),
		"the picture of another":    append(alienSteps(), remove("movies/Aliens (1986)/poster.jpg", 0)),
		"a file nobody asked about": {with(remove("papers/list.txt", -1), note)},
		"a download":                {with(remove("downloads/Alien (1979).mkv", -1), note)},
		"a move":                    {move(alien, "movies/Alien.mkv")},
		"a rule":                    {ruled},
		"with a survivor":           {stays},
		"a way out":                 {with(remove("movies/../papers/list.txt", -1), note)},
		"twice":                     append(alienSteps()[:1], alienSteps()[0]),
		"a directory as a file":     {with(remove(alienDir, -1), note)},
		"the library itself":        append(alienSteps(), tidy("movies")),
	} {
		if _, _, err := l.Propose(t.Context(), l.person, domain.PlanTitles, "", steps); err == nil {
			t.Errorf("%s is accepted", name)
		}
	}
	l.GuardTitles(nil)
	if _, _, err := l.Propose(t.Context(), l.person, domain.PlanTitles, "", alienSteps()); err == nil {
		t.Error("nobody checks what belongs to the title")
	}
}

// link puts a link where something was. Not every network drive can keep one, and then nothing
// there can be exchanged for one either.
func (l *library) link(to, at string) {
	l.t.Helper()
	err := os.Symlink(to, at)
	if os.Getenv("MM_TEST_DRIVE") != "" && errors.Is(err, unix.EOPNOTSUPP) {
		l.t.Skip("this drive has no links:", err)
	}
	if err != nil {
		l.t.Fatal(err)
	}
}

// If anything is different from what was shown, nothing goes at all.
func TestNothingGoesIfAnythingIsDifferent(t *testing.T) {
	swap := func(at string) func(l *library) {
		return func(l *library) { // as large and as old, but something else
			full := filepath.Join(l.root, at)
			info, err := os.Stat(full)
			if err != nil {
				l.t.Fatal(err)
			}
			text := strings.Repeat("x", int(info.Size()))
			if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
				l.t.Fatal(err)
			}
			if err := os.Chtimes(full, info.ModTime(), info.ModTime()); err != nil {
				l.t.Fatal(err)
			}
			l.known[at] = text
		}
	}
	linked := func(at string) func(l *library) {
		return func(l *library) {
			full := filepath.Join(l.root, at)
			if err := os.Rename(full, full+".away"); err != nil {
				l.t.Fatal(err)
			}
			l.link(full+".away", full)
			l.known[at+".away"] = l.known[at]
			delete(l.known, at)
		}
	}
	for name, change := range map[string]func(l *library){
		"the video is another":    swap(alien),
		"the subtitle is another": swap(alienSub),
		"the picture is another":  swap(alienPic),
		"the video is a link":     linked(alien),
		"the directory is a link": func(l *library) {
			full := filepath.Join(l.root, alienDir)
			if err := os.Rename(full, filepath.Join(l.root, "papers/alien")); err != nil {
				l.t.Fatal(err)
			}
			l.link("../papers/alien", full)
			for _, at := range []string{alien, alienSub, alienPic} {
				l.known["papers/alien/"+filepath.Base(at)] = l.known[at]
				delete(l.known, at)
			}
		},
		"the picture is gone": func(l *library) {
			if err := os.Remove(filepath.Join(l.root, alienPic)); err != nil {
				l.t.Fatal(err)
			}
			delete(l.known, alienPic)
		},
		"the library is not mounted": func(l *library) {
			at := filepath.Join(l.root, "movies")
			if err := errors.Join(os.Rename(at, at+".away"), os.Mkdir(at, 0o755)); err != nil {
				l.t.Fatal(err)
			}
			for name, text := range l.known {
				delete(l.known, name)
				l.known[strings.Replace(name, "movies/", "movies.away/", 1)] = text
			}
		},
		"somebody has corrected the title": func(l *library) {
			l.know(alien, titled.Title{Kind: titled.MediaMovie, TMDBID: 126889, Name: "Alien", Year: 1979})
		},
		"it does not belong to it any more": func(l *library) { l.allow(domain.StopChanged) },
		"something is going on":             func(l *library) { l.allow(domain.StopBusy) },
		"the preview mode": func(l *library) {
			if _, err := l.cfg.UpdateGlobals(func(c *config.Settings) error { c.Safety.WhatIf = true; return nil }); err != nil {
				l.t.Fatal(err)
			}
		},
		"the permission is gone": func(l *library) {
			if err := l.st.UpdateUser(l.t.Context(), l.person.UserID, domain.UserChange{Role: domain.RoleUser, Modules: []domain.Permission{domain.LibraryView}}); err != nil {
				l.t.Fatal(err)
			}
		},
		"the account is gone": func(l *library) {
			if err := l.st.DeleteUser(l.t.Context(), l.person.UserID); err != nil {
				l.t.Skip("accounts cannot be deleted like that:", err)
			}
		},
		"it took too long": func(l *library) { l.now = func() time.Time { return time.Now().Add(titlesGap + time.Minute) } },
		"the folder is for something else": func(l *library) {
			if err := l.st.UpdateFolder(l.t.Context(), l.folder("movies"), domain.RoleDownload, false); err != nil {
				l.t.Fatal(err)
			}
		},
		"the folder is hidden": func(l *library) {
			if err := l.st.UpdateFolder(l.t.Context(), l.folder("movies"), domain.RoleMovies, true); err != nil {
				l.t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLibrary(t)
			l.alien()
			id := l.confirmTitles(alienSteps())
			change(l)
			if err, _ := l.attempt(id); err != nil {
				t.Fatal(err)
			}
			if p := l.plan(id); p.State != domain.PlanFailed {
				t.Errorf("%+v", p)
			}
			got := l.content()
			for at, text := range l.known {
				if got[at] != text {
					t.Errorf("%s is not there any more", at)
				}
			}
			// Nor later, once everything is as before.
			if _, err := l.cfg.UpdateGlobals(func(c *config.Settings) error { c.Safety.WhatIf = false; return nil }); err != nil {
				t.Fatal(err)
			}
			if err := l.Resume(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err, _ := l.attempt(id); err != nil || len(l.content()) != len(got) {
				t.Error("it happened later", err)
			}
		})
	}
}

// Whatever happens in the middle, a file that was not as shown stays, and so does every file
// after it. What the journal says is always true.
func TestTroubleWhileATitleGoes(t *testing.T) {
	broken := []struct {
		name  string
		err   error // nil is a crash
		after bool
		calls int
	}{
		{"crash before", nil, false, 1}, {"crash after", nil, true, 1}, {"error before", unix.EIO, false, 1}, {"answer lost", unix.ETIMEDOUT, true, 1}, {"gone for a while", unix.EHOSTDOWN, false, 7},
	}
	// What happens next to it at the same moment.
	meanwhile := map[string]func(l *library){
		"nothing": func(*library) {},
		"hours":   func(l *library) { l.now = func() time.Time { return time.Now().Add(titlesGap + time.Hour) } },
		"preview": func(l *library) {
			if _, err := l.cfg.UpdateGlobals(func(c *config.Settings) error { c.Safety.WhatIf = true; return nil }); err != nil {
				l.t.Fatal(err)
			}
		},
		"busy": func(l *library) { l.allow(domain.StopBusy) },
	}
	total := 0
	clean := newLibrary(t)
	clean.alien()
	id := clean.confirmTitles(alienSteps())
	clean.drive.fault = func(string, string, bool) error { total++; return nil }
	if err, _ := clean.attempt(id); err != nil {
		t.Fatal(err)
	}
	step := 12
	if os.Getenv("MM_TEST_EVERY") != "" {
		step = 1
	}
	for what, happens := range meanwhile {
		for _, b := range broken {
			for at := 1 + rand.IntN(step); at <= total; at += step {
				when := fmt.Sprintf("%s, %s at access %d of %d", what, b.name, at, total)
				l := newLibrary(t)
				l.alien()
				id := l.confirmTitles(alienSteps())
				for _, s := range alienSteps() {
					l.may[s.Source] = true
				}
				n := 0
				fault := func(op, place string, after bool) error {
					n++
					l.watch(when, op, after)
					if n >= at && n < at+b.calls && (b.after == after || b.calls > 1) && op != "save" || (n == at && b.err == nil) {
						if n == at {
							happens(l)
						}
						if b.err == nil {
							panic(crash{})
						}
						return b.err
					}
					return nil
				}
				l.drive.fault = fault
				for tries := 0; ; tries++ {
					if tries > 30 {
						t.Fatalf("%s: it never ends, %+v", when, l.plan(id))
					}
					err, crashed := l.attempt(id)
					l.sound(when)
					if crashed {
						now, guard := l.now, l.guard
						l.start()
						l.now, l.guard, l.drive.fault = now, guard, fault
						continue
					}
					if err == nil {
						break
					}
					if !tasks.Waits(err) {
						t.Fatalf("%s: %v", when, err)
					}
				}
				l.intact(when, id)
				if p := l.plan(id); what == "nothing" && p.State != domain.PlanDone {
					t.Fatalf("%s: %+v", when, p)
				}
				l.drop()
			}
		}
	}
}

// A file that is exchanged in the last moment stays, and nothing after it goes.
func TestAFileIsExchangedWhileTheTitleGoes(t *testing.T) {
	l := newLibrary(t)
	l.alien()
	id := l.confirmTitles(alienSteps())
	l.drive.fault = func(op, at string, after bool) error {
		if op == "unlink" && after && strings.HasSuffix(at, ".mkv"+asideMark) {
			l.put(alienSub, 70)
			l.known[alienSub+" "] = l.known[alienSub]
			delete(l.known, alienSub+" ")
		}
		return nil
	}
	if err, _ := l.attempt(id); err != nil {
		t.Fatal(err)
	}
	l.intact("exchanged", id)
	p := l.plan(id)
	if p.State != domain.PlanPartly || p.Steps[1].Problem != domain.StopChanged || p.Steps[2].Problem != domain.StopWhole {
		t.Errorf("%+v", p.Steps)
	}
}

// A picture of the directory is for everything in it.
func TestWhatDescribesADirectoryStaysWithAnotherVideo(t *testing.T) {
	l := newLibrary(t)
	l.alien()
	id := l.confirmTitles(alienSteps())
	l.put(alienDir+"/Alien (1979) Directors Cut.mkv", 5000)
	if err, _ := l.attempt(id); err != nil {
		t.Fatal(err)
	}
	l.intact("another version", id)
	if got := l.content(); got[alienPic] == "" || got[alien] != "" {
		t.Error("the picture is gone, or the movie is not")
	}
	if !slices.ContainsFunc(l.plan(id).Steps, func(s domain.Step) bool { return s.Problem == domain.StopNeeds }) {
		t.Errorf("%+v", l.plan(id).Steps)
	}
}

// A drive can go away while a file has another name for a moment. That it is not there then does
// not mean that it was deleted, and it gets its name back later.
func TestTheDriveGoesAwayInTheMiddle(t *testing.T) {
	const deep = "movies/disk1/Alien (1979).mkv"
	flat := remove(deep, -1)
	flat.Note = domain.StepNote{TitleKind: alienTitle.Kind, TMDBID: 348, Title: "Alien", Year: 1979}
	for name, c := range map[string]struct {
		at      string // where the drive is mounted
		steps   []domain.Step
		restart bool
		removed bool // the media folder does not exist any more
		version bool // another version stays
		unlink  bool // exactly when the file is deleted
		note    bool // somebody has put a note where the drive is mounted
	}{
		"at the last moment":   {at: "movies", steps: alienSteps(), unlink: true},
		"with a note":          {at: "movies", steps: alienSteps(), restart: true, note: true},
		"running":              {at: "movies", steps: alienSteps()},
		"restart":              {at: "movies", steps: alienSteps(), restart: true},
		"below, running":       {at: "movies/disk1", steps: []domain.Step{flat}},
		"below, restart":       {at: "movies/disk1", steps: []domain.Step{flat}, restart: true},
		"without the folder":   {at: "movies", steps: alienSteps(), restart: true, removed: true},
		"a version of a movie": {at: "movies", version: true},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLibrary(t)
			l.alien()
			l.put(deep, 50_000)
			l.put("movies/disk2/Aliens (1986).mkv", 5_000)
			l.know(deep, alienTitle)
			l.usual()
			l.put("movies/Glasshouse (2015)/Glasshouse 2160p.mkv", 160_000)
			before := l.content()
			var id string
			if c.version {
				id = l.confirm(remove(old, -1, "movies/Glasshouse (2015)/Glasshouse 2160p.mkv"))
			} else {
				id = l.confirmTitles(c.steps)
			}
			at, away := filepath.Join(l.root, c.at), l.root+".away" // on the same drive, but out of sight
			t.Cleanup(func() { _ = os.RemoveAll(away) })
			unmount := func() {
				if err := errors.Join(os.Rename(at, away), os.Mkdir(at, 0o755)); err != nil {
					t.Fatal(err)
				}
				if c.note {
					if err := os.WriteFile(filepath.Join(at, "NOT MOUNTED"), nil, 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			gone := false
			l.drive.fault = func(op, place string, after bool) error {
				if !gone && ((!c.unlink && op == "save" && place == phaseErase && after) || (c.unlink && op == "unlink" && !after)) {
					if gone = true; c.restart {
						panic(crash{})
					}
					unmount()
				}
				return nil
			}
			_, crashed := l.attempt(id)
			l.drive.fault = nil
			if crashed != c.restart {
				t.Fatal("it did not get that far")
			}
			again := func(later time.Duration) {
				t.Helper()
				l.start()
				l.allow(domain.StopChanged) // what is there is not what was confirmed
				l.now = func() time.Time { return time.Now().Add(later) }
				if err, _ := l.attempt(id); err != nil && !tasks.Waits(err) {
					t.Fatal(err)
				}
			}
			if c.restart {
				unmount()
			}
			if c.removed {
				if err := l.st.RemoveFolder(t.Context(), l.folder("movies")); err != nil {
					t.Fatal(err)
				}
			}
			again(20 * time.Hour)
			if p := l.plan(id); p.State != domain.PlanConfirmed || p.Steps[0].State != domain.StepWorking {
				t.Fatalf("%+v", p)
			}
			if err := errors.Join(os.RemoveAll(at), os.Rename(away, at)); err != nil {
				t.Fatal(err)
			}
			again(22 * time.Hour)
			if p := l.plan(id); p.State != domain.PlanFailed && !c.version || p.State == domain.PlanConfirmed || (!c.version && !maps.Equal(l.content(), before)) {
				t.Errorf("%+v\n%v", p, slices.Collect(maps.Keys(l.content())))
			}
			for name := range l.content() {
				if Own(path.Base(name)) {
					t.Errorf("%s is left", name)
				}
			}
		})
	}
}

// Nobody waits for a drive for ever, and in a download folder not for long.
func TestWaitingForADriveEnds(t *testing.T) {
	for _, c := range []struct {
		gone string // what is not there any more
		make bool   // but an empty directory
		old  bool   // begun by a version that did not note the directory
		want domain.StepState
	}{{alienDir, false, false, domain.StepUnclear}, {"movies", true, false, domain.StepUnclear}, {"movies", true, true, domain.StepUnclear}, {alienDir, false, true, domain.StepDone}} {
		l := newLibrary(t)
		l.alien()
		l.put("movies/Aliens (1986).mkv", 5_000)
		id := l.confirmTitles(alienSteps())
		l.drive.fault = func(op, place string, after bool) error {
			if op == "save" && place == phaseErase && after {
				panic(crash{})
			}
			return nil
		}
		if _, crashed := l.attempt(id); !crashed {
			t.Fatal("no crash")
		}
		if c.old {
			step := l.plan(id).Steps[0]
			step.Checksum = ""
			if err := l.st.SaveStep(t.Context(), step); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.RemoveAll(filepath.Join(l.root, c.gone)); err != nil {
			t.Fatal(err)
		}
		if c.make {
			if err := os.Mkdir(filepath.Join(l.root, c.gone), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		l.start()
		l.allow("")
		err, _ := l.attempt(id)
		if c.want == domain.StepUnclear {
			if !tasks.Waits(err) {
				t.Fatal(err)
			}
			l.now = func() time.Time { return time.Now().Add(strandedFor + time.Hour) }
			err, _ = l.attempt(id)
		}
		if err != nil {
			t.Fatal(err)
		}
		if p := l.plan(id); p.State == domain.PlanConfirmed || p.Steps[0].State != c.want {
			t.Errorf("%s: %+v", c.gone, p)
		}
	}
}

// A spin-off below its series is no version of it, whatever a media server says.
func TestASpinOffIsNoVersion(t *testing.T) {
	const own, spin, same = "series/Ashfall/Season 1/Ashfall S01E01.mkv", "series/Ashfall/Embers/Season 1/Embers S01E01.mkv", "series/Ashfall/Season 1/Ashfall S01E01 720p.mkv"
	for stays, want := range map[string]bool{same: true, spin: false} {
		l := newLibrary(t)
		for at, size := range map[string]int{own: 90_000, spin: 60_000, same: 50_000} {
			l.put(at, size)
			l.know(at, titled.Title{Kind: titled.MediaSeries, TMDBID: 6, Name: "Ashfall", Year: 2018})
		}
		p, reason, err := l.Propose(t.Context(), l.person, domain.PlanVersions, "", []domain.Step{remove(own, -1, stays)})
		if (err == nil && reason == "") != want {
			t.Errorf("for %s: %v %q %v", stays, p.State, reason, err)
		}
	}
}
