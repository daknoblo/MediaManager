package inventory

import (
	"errors"
	"slices"
	"testing"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
)

func (f *fixture) titles(who domain.Actor) []library.Listed {
	f.t.Helper()
	l, err := f.lib.Titles(f.t.Context(), who, library.ListQuery{})
	if err != nil {
		f.t.Fatal(err)
	}
	return l.Titles
}

// Files that are in the library already get a title without being touched, several in one step.
// What a media server takes them for does not count any more.
func TestFilesAreNamedByHand(t *testing.T) {
	f := newFixture(t)
	f.put("Dokus/Stille Fluesse/Quelle.mkv", 100, "1080 50 h264 de")
	f.put("Dokus/Stille Fluesse/Teil 10 Muendung.mkv", 110, "1080 50 h264 de")
	f.put("Dokus/Stille Fluesse/Teil 2 Delta.mkv", 120, "1080 50 h264 de")
	f.put("Dokus/Lose Aufnahme.mkv", 130, "1080 50 h264 de")
	id := f.folder("Dokus", domain.RoleDocs, false)
	server := media.Item{ID: "s", Name: "Quite Something Else", Type: media.Movie, ProductionYear: 2001, Path: "/media/Dokus/Stille Fluesse/Quelle.mkv", ProviderIDs: map[string]string{"Tmdb": "777"}}
	f.server(server)
	f.read(id)
	before := f.snapshot()
	first := f.find("Lose Aufnahme.mkv")
	named := func(kind, name string) *Named { return &Named{Kind: kind, Docs: true, Name: name} }
	if _, err := f.Assign(t.Context(), f.viewer, Decision{File: first.ID, Named: named(media.MediaMovie, "Lose Aufnahme")}); !errors.Is(err, domain.ErrForbidden) {
		t.Errorf("without the module: %v", err)
	}
	if n, err := f.Assign(t.Context(), f.sorter, Decision{File: first.ID, Named: named(media.MediaMovie, "Lose Aufnahme")}); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	delta := f.find("Teil 2 Delta.mkv")
	choice, err := f.Choose(t.Context(), f.sorter, delta.ID, "", "")
	if err != nil || choice.Beside < 2 || choice.Dir != "Stille Fluesse" {
		t.Fatalf("%+v, %v", choice, err)
	}
	if _, err := f.Assign(t.Context(), f.sorter, Decision{File: delta.ID, Beside: true, Named: named(media.MediaMovie, "Stille Flüsse")}); !errors.Is(err, ErrNumbers) {
		t.Errorf("several files as one movie: %v", err)
	}
	changes := f.changes
	quelle := f.find("Quelle.mkv")
	if quelle.TMDBID == 777 { // the server was believed, so it is no longer unclear
		if _, err := f.Assign(t.Context(), f.sorter, Decision{File: quelle.ID, Named: named(media.MediaSeries, "Stille Flüsse"), Number: true, Season: 1, Episodes: []int{1}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.Assign(t.Context(), f.sorter, Decision{File: delta.ID, Beside: true, Named: named(media.MediaSeries, "Stille Flüsse")}); err != nil {
		t.Fatal(err)
	}
	if f.changes == changes {
		t.Error("gaps are not compared again")
	}
	if f.snapshot() != before {
		t.Fatal("naming touched a file")
	}
	numbers := map[string]int{}
	for _, name := range []string{"Quelle.mkv", "Teil 2 Delta.mkv", "Teil 10 Muendung.mkv"} {
		r := f.find(name)
		if !media.Own(r.TMDBID) || r.TitleName != "Stille Flüsse" || r.Match != domain.FileManual || len(r.Episodes) != 1 {
			t.Fatalf("%s: %+v", name, r.File)
		}
		numbers[name] = r.Episodes[0]
	}
	if numbers["Quelle.mkv"] >= numbers["Teil 2 Delta.mkv"] || numbers["Teil 2 Delta.mkv"] >= numbers["Teil 10 Muendung.mkv"] {
		t.Errorf("%v", numbers)
	}
	// Everybody finds both, and the wrong title of the server is gone.
	for _, who := range []domain.Actor{f.member, f.viewer} {
		list := f.titles(who)
		if len(list) != 2 || !media.Own(list[0].TMDBID) || !media.Own(list[1].TMDBID) || (list[0].Files != nil) != who.Can(domain.LibraryView) {
			t.Errorf("%s: %+v", who.Label, list)
		}
	}
	if owned, err := f.lib.Owned(t.Context()); err != nil || len(owned) != 0 {
		t.Errorf("%v, %v", owned, err)
	}
	if refs, err := f.lib.OwnReferences(t.Context(), []string{"Stille Fluesse/Quelle.mkv"}); err != nil || len(refs) != 1 || refs[0].ID != "home" {
		t.Errorf("where to watch it: %+v, %v", refs, err)
	}
	// Another scan changes nothing, and what comes later to the directory belongs to it.
	f.put("Dokus/Stille Fluesse/Teil 11 Meer.mkv", 140, "1080 50 h264 de")
	f.read(id)
	if r := f.find("Teil 11 Meer.mkv"); r.TitleName != "Stille Flüsse" && r.Match != domain.FileReview {
		t.Errorf("%+v", r.File)
	}
	if r := f.find("Quelle.mkv"); r.Match != domain.FileManual || r.TitleName != "Stille Flüsse" {
		t.Errorf("%+v", r.File)
	}
	// Even if everything about the files is forgotten.
	f.sql(`DELETE FROM files`)
	f.forget()
	f.read(id)
	if r := f.find("Lose Aufnahme.mkv"); r.TitleName != "Lose Aufnahme" || r.Match != domain.FileFound {
		t.Errorf("%+v", r.File)
	}
}

// A single file among others says nothing about its neighbours.
func TestAnOwnTitleDoesNotSpread(t *testing.T) {
	f := newFixture(t)
	f.put("Filme/Diverse/Seltsamer Abend.mkv", 100, "1080 50 h264 de")
	f.put("Filme/Diverse/Ganz Anderes.mkv", 110, "1080 50 h264 de")
	id := f.folder("Filme", domain.RoleMovies, false)
	f.read(id)
	r := f.find("Seltsamer Abend.mkv")
	if _, err := f.Assign(t.Context(), f.sorter, Decision{File: r.ID, Named: &Named{Kind: media.MediaMovie, Name: "Seltsamer Abend"}}); err != nil {
		t.Fatal(err)
	}
	f.put("Filme/Diverse/Noch Etwas.mkv", 120, "1080 50 h264 de")
	f.read(id)
	for _, name := range []string{"Ganz Anderes.mkv", "Noch Etwas.mkv"} {
		if r := f.find(name); r.TMDBID != 0 {
			t.Errorf("%s: %+v", name, r.File)
		}
	}
	// Taking it back forgets the place as well.
	if _, err := f.Assign(t.Context(), f.sorter, Decision{File: r.ID, Ignore: true}); err != nil {
		t.Fatal(err)
	}
	if places, err := f.store.OwnPlaces(t.Context()); err != nil || len(places) != 0 {
		t.Errorf("%v, %v", places, err)
	}
	if list := f.titles(f.viewer); len(list) != 0 {
		t.Errorf("%+v", list)
	}
}

func TestTheSameNameIsTheSameTitle(t *testing.T) {
	f := newFixture(t)
	name := func(who domain.Actor, n Named) int64 {
		t.Helper()
		v, err := f.Name(t.Context(), who, n)
		if err != nil {
			t.Fatal(err)
		}
		return v.TMDBID
	}
	a := name(f.sorter, Named{Kind: media.MediaMovie, Name: "Über den Fluß", Year: 1961})
	ids := []int64{a, name(f.sorter, Named{Kind: media.MediaMovie, Name: "ueber den  fluß", Year: 1961}),
		name(f.sorter, Named{Kind: media.MediaMovie, Name: "Über den Fluß"}), name(f.sorter, Named{Kind: media.MediaSeries, Name: "Über den Fluß", Year: 1961})}
	if ids[1] != a || ids[2] == a || ids[3] == a || ids[2] == ids[3] || slices.ContainsFunc(ids, func(id int64) bool { return id >= 0 }) {
		t.Errorf("%v", ids)
	}
}
