package inventory

import (
	"errors"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/source"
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
	places, err := f.store.OwnPlaces(t.Context())
	for at, title := range places {
		if err != nil || title.TMDBID != 0 {
			t.Errorf("%s: %v, %v", at, title, err)
		}
	}
	if list := f.titles(f.viewer); len(list) != 0 {
		t.Errorf("%+v", list)
	}
}

func (f *fixture) called(who domain.Actor, file, kind, name string, year int) {
	f.t.Helper()
	if _, err := f.Assign(f.t.Context(), who, Decision{File: f.find(file).ID, Named: &Named{Kind: kind, Name: name, Year: year}}); err != nil {
		f.t.Fatal(err)
	}
}

// Even if everything about the files is forgotten, a title of TMDB does not become an own one
// because of a file beside it.
func TestReadingAgainKeepsBothTitles(t *testing.T) {
	for _, first := range []bool{true, false} {
		f := newFixture(t)
		const real, own = "Filme/The Cartographer (2011)/The.Cartographer.2011.mkv", "Filme/The Cartographer (2011)/band.mkv"
		if first {
			f.put(real, 900, "1080 100 h264 de")
		}
		f.put(own, 300, "1080 30 h264 de")
		id := f.folder("Filme", domain.RoleMovies, false)
		f.read(id)
		f.called(f.sorter, "band.mkv", media.MediaMovie, "The Cartographer", 2011)
		if !first {
			// It arrives later and does not count as the own one that has the directory.
			f.put(real, 900, "1080 100 h264 de")
			f.read(id)
			if _, err := f.Assign(t.Context(), f.sorter, Decision{File: f.find("The.Cartographer.2011.mkv").ID, Kind: media.MediaMovie, TMDBID: 1}); err != nil {
				t.Fatal(err)
			}
			f.read(id)
		}
		f.sql(`DELETE FROM files`)
		f.forget()
		f.read(id)
		if r := f.find("The.Cartographer.2011.mkv"); r.TMDBID != 1 {
			t.Errorf("first %v: the movie TMDB knows became %d", first, r.TMDBID)
		}
		if r := f.find("band.mkv"); !media.Own(r.TMDBID) {
			t.Errorf("first %v: the own one became %d", first, r.TMDBID)
		}
	}
}

func TestOneFileCanBeTakenBack(t *testing.T) {
	for _, kind := range []string{media.MediaMovie, media.MediaSeries} {
		f := newFixture(t)
		f.put("Dokus/Fluss/Quelle.mkv", 100, "1080 50 h264 de")
		f.put("Dokus/Fluss/Irrtum.mkv", 110, "1080 50 h264 de")
		id := f.folder("Dokus", domain.RoleDocs, false)
		f.read(id)
		f.called(f.sorter, "Quelle.mkv", kind, "Fluss", 0)
		f.called(f.sorter, "Irrtum.mkv", kind, "Fluss", 0)
		if _, err := f.Assign(t.Context(), f.sorter, Decision{File: f.find("Irrtum.mkv").ID, Reset: true}); err != nil {
			t.Fatal(err)
		}
		f.read(id)
		if r := f.find("Irrtum.mkv"); media.Own(r.TMDBID) {
			t.Errorf("%s: it has the wrong title again", kind)
		}
		if r := f.find("Quelle.mkv"); !media.Own(r.TMDBID) {
			t.Errorf("%s: the other one lost its title", kind)
		}
	}
}

