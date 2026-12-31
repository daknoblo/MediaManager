package sorting

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
)

func (f *fixture) name(actor domain.Actor, entry string, n Naming) {
	f.t.Helper()
	if err := f.Name(f.t.Context(), actor, f.entry(entry).ID, n); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) targets(entry string) []string {
	f.t.Helper()
	var out []string
	for _, v := range f.entry(entry).videos() {
		out = append(out, v.Target)
	}
	return out
}

func film(name string, year int) inventory.Named {
	return inventory.Named{Kind: media.MediaMovie, Name: name, Year: year}
}

func docu(name string) inventory.Named {
	return inventory.Named{Kind: media.MediaMovie, Docs: true, Name: name}
}

// What TMDB does not know is sorted by a person: named, shown, moved, and known from then on.
func TestWhatTMDBDoesNotKnowIsSortedByHand(t *testing.T) {
	f := newFixture(t)
	f.usual()
	docs := f.folder("docs", domain.RoleDocs, false)
	f.settings(func(s *Settings) { s.Auto, s.Threshold = true, 50 })
	f.put("in/Harbour.Voices/Harbour.Voices.Teil.2.mkv", "1080 50 h264", 400)
	f.put("in/Harbour.Voices/Harbour.Voices.Teil.10.mkv", "1080 50 h264", 500)
	f.put("in/Harbour.Voices/Harbour.Voices.Teil.1.mkv", "1080 50 h264", 600)
	f.put("in/Harbour.Voices/Harbour.Voices.Teil.1.de.srt", "", 40)
	f.ready()
	if e := f.entry("Harbour.Voices"); e.State != StateReview || e.Main().Known() {
		t.Fatalf("%s, %+v", e.State, e.Main())
	}
	for name, n := range map[string]Naming{
		"no folder":      {Named: docu("Harbour Voices")},
		"no kind":        {Named: inventory.Named{Name: "Harbour Voices"}, Folder: docs},
		"no name":        {Named: docu(" ../.. "), Folder: docs},
		"a download":     {Named: docu("Harbour Voices"), Folder: 1},
		"a year":         {Named: inventory.Named{Kind: media.MediaMovie, Name: "Harbour Voices", Year: 12}, Folder: docs},
		"a single movie": {Named: film("Harbour Voices", 0), Folder: docs, Episodes: []int{0}},
	} {
		if err := f.Name(t.Context(), f.sorter, f.entry("Harbour.Voices").ID, n); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := f.Name(t.Context(), f.watcher, f.entry("Harbour.Voices").ID, Naming{Named: docu("Harbour Voices"), Folder: docs}); !errors.Is(err, domain.ErrForbidden) {
		t.Errorf("without the module: %v", err)
	}
	before := f.tree()
	f.name(f.sorter, "Harbour.Voices", Naming{Named: docu("Harbour Voices"), Folder: docs})
	if !slices.Equal(before, f.tree()) {
		t.Fatal("naming moved something")
	}
	want := []string{"docs/Harbour Voices/Season 01/Harbour.Voices.Teil.1.mkv", "docs/Harbour Voices/Season 01/Harbour.Voices.Teil.10.mkv", "docs/Harbour Voices/Season 01/Harbour.Voices.Teil.2.mkv"}
	got := f.targets("Harbour.Voices")
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
	for _, v := range f.entry("Harbour.Voices").videos() {
		if n := map[string]int{"Teil.1.mkv": 1, "Teil.2.mkv": 2, "Teil.10.mkv": 3}[strings.TrimPrefix(v.Path, "Harbour.Voices.")]; v.Season != 1 || !slices.Equal(v.Episodes, []int{n}) {
			t.Errorf("%s is episode %v", v.Path, v.Episodes)
		}
	}
	// However low the threshold is, nothing happens without a person.
	f.look(48 * time.Hour)
	if e := f.entry("Harbour.Voices"); e.State != StateReview || e.IntakeItem.Reason != WhyOwn {
		t.Fatalf("%s, %s", e.State, e.IntakeItem.Reason)
	}
	out := f.must(f.sorter, "Harbour.Voices", Order{})
	if !out.Started {
		t.Fatalf("%+v", out)
	}
	for _, at := range append(want, "docs/Harbour Voices/Season 01/Harbour.Voices.Teil.1.de.srt") {
		if !f.has(at) {
			t.Errorf("%s is missing", at)
		}
	}
	// It is a title everybody finds, without a number of TMDB anywhere.
	list, err := f.files.Own(t.Context(), f.account("plain@example.com", domain.RoleUser))
	if err != nil || len(list) != 1 || list[0].Name != "Harbour Voices" || !media.Own(list[0].TMDBID) || list[0].Files != 3 {
		t.Fatalf("%+v, %v", list, err)
	}
	if units, err := f.files.Units(t.Context()); err != nil || len(units) != 0 {
		t.Errorf("releases are looked for: %+v, %v", units, err)
	}
	if groups, err := f.files.AllVersions(t.Context(), f.admin); err != nil || len(groups) != 0 {
		t.Errorf("versions: %+v, %v", groups, err)
	}
	// New files are recognized, in the download folder and beside the others.
	f.put("in/Harbour.Voices.Teil.11.mkv", "1080 50 h264", 700)
	f.put("docs/Harbour Voices/Season 01/Harbour Voices S01E07.mkv", "1080 50 h264", 800)
	f.scan()
	f.ready()
	if e := f.entry("Harbour.Voices.Teil.11.mkv"); e.State != StateReview || e.Main().TMDBID != list[0].TMDBID || len(e.Main().Episodes) != 0 {
		t.Errorf("%s, %+v", e.State, e.Main())
	}
	f.name(f.sorter, "Harbour.Voices.Teil.11.mkv", Naming{Named: docu("harbour voices"), Folder: docs, Season: 1, Episodes: []int{11}})
	if got := f.targets("Harbour.Voices.Teil.11.mkv"); !slices.Equal(got, []string{"docs/Harbour Voices/Season 01/Harbour.Voices.Teil.11.mkv"}) {
		t.Errorf("%q", got)
	}
	if list, _ = f.files.Own(t.Context(), f.admin); len(list) != 1 || list[0].Files != 4 {
		t.Errorf("%+v", list)
	}
}

// Whatever somebody types, files end up in one directory below the media folder.
func TestANameNeverLeavesTheLibrary(t *testing.T) {
	f := newFixture(t)
	f.usual()
	films := f.entryFolder("films")
	f.put("in/unknown.thing.mkv", "1080 50 h264", 400)
	f.ready()
	for typed, dir := range map[string]string{
		"../../etc/passwd":           "-..-etc-passwd",
		"/films/other":               "-films-other",
		`..\..\Windows`:              "-..-Windows",
		"AC/DC live":                 "AC-DC live",
		"NUL":                        "_NUL",
		"com1.txt":                   "_com1.txt",
		"Tre\u0301sor":               "Trésor",
		"Tab\tand\nline":             "Tab and line",
		"Mirror\u202egnp.exe":        "Mirrorgnp.exe",
		strings.Repeat("Lang ", 38):  strings.TrimSpace(strings.Repeat("Lang ", 36)),
		"What? A \"quote\": <yes>":   "What A 'quote' - yes",
		".hidden title":              "hidden title",
		"Ends with dots...":          "Ends with dots",
		"\u6771\u4eac\u7269\u8a9e":   "\u6771\u4eac\u7269\u8a9e",
		"lost+found films \u0000 x ": "lost+found films x",
	} {
		if err := f.Name(t.Context(), f.sorter, f.entry("unknown.thing.mkv").ID, Naming{Named: film(typed, 0), Folder: films}); err != nil {
			t.Errorf("%q: %v", typed, err)
			continue
		}
		if got := f.targets("unknown.thing.mkv"); len(got) != 1 || got[0] != "films/"+dir+"/unknown.thing.mkv" {
			t.Errorf("%q: %q", typed, got)
		}
	}
	for _, typed := range []string{"..", " . ", "", "???", "\u202e", strings.Repeat("x", 201)} {
		if err := f.Name(t.Context(), f.sorter, f.entry("unknown.thing.mkv").ID, Naming{Named: film(typed, 0), Folder: films}); !errors.Is(err, inventory.ErrInvalid) {
			t.Errorf("%q: %v", typed, err)
		}
	}
	f.name(f.sorter, "unknown.thing.mkv", Naming{Named: film("Something", 0), Folder: films})
	for _, dir := range []string{"../out", "a/b", "..", ".", `a\b`, "CON", ".trash", "x.", "@eaDir"} {
		if _, err := f.sort(f.sorter, "unknown.thing.mkv", Order{Dir: dir}); !errors.Is(err, ErrInvalid) {
			t.Errorf("directory %q: %v", dir, err)
		}
	}
	if !f.has("in/unknown.thing.mkv") {
		t.Error("the file is gone")
	}
}

func (f *fixture) entryFolder(at string) int64 {
	f.t.Helper()
	folders := must(f.st.Folders(f.t.Context()))
	i := slices.IndexFunc(folders, func(v domain.Folder) bool { return v.Path == at })
	return folders[i].ID
}

// A directory that is there is used as it is written, and what is in it stays.
func TestAnOwnTitleJoinsWhatIsThere(t *testing.T) {
	f := newFixture(t)
	f.put("films/Tre\u0301sor Noir (1961)/poster.jpg", "", 30)
	f.put("films/Tre\u0301sor Noir (1961)/tresor.mkv", "1080 90 h264", 900)
	f.usual()
	films := f.entryFolder("films")
	f.put("in/tresor.mkv", "1080 50 h264", 400)
	f.put("in/second.mkv", "1080 50 h264", 500)
	f.ready()
	if names := must(f.Directories(t.Context(), f.sorter, films, "tresor")); len(names) != 1 {
		t.Fatalf("suggested: %q", names)
	}
	if names := must(f.Directories(t.Context(), f.sorter, f.entryFolder("in"), "tresor")); len(names) != 0 {
		t.Errorf("suggested for a download folder: %q", names)
	}
	f.name(f.sorter, "tresor.mkv", Naming{Named: film("TRÉSOR NOIR (1961)", 0), Folder: films})
	e := f.entry("tresor.mkv")
	if e.Main().Title != "Trésor Noir" || e.Main().Year != 1961 || e.Fresh {
		t.Errorf("%+v", e.Main())
	}
	// The name is taken by something else, and it is never replaced for such a title.
	if len(e.Main().Clashes) == 0 {
		t.Fatalf("%+v", e.Main())
	}
	for _, clash := range []string{"", ClashReplace, ClashDiscard} {
		if _, err := f.sort(f.deleter, "tresor.mkv", Order{Clash: clash}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", clash, err)
		}
	}
	old := f.read("films/Tre\u0301sor Noir (1961)/tresor.mkv")
	out := f.must(f.sorter, "tresor.mkv", Order{Clash: ClashBoth})
	if !out.Started && out.Plan.ID != "" {
		f.confirm(f.sorter, out.Plan.ID)
	}
	if f.read("films/Tre\u0301sor Noir (1961)/tresor.mkv") != old || !f.has("films/Tre\u0301sor Noir (1961)/tresor (2).mkv") {
		t.Errorf("%q", f.tree())
	}
	// Two own titles are never the same content, even without any number.
	f.name(f.sorter, "second.mkv", Naming{Named: film("Another One", 0), Folder: films})
	if e := f.entry("second.mkv"); len(e.Main().Clashes) != 0 {
		t.Errorf("%+v", e.Main().Clashes)
	}
}

func (f *fixture) read(at string) string {
	f.t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.root, at))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(raw)
}

