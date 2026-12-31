package sorting

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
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
		if _, err := f.Sort(t.Context(), f.sorter, o.ID, Order{Signature: o.Signature}); err != nil {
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
	f.scan()
	if _, _, err := f.Rehome(t.Context(), f.sorter, media.MediaSeries, 11); !errors.Is(err, ErrMixed) {
		t.Errorf("with a file of another title: %v", err)
	}
	_ = os.Remove(filepath.Join(f.root, "shows/Port Lights/Eiswelten.S01E01.mkv"))
	f.scan()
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

var _ library.Files = (*inventory.Service)(nil)