func TestServersHaveNamesOfTheirOwn(t *testing.T) {
	f := newFixture(t)
	f.put("Dokus/Fluss/Quelle.mkv", 100, "1080 50 h264 de")
	id := f.folder("Dokus", domain.RoleDocs, false)
	f.read(id)
	f.called(f.sorter, "Quelle.mkv", media.MediaMovie, "Fluss", 0)
	f.server(media.Item{ID: "s", Name: "Wrong", Type: media.Movie, ProviderIDs: map[string]string{"Tmdb": "777"}, Path: "/media/Dokus/Fluss/Quelle.mkv"})
	settings := f.cfg.Get()
	settings.Sources = append(settings.Sources, config.Source{ID: "away", Type: media.Jellyfin, Name: "Away", Enabled: true, Jellyfin: config.JellyfinSettings{URL: "https://away.example.test", APIKey: "x"}, Libraries: []config.Library{{ID: "all", Name: "All", Enabled: true}}})
	if err := f.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	src, _ := f.cfg.Get().Source("away")
	item := media.Item{ID: "a", Name: "Wrong as well", Type: media.Movie, ProviderIDs: map[string]string{"Tmdb": "778"}, Path: "/srv/knowledge/Fluss/Quelle.mkv", References: []media.Reference{{ID: "away", Type: media.Jellyfin, Name: "Away", LibraryID: "away/all"}}}
	if err := f.store.SaveSourceAttempt(t.Context(), src.ID, src.Fingerprint(), &media.Snapshot{Items: []media.Item{item}}, ""); err != nil {
		t.Fatal(err)
	}
	saved, err := source.Saved(t.Context(), f.store, f.cfg.Get())
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range saved {
		t.Errorf("Saved still has %s, which is the own file", i.Name)
	}
	refs, err := f.lib.OwnReferences(t.Context(), []string{"Fluss/Quelle.mkv"})
	if err != nil || len(refs) != 2 {
		t.Errorf("%d of 2 servers to watch it on", len(refs))
	}
}

// Whoever corrects the name keeps it when everything is read again.
func TestACorrectedNameStays(t *testing.T) {
	f := newFixture(t)
	f.put("Dokus/Quelle.mkv", 100, "1080 50 h264 de")
	f.put("Dokus/Fluss/Delta.mkv", 110, "1080 50 h264 de")
	id := f.folder("Dokus", domain.RoleDocs, false)
	f.read(id)
	names := []string{"Quelle.mkv", "Delta.mkv"}
	for _, n := range names {
		f.called(f.sorter, n, media.MediaSeries, "Stile Fluesse", 0)
		f.called(f.sorter, n, media.MediaSeries, "Stille Fluesse", 0)
	}
	f.sql(`DELETE FROM files`)
	f.forget()
	f.read(id)
	for _, n := range names {
		if r := f.find(n); r.TitleName != "Stille Fluesse" {
			t.Errorf("%s: %q", n, r.TitleName)
		}
	}
}

func TestConnectingNeedsEveryEpisode(t *testing.T) {
	f := newFixture(t)
	f.put("Dokus/Stille Fluesse/Quelle.S01E01.mkv", 100, "1080 50 h264 de")
	id := f.folder("Dokus", domain.RoleDocs, false)
	f.read(id)
	f.called(f.sorter, "Quelle.S01E01.mkv", media.MediaSeries, "Stille Fluesse", 0)
	f.put("Dokus/Stille Fluesse/Stille Fluesse.mkv", 120, "1080 50 h264 de")
	f.read(id)
	if _, err := f.Link(t.Context(), f.sorter, f.find("Quelle.S01E01.mkv").TMDBID, media.MediaSeries, 11); !errors.Is(err, ErrNumbers) {
		t.Errorf("%v", err)
	}
}

// How many files there are in a hidden folder does not show in an answer.
func TestConnectingOnlyCountsWhatSomebodySees(t *testing.T) {
	f := newFixture(t)
	f.put("Filme/Abend/a.mkv", 100, "1080 50 h264 de")
	f.put("Tresor/Abend/b.mkv", 110, "1080 50 h264 de")
	f.read(f.folder("Filme", domain.RoleMovies, false))
	f.read(f.folder("Tresor", domain.RoleMovies, true))
	f.called(f.sorter, "a.mkv", media.MediaMovie, "Abend", 0)
	f.called(f.admin, "b.mkv", media.MediaMovie, "Abend", 0)
	if a, b := f.find("a.mkv"), f.find("b.mkv"); a.TMDBID != b.TMDBID {
		t.Fatalf("two titles: %d, %d", a.TMDBID, b.TMDBID)
	}
	if _, err := f.Link(t.Context(), f.sorter, f.find("a.mkv").TMDBID, media.MediaMovie, 1); err != nil {
		t.Error(err)
	}
}

func TestTheSameNameIsTheSameTitle(t *testing.T) {
	f := newFixture(t)
	name := func(who domain.Actor, n Named) int64 {
		t.Helper()
		v, err := f.Name(t.Context(), who, n, false)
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