// Whoever changes the target sees the new one before anything moves.
func TestAnotherTargetIsShownFirst(t *testing.T) {
	f := newFixture(t)
	f.usual()
	films := f.entryFolder("films")
	f.put("in/unknown.thing.mkv", "1080 50 h264", 400)
	f.ready()
	f.name(f.sorter, "unknown.thing.mkv", Naming{Named: film("Something", 0), Folder: films})
	if out := f.must(f.sorter, "unknown.thing.mkv", Order{Shown: map[string]string{}}); out.Started || out.Plan.State != domain.PlanOpen {
		t.Fatalf("nobody has seen the target: %+v", out)
	}
	// Between looking and confirming the directory for the season gets another name.
	f.put("in/Port.Lights.E01.mkv", "1080 50 h264", 400)
	f.ready()
	f.name(f.sorter, "Port.Lights.E01.mkv", Naming{Named: inventory.Named{Kind: media.MediaSeries, Name: "Port Lights"}, Folder: f.entryFolder("shows")})
	shown := f.entry("Port.Lights.E01.mkv").Targets()
	if err := os.MkdirAll(filepath.Join(f.root, "shows/Port Lights/Staffel 1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out := f.must(f.sorter, "Port.Lights.E01.mkv", Order{Shown: shown}); out.Started || out.Plan.Steps[0].Target != "shows/Port Lights/Staffel 1/Port.Lights.E01.mkv" {
		t.Errorf("the target has changed: %+v", out)
	}
	// Keeping both gives the file a name nobody has seen yet.
	f.put("films/Second/tape.mkv", "1080 50 h264", 900)
	f.scan()
	f.put("in/tape.mkv", "1080 50 h264", 410)
	f.ready()
	f.name(f.sorter, "tape.mkv", Naming{Named: film("Second", 0), Folder: films})
	if out := f.must(f.sorter, "tape.mkv", Order{Clash: ClashBoth}); out.Started || out.Plan.Steps[0].Target != "films/Second/tape (2).mkv" {
		t.Errorf("both: %+v", out)
	}
	for _, dir := range []string{"con.txt", "NUL.x", "ab\u202egnp", "ab\u200b", "a\u2028b", "\u3164"} {
		if _, err := f.sort(f.sorter, "unknown.thing.mkv", Order{Dir: dir}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", dir, err)
		}
	}
	out := f.must(f.sorter, "unknown.thing.mkv", Order{Dir: "Something else"})
	if out.Started || out.Reason != "" || !f.has("in/unknown.thing.mkv") {
		t.Fatalf("%+v", out)
	}
	f.confirm(f.sorter, out.Plan.ID)
	if !f.has("films/Something else/unknown.thing.mkv") {
		t.Errorf("%q", f.tree())
	}
}

func TestSeveralDownloadsAreOneSeries(t *testing.T) {
	f := newFixture(t)
	f.usual()
	docs := f.folder("docs", domain.RoleDocs, false)
	for _, n := range []string{"10", "2", "1"} {
		f.put("in/Quiet Rivers Folge "+n+" Doku.mkv", "1080 50 h264", 400)
	}
	f.put("in/Something Different.mkv", "1080 50 h264", 400)
	f.ready()
	e := f.entry("Quiet Rivers Folge 1 Doku.mkv")
	var also []int64
	for _, n := range e.Neighbours {
		if n.Alike != strings.HasPrefix(n.Name, "Quiet") {
			t.Errorf("%s: alike %v", n.Name, n.Alike)
		}
		if n.Alike {
			also = append(also, n.ID)
		}
	}
	if len(e.Neighbours) != 3 || len(also) != 2 {
		t.Fatalf("%+v", e.Neighbours)
	}
	f.name(f.sorter, e.Name, Naming{Named: docu("Quiet Rivers"), Folder: docs, Also: also})
	if e = f.entry(e.Name); len(e.Together) != 2 {
		t.Fatalf("%+v", e.Together)
	}
	f.must(f.sorter, e.Name, Order{})
	for _, o := range e.Together {
		if _, err := f.Sort(t.Context(), f.sorter, o.ID, Order{Signature: o.Signature, Shown: o.Targets()}); err != nil {
			t.Fatal(err)
		}
	}
	f.idle()
	own := must(f.files.Own(t.Context(), f.admin))
	if len(own) != 1 || own[0].Files != 3 {
		t.Fatalf("%+v", own)
	}
	numbers := must(f.files.Numbers(t.Context(), f.admin, media.Title{Kind: own[0].Kind, TMDBID: own[0].TMDBID}))
	if len(numbers) != 3 {
		t.Errorf("two have the same number: %v", numbers)
	}
}

func TestNothingIsSortedByHandInPreviewMode(t *testing.T) {
	f := newFixture(t)
	f.usual()
	films := f.entryFolder("films")
	f.put("in/unknown.thing.mkv", "1080 50 h264", 400)
	f.ready()
	f.safety(config.SafetySettings{WhatIf: true})
	before := f.tree()
	f.name(f.sorter, "unknown.thing.mkv", Naming{Named: film("Something", 0), Folder: films})
	out := f.must(f.sorter, "unknown.thing.mkv", Order{})
	if out.Reason != fileops.WhatIf || out.Started {
		t.Errorf("%+v", out)
	}
	if _, reason, err := f.Confirm(t.Context(), f.sorter, out.Plan.ID); err != nil || reason != fileops.WhatIf {
		t.Errorf("%q, %v", reason, err)
	}
	f.idle()
	if !slices.Equal(before, f.tree()) {
		t.Errorf("%q", f.tree())
	}
}

// Once TMDB knows the title, its files stay where they are until somebody confirms new places.
func TestAnOwnTitleBecomesOneOfTMDB(t *testing.T) {
	f := newFixture(t)
	f.usual()
	shows := f.entryFolder("shows")
	f.put("in/Port.Lights/Port.Lights.E01.mkv", "1080 50 h264", 400)
	f.put("in/Port.Lights/Port.Lights.E02.mkv", "1080 50 h264", 500)
	f.put("in/Port.Lights/Port.Lights.E02.srt", "", 40)
	f.ready()
	f.name(f.sorter, "Port.Lights", Naming{Named: inventory.Named{Kind: media.MediaSeries, Name: "Port Lights"}, Folder: shows})
	f.must(f.sorter, "Port.Lights", Order{})
	f.put("shows/Port Lights/poster.jpg", "", 30)
	own := must(f.files.Own(t.Context(), f.admin))
	if len(own) != 1 {
		t.Fatalf("%+v", own)
	}
	id := own[0].TMDBID
	if _, err := f.files.Link(t.Context(), f.watcher, id, media.MediaSeries, 11); !errors.Is(err, domain.ErrForbidden) {
		t.Errorf("without the module: %v", err)
	}
	if _, err := f.files.Link(t.Context(), f.sorter, id, media.MediaMovie, 1); !errors.Is(err, inventory.ErrNumbers) {
		t.Errorf("two files as one movie: %v", err)
	}
	if m := must(f.Misnamed(t.Context(), f.sorter, media.MediaSeries, 11)); m != nil {
		t.Errorf("%+v", m)
	}
	before := f.tree()
	if _, err := f.files.Link(t.Context(), f.sorter, id, media.MediaSeries, 11); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(before, f.tree()) {
		t.Fatal("connecting moved something")
	}
	if _, err := f.files.Link(t.Context(), f.sorter, id, media.MediaSeries, 12); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("connected twice: %v", err)
	}
	of := must(f.files.OfTitle(t.Context(), f.admin, media.MediaSeries, 11))
	if len(of.Rows) != 2 || of.Rows[1].Season != 1 || !slices.Equal(of.Rows[1].Episodes, []int{2}) || len(must(f.files.Own(t.Context(), f.admin))) != 0 {
		t.Fatalf("%+v", of.Rows)
	}
	if t2 := must(f.files.OwnTitle(t.Context(), f.watcher, id)); t2.TMDBID != 11 {
		t.Errorf("the old address leads to %+v", t2)
	}
	// Something in the way, or a file of another title: nothing moves at all.
	f.put("shows/Neon Harbour (2015)/Season 01/Port.Lights.E02.srt", "", 40)
	if _, _, err := f.Rehome(t.Context(), f.sorter, media.MediaSeries, 11); !errors.Is(err, ErrTaken) {
		t.Errorf("over another file: %v", err)
	}
	_ = os.RemoveAll(filepath.Join(f.root, "shows/Neon Harbour (2015)"))
	f.put("shows/Port Lights/Eiswelten.S01E01.mkv", "1080 50 h264", 900)
	if _, _, err := f.Rehome(t.Context(), f.sorter, media.MediaSeries, 11); !errors.Is(err, ErrMixed) {
		t.Errorf("with a file of another title: %v", err)
	}
	_ = os.Remove(filepath.Join(f.root, "shows/Port Lights/Eiswelten.S01E01.mkv"))
	if m := must(f.Misnamed(t.Context(), f.sorter, media.MediaSeries, 11)); m == nil || !slices.Equal(m.From, []string{"shows/Port Lights"}) || m.To != "Neon Harbour (2015)" {
		t.Fatalf("%+v", m)
	}
	if _, _, err := f.Rehome(t.Context(), f.watcher, media.MediaSeries, 11); !errors.Is(err, domain.ErrForbidden) {
		t.Errorf("without the module: %v", err)
	}
	p, reason, err := f.Rehome(t.Context(), f.sorter, media.MediaSeries, 11)
	if err != nil || reason != "" || p.State != domain.PlanOpen || p.Deletes() || !f.has("shows/Port Lights/poster.jpg") {
		t.Fatalf("%+v, %q, %v", p, reason, err)
	}
	f.confirm(f.sorter, p.ID)
	want := []string{"shows/Neon Harbour (2015)/Season 01/Port.Lights.E01.mkv", "shows/Neon Harbour (2015)/Season 01/Port.Lights.E02.mkv", "shows/Neon Harbour (2015)/Season 01/Port.Lights.E02.srt", "shows/Neon Harbour (2015)/poster.jpg"}
	got := slices.DeleteFunc(f.tree(), func(at string) bool { return !strings.HasPrefix(at, "shows/") })
	if !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
	f.scan()
	if of = must(f.files.OfTitle(t.Context(), f.admin, media.MediaSeries, 11)); len(of.Rows) != 2 || of.Rows[0].Match != domain.FileManual {
		t.Errorf("%+v", of.Rows)
	}
	if m := must(f.Misnamed(t.Context(), f.sorter, media.MediaSeries, 11)); m != nil {
		t.Errorf("still: %+v", m)
	}
	if list := must(f.st.ChangesOf(t.Context(), true, media.MediaSeries, 11, 99)); len(list) < 4 {
		t.Errorf("the history lost what happened before: %d", len(list))
	}
}

