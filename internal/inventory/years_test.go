//go:build unix

package inventory

import (
	"database/sql"
	"errors"
	"slices"
	"testing"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

// server lets a media server say which titles files belong to. It sees the folders below
// another root.
func (f *fixture) server(items ...media.Item) {
	f.t.Helper()
	settings := f.cfg.Get()
	if _, ok := settings.Source("home"); !ok {
		settings.Sources = append(settings.Sources, config.Source{ID: "home", Type: media.Jellyfin, Name: "Home", Enabled: true, Jellyfin: config.JellyfinSettings{URL: "https://media.example.test", APIKey: "x"}, Libraries: []config.Library{{ID: "all", Name: "All", Enabled: true}}})
		if err := f.cfg.Save(settings); err != nil {
			f.t.Fatal(err)
		}
	}
	for i := range items {
		items[i].References = []media.Reference{{ID: "home", Type: media.Jellyfin, Name: "Home", LibraryID: "home/all"}}
	}
	src, _ := f.cfg.Get().Source("home")
	if err := f.st.SaveSourceAttempt(f.t.Context(), src.ID, src.Fingerprint(), &media.Snapshot{Items: items}, ""); err != nil {
		f.t.Fatal(err)
	}
}

func onServer(id, tmdb, name string, year int, at string) media.Item {
	return media.Item{ID: id, Name: name, Type: media.Movie, ProductionYear: year, ProviderIDs: map[string]string{"Tmdb": tmdb}, Path: "/media/" + at}
}

func (f *fixture) sql(query string, args ...any) {
	f.t.Helper()
	db, err := sql.Open("sqlite", "file:"+f.store.Path())
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(query, args...); err != nil {
		f.t.Fatal(err)
	}
}

const (
	original = "Filme/Glasshouse.1998.720p.mkv"
	remake   = "Filme/Glasshouse.2020.1080p.mkv"
	lantern  = "Filme/Lantern.2009.1080p.mkv"
	voyage   = "Filme/2001.Voyage.To.Nowhere.1080p.mkv"
)

// confused is a server that takes a remake for the original and a movie for another one.
func confused(t *testing.T) *fixture {
	f := newFixture(t)
	f.server(
		onServer("a", "2", "Glasshouse", 1998, original), onServer("b", "2", "Glasshouse", 1998, remake),
		onServer("c", "8", "Another Lantern", 1980, lantern), onServer("d", "7", "2001: Voyage To Nowhere", 1968, voyage),
	)
	f.put(original, 100, "720 100 h264 de")
	f.put(remake, 300, "1080 100 h264 de")
	f.put(lantern, 100, "1080 100 h264 de")
	f.put(voyage, 100, "1080 100 h264 de")
	return f
}

func (f *fixture) sorted(when string) {
	f.t.Helper()
	for at, id := range map[string]int64{original: 2, remake: 3, voyage: 7} {
		if r := f.find(at); r.TMDBID != id || r.Match != domain.FileFound {
			f.t.Errorf("%s: %s is %d, %s", when, at, r.TMDBID, r.Match)
		}
	}
	if r := f.find(lantern); r.TMDBID != 0 || r.Match != domain.FileReview || r.Reason != domain.DoubtYear {
		f.t.Errorf("%s: %+v", when, r.File)
	}
	if groups, err := f.AllVersions(f.t.Context(), f.admin); err != nil || len(groups) != 0 {
		f.t.Errorf("%s: %d groups, %v", when, len(groups), err)
	}
}

func TestAMediaServerCanBeWrong(t *testing.T) {
	f := confused(t)
	// The number on the start page is kept, but follows files and servers at once.
	count := func(who domain.Actor, want int) {
		t.Helper()
		for range 2 {
			if n, err := f.ConflictCount(t.Context(), who); err != nil || n != want {
				t.Errorf("%d counted, want %d, %v", n, want, err)
			}
		}
	}
	id := f.folder("Filme", domain.RoleMovies, false)
	f.read(id)
	f.sorted("first scan")

	list, err := f.Conflicts(t.Context(), f.viewer)
	if err != nil || len(list) != 2 {
		t.Fatalf("%+v, %v", list, err)
	}
	count(f.viewer, 2)
	if c := list[0]; c.File.Path != "Glasshouse.2020.1080p.mkv" || c.Said != 2020 || c.Server.Year != 1998 || c.File.TMDBID != 3 {
		t.Errorf("%+v", c)
	}
	if c := list[1]; c.File.Path != "Lantern.2009.1080p.mkv" || c.Server.Name != "Another Lantern" || c.File.TMDBID != 0 {
		t.Errorf("%+v", c)
	}
	if _, err := f.Conflicts(t.Context(), f.member); err == nil {
		t.Error("somebody without a permission sees them")
	}
	if _, err := f.ConflictCount(t.Context(), f.member); err == nil {
		t.Error("somebody without a permission learns how many there are")
	}
	// The server is right after all.
	if _, err := f.Assign(t.Context(), f.sorter, Decision{File: f.find(lantern).ID, Kind: media.MediaMovie, TMDBID: 8}); err != nil {
		t.Fatal(err)
	}
	f.read(id)
	if r := f.find(lantern); r.Match != domain.FileManual || r.TMDBID != 8 {
		t.Errorf("%+v", r.File)
	}
	if list, err := f.Conflicts(t.Context(), f.viewer); err != nil || len(list) != 1 {
		t.Errorf("%+v, %v", list, err)
	}
	count(f.viewer, 1)
	// What is no title is not looked at any more.
	if _, err := f.Assign(t.Context(), f.sorter, Decision{File: f.find(lantern).ID, Ignore: true}); err != nil {
		t.Fatal(err)
	}
	if list, err := f.Conflicts(t.Context(), f.viewer); err != nil || len(list) != 1 {
		t.Errorf("%+v, %v", list, err)
	}
	count(f.viewer, 1)
	// Once the server is corrected nothing is left to say.
	f.server(onServer("a", "2", "Glasshouse", 1998, original), onServer("b", "3", "Glasshouse", 2020, remake))
	if list, err := f.Conflicts(t.Context(), f.viewer); err != nil || len(list) != 0 {
		t.Errorf("%+v, %v", list, err)
	}
	count(f.viewer, 0)
	// Only administrators know about files in a hidden folder.
	f.put("Tresor/Glasshouse.2020.720p.mkv", 100, "720 100 h264 de")
	f.server(onServer("b", "2", "Glasshouse", 1998, "Tresor/Glasshouse.2020.720p.mkv"))
	f.read(f.folder("Tresor", domain.RoleMovies, true))
	if list, _ := f.Conflicts(t.Context(), f.viewer); len(list) != 0 {
		t.Errorf("%+v", list)
	}
	count(f.viewer, 0)
	if list, _ := f.Conflicts(t.Context(), f.admin); len(list) != 1 {
		t.Errorf("%+v", list)
	}
	count(f.admin, 1)
}

// Whatever was assigned before the names were compared is looked at again, without opening
// a file, and does not count until then.
func TestWrongAssignmentsAreTakenBackAfterAnUpdate(t *testing.T) {
	for _, parser := range []int{1, 2, 3, 4} {
		f := confused(t)
		f.put("Filme/Unnamed.2017.mkv", 100, "720 100 h264 de")
		id := f.folder("Filme", domain.RoleMovies, false)
		f.read(id)
		if _, err := f.Assign(t.Context(), f.sorter, Decision{File: f.find("Unnamed.2017.mkv").ID, Kind: media.MediaMovie, TMDBID: 2}); err != nil {
			t.Fatal(err)
		}
		f.prober.count()
		f.sql(`UPDATE files SET parser = ?, parsed = json_remove(parsed, '$.ownYear', '$.aboveYear') WHERE ? < 4`, parser, parser)
		f.sql(`UPDATE files SET match = 'found', reason = '', title_id = (SELECT id FROM titles WHERE tmdb_id = 2) WHERE match <> 'manual' AND path LIKE 'Glasshouse%'`)
		f.sql(`UPDATE files SET match = 'found', reason = '', title_id = (SELECT id FROM titles WHERE tmdb_id = 8) WHERE path LIKE 'Lantern%'`)
		f.forget()

		// Before the first scan.
		if r := f.find(remake); r.Match != domain.FileReview || r.Reason != domain.DoubtYear || r.TMDBID != 0 {
			t.Errorf("%d: %+v", parser, r.File)
		}
		if groups, err := f.AllVersions(t.Context(), f.admin); err != nil || len(groups) != 0 {
			t.Errorf("%d: %d groups, %v", parser, len(groups), err)
		}
		if err := f.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		// Lists and wishes learn what the folders have from this.
		disk, err := f.st.SourceSnapshot(t.Context(), media.Disk, media.Disk)
		if err != nil || disk.Snapshot == nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(disk.Snapshot.Items, func(i media.Item) bool { return i.TMDBID() == 8 }) || !slices.ContainsFunc(disk.Snapshot.Items, func(i media.Item) bool { return i.TMDBID() == 2 }) {
			t.Errorf("%d: %+v", parser, disk.Snapshot.Items)
		}
		f.read(id)
		f.sorted("after the update")
		if n := f.prober.count(); n != 0 {
			t.Errorf("%d: %d files were examined again", parser, n)
		}
		if r := f.find("Unnamed.2017.mkv"); r.Match != domain.FileManual || r.TMDBID != 2 {
			t.Errorf("%d: %+v", parser, r.File)
		}
	}
}

// A person can be wrong as well, and so can the directory a file lies in.
func TestFilesOfDifferentYearsAreNoVersions(t *testing.T) {
	f := newFixture(t)
	paths := []string{"Glasshouse (1998)/Glasshouse.1998.720p.mkv", "Glasshouse (1998)/Glasshouse.1999.1080p.mkv", "Glasshouse (1998)/Glasshouse.2020.1080p.mkv", "Glasshouse (1998)/Glasshouse.2020.720p.mkv", "Glashaus/glashaus.mkv"}
	for i, at := range paths {
		f.put("Filme/"+at, 100+i, "720 100 h264 de")
	}
	f.read(f.folder("Filme", domain.RoleMovies, false))
	if r := f.find(paths[2]); r.TMDBID != 3 {
		t.Errorf("the name of the file counts more than its directory: %+v", r.File)
	}
	for _, at := range paths {
		if _, err := f.Assign(t.Context(), f.sorter, Decision{File: f.find(at).ID, Kind: media.MediaMovie, TMDBID: 2}); err != nil {
			t.Fatal(err)
		}
	}
	groups, err := f.AllVersions(t.Context(), f.admin)
	if err != nil || len(groups) != 2 {
		t.Fatalf("%d groups, %v", len(groups), err)
	}
	for _, g := range groups {
		var years []int
		for _, v := range g.Files {
			years = append(years, v.File.Name.OwnYear)
		}
		slices.Sort(years)
		if !slices.Equal(years, []int{1998, 1999}) && !slices.Equal(years, []int{2020, 2020}) {
			t.Errorf("%v are versions", years) // and nobody knows about the one without a year
		}
	}
}

// A series that was made again has the same name as well.
func TestASeriesOfAnotherYear(t *testing.T) {
	f := newFixture(t)
	one := 1
	f.server(media.Item{ID: "s", Name: "Neon Harbour", Type: media.Series, ProductionYear: 1987, ProviderIDs: map[string]string{"Tmdb": "13"}, Episodes: []media.Item{
		{ParentIndexNumber: &one, IndexNumber: &one, Path: "/media/Serien/Neon Harbour (2015)/Season 1/Neon.Harbour.S01E01.mkv"},
		{ParentIndexNumber: &one, IndexNumber: &one, Path: "/media/Serien/Neon Harbour (1987)/Season 1/Neon.Harbour.S01E01.720p.mkv"}}})
	f.put("Serien/Neon Harbour (2015)/Season 1/Neon.Harbour.S01E01.mkv", 100, "")
	f.put("Serien/Neon Harbour (1987)/Season 1/Neon.Harbour.S01E01.720p.mkv", 100, "")
	f.read(f.folder("Serien", domain.RoleSeries, false))
	if a, b := f.find("Neon.Harbour.S01E01.mkv"), f.find("Neon.Harbour.S01E01.720p.mkv"); a.TMDBID != 11 || b.TMDBID != 13 {
		t.Errorf("%d and %d", a.TMDBID, b.TMDBID)
	}
	if list, err := f.Conflicts(t.Context(), f.viewer); err != nil || len(list) != 1 || list[0].Server.Year != 1987 {
		t.Errorf("%+v, %v", list, err)
	}
}

// Without a key nobody can be asked, but what is wrong is known.
func TestAWrongServerWithoutTMDB(t *testing.T) {
	f := confused(t)
	settings := f.cfg.Get()
	settings.TMDB.APIKey = ""
	if err := f.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	f.read(f.folder("Filme", domain.RoleMovies, false))
	if r := f.find(remake); r.Match != domain.FileReview || r.Reason != domain.DoubtYear {
		t.Errorf("%+v", r.File)
	}
	if r := f.find(voyage); r.TMDBID != 7 {
		t.Errorf("%+v", r.File)
	}
}

// Once the server is right, or somebody can be asked, no person is needed any more.
func TestACorrectedServerIsBelieved(t *testing.T) {
	f := confused(t)
	id := f.folder("Filme", domain.RoleMovies, false)
	f.read(id)
	f.server(onServer("c", "9", "Lantern", 2009, lantern))
	f.read(id)
	if r := f.find(lantern); r.TMDBID != 9 || r.Match != domain.FileFound {
		t.Errorf("%+v", r.File)
	}
}

// If nobody can be asked, what is in the list stays there.
func TestAPauseOfTMDBHidesNothing(t *testing.T) {
	f := confused(t)
	id := f.folder("Filme", domain.RoleMovies, false)
	f.read(id)
	f.tmdb.fail = errors.New("no connection")
	_ = f.scan(t.Context(), scanPayload{Folder: id})
	if r := f.find(lantern); r.Match != domain.FileReview || r.Reason != domain.DoubtYear {
		t.Errorf("%+v", r.File)
	}
}

// The second season of a series that was made again is not the fifth of the old one, but
// the year of a season is no other series.
func TestTheYearInTheNameOfAnEpisode(t *testing.T) {
	f := newFixture(t)
	number := func(n int) *int { return &n }
	dir := "Serien/Neon Harbour/Season 5/"
	f.server(media.Item{ID: "a", Name: "Neon Harbour", Type: media.Series, ProductionYear: 2010, ProviderIDs: map[string]string{"Tmdb": "15"}, Episodes: []media.Item{
		{ParentIndexNumber: number(5), IndexNumber: number(1), Path: "/media/" + dir + "Neon.Harbour.S05E01.720p.mkv"}, {ParentIndexNumber: number(5), IndexNumber: number(1), Path: "/media/" + dir + "Neon.Harbour.2015.S05E01.1080p.mkv"},
		{ParentIndexNumber: number(5), IndexNumber: number(2), Path: "/media/" + dir + "Neon.Harbour.2018.S05E02.1080p.mkv"}}})
	for _, name := range []string{"Neon.Harbour.S05E01.720p.mkv", "Neon.Harbour.2015.S05E01.1080p.mkv", "Neon.Harbour.2018.S05E02.1080p.mkv"} {
		f.put(dir+name, 100, "")
	}
	id := f.folder("Serien", domain.RoleSeries, false)
	for range 2 {
		f.read(id)
		for name, want := range map[string]int64{"Neon.Harbour.S05E01.720p.mkv": 15, "Neon.Harbour.2015.S05E01.1080p.mkv": 11, "Neon.Harbour.2018.S05E02.1080p.mkv": 15} {
			if r := f.find(name); r.TMDBID != want || r.Match != domain.FileFound {
				t.Errorf("%s: %d %s", name, r.TMDBID, r.Match)
			}
		}
		if groups, err := f.AllVersions(t.Context(), f.admin); err != nil || len(groups) != 0 {
			t.Errorf("%d groups, %v", len(groups), err)
		}
	}
	if list, err := f.Conflicts(t.Context(), f.viewer); err != nil || len(list) != 1 {
		t.Errorf("%+v, %v", list, err)
	}
}

// A file without a year says nothing against one from another year, its title does.
func TestANewReleaseIsNoVersionOfAFileWithoutAYear(t *testing.T) {
	f := newFixture(t)
	a, b := "Filme/Glasshouse/Glasshouse.mkv", "Filme/Glasshouse/Glasshouse.2020.Remastered.mkv"
	f.server(onServer("a", "2", "Glasshouse", 1998, a), onServer("b", "2", "Glasshouse", 1998, b))
	f.put(a, 100, "")
	f.put(b, 200, "")
	f.read(f.folder("Filme", domain.RoleMovies, false))
	if f.find(a).TMDBID != 2 || f.find(b).TMDBID != 2 {
		t.Errorf("%+v %+v", f.find(a).File, f.find(b).File)
	}
	if groups, err := f.AllVersions(t.Context(), f.admin); err != nil || len(groups) != 0 {
		t.Errorf("%d groups, %v", len(groups), err)
	}
}

// The number of TMDB in a name counts, unless the year says that it is a mistake.
func TestANumberOfAnotherYear(t *testing.T) {
	f := newFixture(t)
	f.put("Filme/Glasshouse (2020) [tmdbid-2]/a.mkv", 100, "")
	f.put("Filme/Glasshouse (1998) [tmdbid-2]/b.mkv", 100, "")
	f.read(f.folder("Filme", domain.RoleMovies, false))
	if r := f.find("a.mkv"); r.Match != domain.FileReview || r.Reason != domain.DoubtYear {
		t.Errorf("%+v", r.File)
	}
	if r := f.find("b.mkv"); r.TMDBID != 2 {
		t.Errorf("%+v", r.File)
	}
}

// A title can have a number in one language only.
func TestANumberInTheOriginalTitle(t *testing.T) {
	f := newFixture(t)
	at := "Filme/Quarry.2000.1080p.mkv"
	f.server(onServer("a", "14", "Quarry 2000", 1975, at))
	f.put(at, 100, "")
	id := f.folder("Filme", domain.RoleMovies, false)
	for range 2 {
		f.read(id)
		if r := f.find(at); r.TMDBID != 14 || r.Match != domain.FileFound {
			t.Errorf("%+v", r.File)
		}
	}
}

// If only the server knows a title with the number, nobody else can say which one it is.
func TestANumberOnlyTheServerKnows(t *testing.T) {
	f := newFixture(t)
	at := "Filme/Limestone.2000.1080p.mkv"
	f.server(onServer("a", "16", "Limestone 2000", 1975, at))
	f.put(at, 100, "")
	id := f.folder("Filme", domain.RoleMovies, false)
	for range 2 {
		f.read(id)
		if r := f.find(at); r.Match != domain.FileReview || r.Reason != domain.DoubtYear {
			t.Errorf("%+v", r.File)
		}
	}
}

// A series of the same name without this season is not meant.
func TestAnotherSeriesNeedsTheSeason(t *testing.T) {
	f := newFixture(t)
	five, one := 5, 1
	at := "Serien/Amber Row/Season 5/Amber.Row.2015.S05E01.mkv"
	f.server(media.Item{ID: "a", Name: "Amber Row", Type: media.Series, ProductionYear: 2010, ProviderIDs: map[string]string{"Tmdb": "18"}, Episodes: []media.Item{{ParentIndexNumber: &five, IndexNumber: &one, Path: "/media/" + at}}})
	f.put(at, 100, "")
	id := f.folder("Serien", domain.RoleSeries, false)
	for range 2 {
		f.read(id)
		if r := f.find(at); r.TMDBID != 18 || r.Match != domain.FileFound {
			t.Errorf("%+v", r.File)
		}
	}
}