// What everybody sees never tells that a title exists only in a hidden folder.
func TestAHiddenOwnTitleStaysHidden(t *testing.T) {
	f := newFixture(t)
	f.usual()
	safe := f.folder("safe", domain.RoleMovies, true)
	f.put("in/Private.Evening.mkv", "1080 50 h264", 400)
	f.ready()
	n := Naming{Named: film("Private Evening", 0), Folder: safe}
	if err := f.Name(t.Context(), f.sorter, f.entry("Private.Evening.mkv").ID, n); !errors.Is(err, ErrInvalid) {
		t.Errorf("into a hidden folder: %v", err)
	}
	f.name(f.admin, "Private.Evening.mkv", n)
	f.must(f.admin, "Private.Evening.mkv", Order{})
	if !f.has("safe/Private Evening/Private.Evening.mkv") {
		t.Fatalf("%q", f.tree())
	}
	if list := must(f.files.Own(t.Context(), f.sorter)); len(list) != 0 {
		t.Errorf("%+v", list)
	}
	all := must(f.files.Own(t.Context(), f.admin))
	if len(all) != 1 || !all[0].Hidden {
		t.Fatalf("%+v", all)
	}
	if _, err := f.files.OwnTitle(t.Context(), f.sorter, all[0].TMDBID); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("the page answers: %v", err)
	}
	f.put("in/Private.Evening.2.Teil.mkv", "1080 50 h264", 410)
	f.put("in/Private Evening 1080p.mkv", "1080 50 h264", 420)
	f.ready()
	if e := f.entry("Private Evening 1080p.mkv"); e.Main().Known() {
		t.Errorf("recognized: %+v", e.Main())
	}
}

// A title that is only in a hidden folder stays unknown to everybody else, before it is sorted
// and after it was connected as well.
func TestNobodyLearnsWhatWasNamedForAHiddenFolder(t *testing.T) {
	f := newFixture(t)
	f.usual()
	safe := f.folder("safe", domain.RoleMovies, true)
	f.folder("gate", domain.RoleDownload, true)
	f.put("gate/Private.Evening.mkv", "1080 50 h264", 400)
	f.ready()
	f.name(f.admin, "Private.Evening.mkv", Naming{Named: film("Private Evening", 1987), Folder: safe})
	hidden := f.entry("Private.Evening.mkv").Main().TMDBID
	f.put("in/Private Evening 1080p.mkv", "1080 50 h264", 420)
	f.ready()
	if m := f.entry("Private Evening 1080p.mkv").Main(); m.Known() {
		t.Errorf("recognized for everybody: %+v", m)
	}
	f.name(f.sorter, "Private Evening 1080p.mkv", Naming{Named: film("Private Evening", 1987), Folder: f.entryFolder("films")})
	if m := f.entry("Private Evening 1080p.mkv").Main(); !m.Known() || m.TMDBID == hidden {
		t.Errorf("both are one title: %+v", m)
	}
	f.must(f.admin, "Private.Evening.mkv", Order{})
	if _, err := f.files.Link(t.Context(), f.admin, hidden, media.MediaMovie, 5); err != nil {
		t.Fatal(err)
	}
	for _, who := range []domain.Actor{f.sorter, f.account("plain@example.com", domain.RoleUser)} {
		if v, err := f.files.OwnTitle(t.Context(), who, hidden); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("%s learns %+v, %v", who.Label, v, err)
		}
	}
	if v, err := f.files.OwnTitle(t.Context(), f.admin, hidden); err != nil || v.TMDBID != 5 {
		t.Errorf("%+v, %v", v, err)
	}
}

func (f *fixture) link(file, kind string, id int64) {
	f.t.Helper()
	if _, err := f.files.Link(f.t.Context(), f.sorter, f.known(file).TMDBID, kind, id); err != nil {
		f.t.Fatal(err)
	}
}

// deletable lists the files a person could delete because another version is there.
func (f *fixture) deletable() []string {
	f.t.Helper()
	var out []string
	for _, g := range must(f.files.AllVersions(f.t.Context(), f.deleter)) {
		for _, v := range g.Files {
			if _, _, err := f.RemoveVersions(f.t.Context(), f.deleter, []int64{v.File.ID}); err == nil {
				out = append(out, v.File.Path)
			}
		}
	}
	return out
}

// Numbers nobody has checked with TMDB are no reason to delete a real episode.
func TestConnectingMakesNothingDeletable(t *testing.T) {
	f := newFixture(t)
	const real = "shows/Neon Harbour (2015)/Season 01/Neon.Harbour.S01E01.mkv"
	f.put(real, "1080 50 h264", 900)
	f.usual()
	f.put("in/Quelle.mkv", "2160 50 hevc", 400)
	f.put("in/Later.mkv", "2160 50 hevc", 410)
	f.put("in/Planned.mkv", "2160 50 hevc", 420)
	f.ready()
	n := Naming{Named: inventory.Named{Kind: media.MediaSeries, Name: "Port Lights"}, Folder: f.entryFolder("shows")}
	f.name(f.sorter, "Quelle.mkv", n)
	f.must(f.sorter, "Quelle.mkv", Order{})
	f.name(f.sorter, "Later.mkv", n)
	f.name(f.sorter, "Planned.mkv", n)
	planned := f.must(f.sorter, "Planned.mkv", Order{Shown: map[string]string{}}).Plan
	at := "shows/Port Lights/Season 01/Quelle.mkv"
	f.link(at, media.MediaSeries, 11)
	if got := f.deletable(); len(got) != 0 {
		t.Fatalf("deletable: %q", got)
	}
	// What was named before and is sorted only now is no more certain.
	if _, err := f.sort(f.sorter, "Later.mkv", Order{}); !errors.Is(err, ErrChanged) {
		t.Fatalf("nobody has seen the new title: %v", err)
	}
	if m := f.entry("Later.mkv").Main(); m.TMDBID != 11 || !m.Unsure || f.entry("Later.mkv").State != StateReview {
		t.Fatalf("%+v", m)
	}
	// The page sends the numbers back it was filled in with. That is no confirmation.
	m := f.entry("Later.mkv").Main()
	form := func(clash string) Order {
		return Order{Clash: clash, Files: map[string]FileChoice{m.Path: {Action: ActionMove, Number: true, Season: 1, Episodes: []int{1}}}}
	}
	if out, err := f.sort(f.deleter, "Later.mkv", form(ClashReplace)); err == nil {
		t.Fatalf("it replaces the real episode: %+v", out)
	}
	if out := f.must(f.sorter, "Later.mkv", form(ClashBoth)); !out.Started || !f.known(out.Plan.Steps[0].Target).Unsure {
		t.Errorf("%+v", out)
	}
	if _, _, err := f.Confirm(t.Context(), f.sorter, planned.ID); !errors.Is(err, ErrChanged) {
		t.Errorf("a plan from before: %v", err)
	}
	// It could have been confirmed a moment before.
	if _, _, err := f.changes.Confirm(t.Context(), f.sorter, planned.ID); err != nil {
		t.Fatal(err)
	}
	f.idle()
	if v := f.known(planned.Steps[0].Target); v.TMDBID != 11 || !v.Unsure {
		t.Errorf("%+v", v)
	}
	if got := f.deletable(); len(got) != 0 {
		t.Fatalf("deletable: %q", got)
	}
	// Another directory does not make it certain either, only a person does.
	p, _, err := f.Rehome(t.Context(), f.sorter, media.MediaSeries, 11)
	if err != nil {
		t.Fatal(err)
	}
	f.confirm(f.sorter, p.ID)
	f.scan()
	at = "shows/Neon Harbour (2015)/Season 01/Quelle.mkv"
	for _, name := range []string{"Quelle.mkv", "Later.mkv", "Planned.mkv"} {
		if v := f.known("shows/Neon Harbour (2015)/Season 01/" + name); !v.Unsure || v.Match != domain.FileManual {
			t.Errorf("certain after moving: %+v", v)
		}
	}
	if got := f.deletable(); len(got) != 0 {
		t.Fatalf("deletable: %q", got)
	}
	if _, err := f.files.Assign(t.Context(), f.sorter, inventory.Decision{File: f.known(at).ID, Kind: media.MediaSeries, TMDBID: 11, Number: true, Season: 1, Episodes: []int{1}}); err != nil {
		t.Fatal(err)
	}
	if v := f.known(at); v.Unsure || len(f.deletable()) == 0 {
		t.Errorf("confirmed: %+v, deletable %q", v, f.deletable())
	}
}

// Where a file lies proves nothing about a title of TMDB, only that it can be meant.
func TestTheDirectoryOfAConnectedTitleProvesNothing(t *testing.T) {
	f := newFixture(t)
	f.usual()
	f.put("in/Harbour.Evening.mkv", "1080 100 h264", 800)
	f.ready()
	f.name(f.sorter, "Harbour.Evening.mkv", Naming{Named: film("Harbour Evening", 0), Folder: f.entryFolder("films")})
	f.must(f.sorter, "Harbour.Evening.mkv", Order{})
	f.scan()
	f.link("films/Harbour Evening/Harbour.Evening.mkv", media.MediaMovie, 2)
	f.put("films/Harbour Evening/Glasshouse.mkv", "2160 100 h264", 900)
	f.put("films/Harbour Evening/tape.mkv", "2160 100 h264", 910)
	f.scan()
	for _, at := range []string{"films/Harbour Evening/Glasshouse.mkv", "films/Harbour Evening/tape.mkv"} {
		if v := f.known(at); v.Match.Assigned() && !inventory.Misplaced(v) && v.Reason == "" {
			t.Errorf("certain: %+v", v)
		}
	}
	if got := f.deletable(); len(got) != 0 {
		t.Errorf("deletable: %q", got)
	}
}

// Every title has a directory of its own.
func TestTwoTitlesNeverShareADirectory(t *testing.T) {
	f := newFixture(t)
	f.put("films/Glasshouse (2015)/Glasshouse.2015.mkv", "1080 100 h264", 800)
	f.usual()
	films := f.entryFolder("films")
	for i, n := range []string{"tape", "one", "two"} {
		f.put("in/"+n+".mkv", "1080 50 h264", 400+i)
	}
	f.ready()
	if err := f.Name(t.Context(), f.sorter, f.entry("tape.mkv").ID, Naming{Named: film("Glasshouse", 2015), Folder: films}); !errors.Is(err, ErrMixed) {
		t.Errorf("the directory of a movie TMDB knows: %v", err)
	}
	f.name(f.sorter, "tape.mkv", Naming{Named: film("Harbour Evening", 0), Folder: films})
	if _, err := f.sort(f.sorter, "tape.mkv", Order{Dir: "Glasshouse (2015)"}); !errors.Is(err, ErrMixed) {
		t.Errorf("as another target: %v", err)
	}
	// The directory a connected title should get belongs to another one by now.
	f.must(f.sorter, "tape.mkv", Order{})
	_ = os.RemoveAll(filepath.Join(f.root, "films/Glasshouse (2015)"))
	f.scan()
	f.link("films/Harbour Evening/tape.mkv", media.MediaMovie, 2)
	f.name(f.sorter, "two.mkv", Naming{Named: film("Glasshouse", 2015), Folder: films})
	f.must(f.sorter, "two.mkv", Order{})
	if _, _, err := f.Rehome(t.Context(), f.sorter, media.MediaMovie, 2); !errors.Is(err, ErrMixed) {
		t.Errorf("two titles are merged: %v", err)
	}
}

// Renaming the directory takes nothing along that is not known to belong to the title.
func TestOnlyWhatBelongsToTheTitleGoesAlong(t *testing.T) {
	f := newFixture(t)
	f.put("films/Diverse/Seltsamer Abend.mkv", "1080 100 h264", 800)
	f.put("films/Diverse/Seltsamer Abend.de.srt", "", 80)
	f.put("films/Diverse/Steuer.pdf", "", 80)
	f.usual()
	at := "films/Diverse/Seltsamer Abend.mkv"
	if _, err := f.files.Assign(t.Context(), f.sorter, inventory.Decision{File: f.known(at).ID, Named: &inventory.Named{Kind: media.MediaMovie, Name: "Seltsamer Abend"}}); err != nil {
		t.Fatal(err)
	}
	f.link(at, media.MediaMovie, 2)
	p, _, err := f.Rehome(t.Context(), f.sorter, media.MediaMovie, 2)
	if err != nil {
		t.Fatal(err)
	}
	f.confirm(f.sorter, p.ID)
	if want := []string{"films/Diverse/Steuer.pdf", "films/Glasshouse (2015)/Seltsamer Abend.de.srt", "films/Glasshouse (2015)/Seltsamer Abend.mkv"}; !slices.Equal(f.tree(), want) {
		t.Errorf("%q", f.tree())
	}
	// A video no scan has seen yet can be anything.
	f.put("in/Port.Lights.E01.mkv", "1080 50 h264", 400)
	f.ready()
	f.name(f.sorter, "Port.Lights.E01.mkv", Naming{Named: inventory.Named{Kind: media.MediaSeries, Name: "Port Lights"}, Folder: f.entryFolder("shows")})
	f.must(f.sorter, "Port.Lights.E01.mkv", Order{})
	f.link("shows/Port Lights/Season 01/Port.Lights.E01.mkv", media.MediaSeries, 11)
	f.put("shows/Port Lights/Eiswelten.S01E01.mkv", "1080 50 h264", 900)
	if _, _, err := f.Rehome(t.Context(), f.sorter, media.MediaSeries, 11); !errors.Is(err, ErrMixed) {
		t.Errorf("%v", err)
	}
}

// Nobody knows what a complete one is like, so no file of such a title replaces another.
func TestFilesOfAnOwnTitleAreNeverVersions(t *testing.T) {
	f := newFixture(t)
	f.usual()
	films := f.entryFolder("films")
	f.put("films/Something/Something.1080p.mkv", "1080 50 h264", 900)
	f.put("films/Something/Something.720p.mkv", "720 50 h264", 500)
	f.scan()
	for _, at := range []string{"films/Something/Something.1080p.mkv", "films/Something/Something.720p.mkv"} {
		if _, err := f.files.Assign(t.Context(), f.sorter, inventory.Decision{File: f.known(at).ID, Named: &inventory.Named{Kind: media.MediaMovie, Name: "Something"}}); err != nil {
			t.Fatal(err)
		}
	}
	f.put("in/Something.2160p.mkv", "2160 50 hevc", 700)
	f.ready()
	f.name(f.deleter, "Something.2160p.mkv", Naming{Named: film("Something", 0), Folder: films})
	m := f.entry("Something.2160p.mkv").Main()
	if len(m.Clashes) != 2 {
		t.Fatalf("%+v", m)
	}
	for _, c := range m.Clashes {
		if c.Replaceable || c.Covers {
			t.Errorf("%+v", c)
		}
	}
	for _, how := range []string{ClashReplace, ClashDiscard} {
		if out, err := f.sort(f.deleter, "Something.2160p.mkv", Order{Clash: how}); err == nil {
			t.Errorf("%s: %+v", how, out)
		}
	}
	if _, _, err := f.RemoveVersions(t.Context(), f.deleter, []int64{f.known("films/Something/Something.720p.mkv").ID}); err == nil {
		t.Error("one is deleted because of the other")
	}
}

// The language model learns nothing about hidden folders and only fills in the form.
func TestTheLanguageModelOnlySuggestsATitle(t *testing.T) {
	f := newFixture(t)
	f.usual()
	docs := f.folder("docs", domain.RoleDocs, false)
	f.folder("safe", domain.RoleMovies, true)
	var asked atomic.Value
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		asked.Store(string(raw))
		said := `{"type":"movie","title":"Silent Peat","year":null,"confidence":1,"reason":"a recording","documentary":true,"library":"docs"}`
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": said}, "finish_reason": "stop"}}})
	}))
	t.Cleanup(model.Close)
	if _, err := f.cfg.UpdateGlobals(func(c *config.Settings) error {
		c.AI.Enabled, c.AI.Endpoint, c.AI.Model = true, model.URL, "small"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.settings(func(v *Settings) { v.Auto, v.Threshold, v.UseAI = true, 50, true })
	f.put("in/sp_tape_final.mkv", "1080 50 h264", 400)
	f.ready()
	f.ready()
	question, _ := asked.Load().(string)
	if !strings.Contains(question, "docs") || strings.Contains(question, "safe") {
		t.Fatalf("%q", question)
	}
	e := f.entry("sp_tape_final.mkv")
	if e.State != StateReview || e.Main().Known() || !f.has("in/sp_tape_final.mkv") || len(must(f.files.Own(t.Context(), f.admin))) != 0 {
		t.Fatalf("it decided: %s, %+v", e.State, e.Main())
	}
	if e.AI == nil || e.AI.Title != "Silent Peat" || !e.AI.Docs || e.AI.Folder != docs {
		t.Errorf("%+v", e.AI)
	}
}

// What an administrator says about a visible download can be a secret as well.
func TestAnEntryForAHiddenFolderIsConcealed(t *testing.T) {
	f := newFixture(t)
	f.usual()
	safe := f.folder("safe", domain.RoleMovies, true)
	f.put("in/tape.mkv", "1080 100 h264", 800)
	f.ready()
	f.name(f.admin, "tape.mkv", Naming{Named: film("Private Evening", 1987), Folder: safe})
	for _, who := range []domain.Actor{f.sorter, f.watcher} {
		if d, err := f.Detail(t.Context(), who, f.entry("tape.mkv").ID); err == nil {
			t.Errorf("%s sees %+v", who.Label, d.Main())
		}
		if list := f.sees(who, ShowReview); len(list) != 0 {
			t.Errorf("%s sees %q", who.Label, list)
		}
	}
}

// A plan waits for a while. What somebody decides in the meantime counts.
func TestAnOlderPlanDoesNotWin(t *testing.T) {
	f := newFixture(t)
	f.usual()
	films := f.entryFolder("films")
	docs := f.folder("docs", domain.RoleDocs, false)
	f.put("films/Glasshouse (2015)/Glasshouse.2015.2160p.mkv", "2160 100 hevc", 900)
	f.scan()
	f.put("in/Glasshouse.2015.720p.mkv", "720 100 h264", 400)
	f.put("in/five.mkv", "1080 50 h264", 420)
	for i, n := range []string{"one", "two", "three", "four"} {
		f.put("in/"+n+".mkv", "1080 100 h264", 800+i)
	}
	f.ready()
	open := func(n, title string, o Order) string {
		f.name(f.sorter, n+".mkv", Naming{Named: film(title, 0), Folder: films})
		return f.must(f.sorter, n+".mkv", o).Plan.ID
	}
	unseen := Order{Shown: map[string]string{}}
	one, two := open("one", "Alpha Night", unseen), open("two", "Beta Night", unseen)
	f.name(f.admin, "one.mkv", Naming{Named: film("Gamma Night", 0), Folder: films})
	if err := f.Keep(t.Context(), f.admin, f.entry("two.mkv").ID, true); err != nil {
		t.Fatal(err)
	}
	// The same title, but another number and folder.
	series := Naming{Named: inventory.Named{Kind: media.MediaSeries, Name: "Port Lights"}, Folder: f.entryFolder("shows"), Season: 1, Episodes: []int{1}}
	f.name(f.sorter, "five.mkv", series)
	five := f.must(f.sorter, "five.mkv", unseen).Plan.ID
	time.Sleep(2 * time.Millisecond)
	series.Folder, series.Season = docs, 2
	f.name(f.admin, "five.mkv", series)
	// Discarded as a version of a title somebody has corrected since.
	discard := f.must(f.deleter, "Glasshouse.2015.720p.mkv", Order{Clash: ClashDiscard}).Plan
	if err := f.Rename(t.Context(), f.admin, f.entry("Glasshouse.2015.720p.mkv").ID, media.MediaMovie, 5); err != nil || !discard.Deletes() {
		t.Fatal(err)
	}
	if _, _, err := f.Confirm(t.Context(), f.deleter, discard.ID); !errors.Is(err, ErrChanged) {
		t.Errorf("discard: %v", err)
	}
	for _, id := range []string{one, two, five} {
		if _, _, err := f.Confirm(t.Context(), f.sorter, id); !errors.Is(err, ErrChanged) {
			t.Errorf("%v", err)
		}
	}
	// Two plans can want the same new directory.
	three, four := open("three", "Delta Night", Order{Dir: "Shared"}), open("four", "Epsilon Night", Order{Dir: "Shared"})
	f.confirm(f.sorter, three)
	if _, _, err := f.Confirm(t.Context(), f.sorter, four); !errors.Is(err, ErrMixed) {
		t.Errorf("%v", err)
	}
	f.idle()
	if want := []string{"films/Glasshouse (2015)/Glasshouse.2015.2160p.mkv", "films/Shared/three.mkv", "in/Glasshouse.2015.720p.mkv", "in/five.mkv", "in/four.mkv", "in/one.mkv", "in/two.mkv"}; !slices.Equal(f.tree(), want) {
		t.Errorf("%q", f.tree())
	}
}

func TestANewDirectoryDecidesNothing(t *testing.T) {
	f := newFixture(t)
	f.put("films/Kiste/clip.mkv", "2160 100 h264", 900)
	f.put("shows/Neon Harbour (2015)/Staffel 1/Neon.Harbour.S01E01.mkv", "1080 50 h264", 900)
	f.put("shows/Quelle.mkv", "1080 50 h264", 800)
	f.usual()
	f.put("in/Harbour.Evening.mkv", "1080 100 h264", 800)
	f.ready()
	f.name(f.sorter, "Harbour.Evening.mkv", Naming{Named: film("Harbour Evening", 0), Folder: f.entryFolder("films")})
	f.must(f.sorter, "Harbour.Evening.mkv", Order{})
	f.scan()
	f.link("films/Harbour Evening/Harbour.Evening.mkv", media.MediaMovie, 2)
	for _, at := range []string{"films/Harbour Evening/Harbour.Evening.mkv", "films/Kiste/clip.mkv"} {
		if _, err := f.files.Assign(t.Context(), f.sorter, inventory.Decision{File: f.known(at).ID, Kind: media.MediaMovie, TMDBID: 2}); err != nil {
			t.Fatal(err)
		}
	}
	// Another program moves an assigned file here, which makes it uncertain.
	if err := os.Rename(filepath.Join(f.root, "films/Kiste/clip.mkv"), filepath.Join(f.root, "films/Harbour Evening/clip.mkv")); err != nil {
		t.Fatal(err)
	}
	f.scan()
	rehome := func(kind string, id int64) domain.Plan {
		p, _, err := f.Rehome(t.Context(), f.sorter, kind, id)
		if err != nil {
			t.Fatal(err)
		}
		return f.confirm(f.sorter, p.ID)
	}
	rehome(media.MediaMovie, 2)
	if v := f.known("films/Glasshouse (2015)/clip.mkv"); !inventory.Misplaced(v) || len(f.deletable()) != 0 {
		t.Errorf("certain: %+v, deletable %q", v, f.deletable())
	}
	// A season that is there already keeps its directory.
	if _, err := f.files.Assign(t.Context(), f.sorter, inventory.Decision{File: f.known("shows/Quelle.mkv").ID, Named: &inventory.Named{Kind: media.MediaSeries, Name: "Port Lights"}, Number: true, Season: 1, Episodes: []int{2}}); err != nil {
		t.Fatal(err)
	}
	f.link("shows/Quelle.mkv", media.MediaSeries, 11)
	if p := rehome(media.MediaSeries, 11); p.Steps[0].Target != "shows/Neon Harbour (2015)/Staffel 1/Quelle.mkv" {
		t.Errorf("%s", p.Steps[0].Target)
	}
}

// Every way in which a file nobody has confirmed could start to look certain.
func TestTheDoubtAboutAConnectedTitleLasts(t *testing.T) {
	f := newFixture(t)
	for _, n := range []string{"1", "2", "3"} {
		f.put("shows/Neon Harbour (2015)/Season 01/Neon.Harbour.S01E0"+n+".mkv", "1080 50 h264", 900)
	}
	f.usual()
	f.put("in/E01.mkv", "2160 50 hevc", 400)
	f.put("in/Loose.mkv", "2160 50 hevc", 410)
	f.ready()
	f.scan()
	series := inventory.Named{Kind: media.MediaSeries, Name: "Port Lights"}
	f.name(f.sorter, "E01.mkv", Naming{Named: series, Folder: f.entryFolder("shows"), Season: 1, Episodes: []int{1}})
	f.must(f.sorter, "E01.mkv", Order{})
	// Named on its own page while it is still in the download folder.
	if _, err := f.files.Assign(t.Context(), f.sorter, inventory.Decision{File: f.known("in/Loose.mkv").ID, Named: &series, Number: true, Season: 1, Episodes: []int{3}}); err != nil {
		t.Fatal(err)
	}
	f.settings(func(v *Settings) { v.Auto, v.Threshold = true, 50 })
	f.link("shows/Port Lights/Season 01/E01.mkv", media.MediaSeries, 11)
	if err := f.Refresh(t.Context(), f.sorter, f.entry("Loose.mkv").ID); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		f.look(24 * time.Hour)
	}
	if e := f.entry("Loose.mkv"); e.State != StateReview || !e.Main().Unsure || !f.has("in/Loose.mkv") {
		t.Fatalf("sorted without a person: %s, %+v", e.State, e.Main())
	}
	if out, err := f.sort(f.deleter, "Loose.mkv", Order{Clash: ClashReplace}); err == nil {
		t.Fatalf("it replaces the real episode: %+v", out)
	}
	if out := f.must(f.sorter, "Loose.mkv", Order{Clash: ClashBoth}); !out.Started {
		t.Fatalf("%+v", out)
	}
	// Recognized because of the directory.
	f.put("shows/Port Lights/Season 01/S01E02.mkv", "2160 50 hevc", 500)
	doubt := func(when string) {
		t.Helper()
		f.scan()
		f.scan()
		if got := f.deletable(); len(got) != 0 {
			t.Errorf("%s: deletable: %q", when, got)
		}
	}
	doubt("in the old directory")
	p, _, err := f.Rehome(t.Context(), f.sorter, media.MediaSeries, 11)
	if err != nil {
		t.Fatal(err)
	}
	f.confirm(f.sorter, p.ID)
	doubt("in the new directory")
	if _, err := f.st.ResetData(t.Context(), store.ResetMedia); err != nil {
		t.Fatal(err)
	}
	doubt("after everything was read again")
	if v := f.known("shows/Neon Harbour (2015)/Season 01/Neon.Harbour.S01E01.mkv"); v.TMDBID != 11 || inventory.Misplaced(v) {
		t.Errorf("the real one became uncertain: %+v", v)
	}
}

// What came of a connected title does not tear apart what was there before.
func TestTheRealTitleStaysAsItIs(t *testing.T) {
	f := newFixture(t)
	f.put("shows/Neon Harbour/Season 01/Neon.Harbour.S01E01.mkv", "1080 50 h264", 900)
	f.usual()
	for i, n := range []string{"First", "Later", "Harbour.Evening"} {
		f.put("in/"+n+".mkv", "2160 100 hevc", 400+i)
	}
	f.ready()
	n := Naming{Named: inventory.Named{Kind: media.MediaSeries, Name: "Port Lights"}, Folder: f.entryFolder("shows"), Season: 1, Episodes: []int{5}}
	f.name(f.sorter, "First.mkv", n)
	f.must(f.sorter, "First.mkv", Order{})
	n.Episodes = []int{6}
	f.name(f.sorter, "Later.mkv", n)
	f.link("shows/Port Lights/Season 01/First.mkv", media.MediaSeries, 11)
	if err := f.Refresh(t.Context(), f.sorter, f.entry("Later.mkv").ID); err != nil {
		t.Fatal(err)
	}
	f.must(f.sorter, "Later.mkv", Order{Dir: "Neon Harbour"})
	if m := must(f.Misnamed(t.Context(), f.sorter, media.MediaSeries, 11)); m == nil || !slices.Equal(m.From, []string{"shows/Port Lights"}) || !f.has("shows/Neon Harbour/Season 01/Later.mkv") {
		t.Errorf("%+v, %q", m, f.tree())
	}
	// A remake in the directory of a connected movie is still another movie.
	f.name(f.sorter, "Harbour.Evening.mkv", Naming{Named: film("Harbour Evening", 0), Folder: f.entryFolder("films")})
	f.must(f.sorter, "Harbour.Evening.mkv", Order{})
	f.link("films/Harbour Evening/Harbour.Evening.mkv", media.MediaMovie, 2)
	f.put("films/Harbour Evening/Glasshouse.1998.1080p.mkv", "1080 100 h264", 900)
	f.scan()
	if v := f.known("films/Harbour Evening/Glasshouse.1998.1080p.mkv"); v.TMDBID == 2 {
		t.Errorf("%+v", v)
	}
}

var _ library.Files = (*inventory.Service)(nil)
