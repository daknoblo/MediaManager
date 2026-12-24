package sorting

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
)

// Another program calls directories as it likes. Its files are found without reading the
// media folders again, but only in directories of the title.
func TestWhatAnotherProgramSortedIsFoundWithoutAScan(t *testing.T) {
	for name, c := range map[string]struct {
		dir     string
		outcome string
		known   bool
	}{
		"without the year":  {"films/Glasshouse", OutcomeOther, true},
		"with dots":         {"films/Glasshouse.2015", OutcomeOther, true},
		"of another year":   {"films/Glasshouse (1998)", OutcomeSearching, false},
		"of another title":  {"films/Greenhouse (2015)", OutcomeSearching, false},
		"below another one": {"films/Collection/Glasshouse (2015)", OutcomeSearching, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.usual()
			f.safety(config.SafetySettings{WhatIf: true})
			f.house()
			f.ready()
			if err := os.MkdirAll(filepath.Join(f.root, c.dir), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(f.root, "in", house, house+".mkv"), filepath.Join(f.root, c.dir, house+".mkv")); err != nil {
				t.Fatal(err)
			}
			f.look(time.Minute)
			result, err := f.Comparison(t.Context(), f.admin, c.outcome, 1)
			if err != nil || len(result.List) != 1 {
				t.Fatalf("%+v %v", result.Counts, err)
			}
			files, err := f.st.Files(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			known := false
			for _, v := range files {
				known = known || (v.Folder+"/"+v.Path == c.dir+"/"+house+".mkv" && v.TMDBID == 2 && v.Tech.Height == 1080)
			}
			if known != c.known {
				t.Errorf("in the library: %v, want %v", known, c.known)
			}
			if !f.has("in/"+house+"/"+house+".nfo") || !f.has(c.dir+"/"+house+".mkv") {
				t.Error("something was changed")
			}
		})
	}
}

// Once the preview mode is off, there is no other program to compare with, and what was
// sorted is not missing.
func TestWhatMediaManagerSortsIsNeitherComparedNorLost(t *testing.T) {
	f := newFixture(t)
	f.usual()
	f.safety(config.SafetySettings{WhatIf: true})
	f.put("in/The.Cartographer.2011.1080p.mkv", "1080 100 h264", 30_000)
	f.ready()
	f.safety(config.SafetySettings{})
	f.must(f.sorter, "The.Cartographer.2011.1080p.mkv", Order{})
	f.look(time.Minute)
	c, err := f.Comparison(t.Context(), f.admin, "", 1)
	if err != nil || c.Total != 0 {
		t.Errorf("compared with itself: %+v %v", c, err)
	}
	if !f.has("films/The Cartographer (2011)/The.Cartographer.2011.1080p.mkv") {
		t.Fatal(f.tree())
	}
	if done, gone := f.sees(f.watcher, ShowDone), f.sees(f.watcher, ShowGone); len(done) != 1 || len(gone) != 0 {
		t.Errorf("done: %v, gone: %v", done, gone)
	}
	tracks, err := f.Tracks(t.Context(), f.watcher)
	if err != nil || len(tracks.List) != 1 || !tracks.List[0].Sorted {
		t.Errorf("%+v %v", tracks.List, err)
	}
}

func (f *fixture) move(from, to string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(f.root, to)), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(f.root, from), filepath.Join(f.root, to)); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) known(at string) *domain.File {
	f.t.Helper()
	files, err := f.st.Files(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	for _, v := range files {
		if v.Folder+"/"+v.Path == at {
			return v
		}
	}
	f.t.Fatalf("%s is not known", at)
	return nil
}

// What MediaManager made of the old name does not count for a file another program has given
// another episode. It would become a version of the real one, and that one could go.
func TestARenumberedEpisodeIsNoVersion(t *testing.T) {
	for name, placed := range map[string]string{"another episode": "Neon Harbour S01E06.mkv", "two episodes": "Neon Harbour S01E05-E06.mkv"} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.usual()
			f.safety(config.SafetySettings{WhatIf: true})
			only := "shows/Neon Harbour/Season 1/Neon Harbour S01E05.mkv"
			f.put(only, "720 100 h264", 20_000)
			f.scan()
			f.put("in/Neon.Harbour.S01E05.1080p.WEB.mkv", "1080 100 h264", 40_000)
			f.ready()
			f.move("in/Neon.Harbour.S01E05.1080p.WEB.mkv", "shows/Neon Harbour/Season 1/"+placed)
			f.look(time.Minute)
			f.scan()
			if v := f.known("shows/Neon Harbour/Season 1/" + placed); len(v.Episodes) == 1 && v.Episodes[0] == 5 {
				t.Errorf("taken for S%02dE%v", v.Season, v.Episodes)
			}
			if name == "another episode" {
				f.safety(config.SafetySettings{})
				if _, _, err := f.RemoveVersions(t.Context(), f.deleter, []int64{f.known(only).ID}); err == nil {
					t.Error("the only copy is offered for deletion")
				}
			}
		})
	}
}

func TestADecisionAboutAFileIsNotOverwritten(t *testing.T) {
	f := newFixture(t)
	f.usual()
	f.safety(config.SafetySettings{WhatIf: true})
	f.put("in/Glasshouse.2015.1080p.mkv", "1080 100 h264", 40_000)
	f.ready()
	at := "films/Glasshouse/Glasshouse.2015.1080p.mkv"
	f.move("in/Glasshouse.2015.1080p.mkv", at)
	f.scan()
	v := f.known(at)
	if err := f.st.AssignFiles(t.Context(), nil, []store.Assignment{{FileID: v.ID}}); err != nil {
		t.Fatal(err)
	}
	if err := f.st.ConcludeScan(t.Context(), v.FolderID, nil, []int64{v.ID}, domain.ProblemPartial); err != nil {
		t.Fatal(err)
	}
	f.look(time.Minute)
	if v := f.known(at); v.Match != domain.FileIgnored {
		t.Errorf("%s, title %d", v.Match, v.TMDBID)
	}
}

// The year a file came with is remembered even if its media folder gets another path.
func TestAYearOutlivesAnotherPathOfTheFolder(t *testing.T) {
	for _, copied := range []bool{false, true} {
		t.Run(fmt.Sprint("copied: ", copied), func(t *testing.T) { yearOutlives(t, copied) })
	}
}

func yearOutlives(t *testing.T, copied bool) {
	f := newFixture(t)
	f.usual()
	entry := "Glasshouse.1998.1080p-GRP"
	f.put("films/Glasshouse (2015)/glasshouse.720p.mkv", "720 100 h264", 20_000)
	f.put("in/"+entry+"/glasshouse.mkv", "1080 100 h264", 40_000)
	f.scan()
	f.ready()
	if err := f.Rename(t.Context(), f.deleter, f.entry(entry).ID, media.MediaMovie, 2); err != nil {
		t.Fatal(err)
	}
	f.must(f.deleter, entry, Order{Clash: ClashBoth})
	if err := f.files.RemoveFolder(t.Context(), f.admin, f.known("films/Glasshouse (2015)/glasshouse.mkv").FolderID); err != nil {
		t.Fatal(err)
	}
	f.move("films", "movies")
	if copied { // without the times of the files
		for _, name := range []string{"glasshouse", "glasshouse.720p"} {
			now := time.Now()
			if err := os.Chtimes(filepath.Join(f.root, "movies/Glasshouse (2015)", name+".mkv"), now, now); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.folder("movies", domain.RoleMovies, false)
	f.scan()
	groups, err := f.files.AllVersions(t.Context(), f.admin)
	if err != nil || len(groups) != 0 {
		t.Errorf("%d groups, %v", len(groups), err)
	}
	for _, name := range []string{"glasshouse", "glasshouse.720p"} {
		if _, _, err := f.RemoveVersions(t.Context(), f.deleter, []int64{f.known("movies/Glasshouse (2015)/" + name + ".mkv").ID}); err == nil {
			t.Errorf("%s is offered for deletion", name)
		}
	}
}

// What a person said about a file in the download folder was about its old name as well.
func TestAnAssignmentOfTheDownloadDoesNotOutliveAnotherName(t *testing.T) {
	f := newFixture(t)
	f.usual()
	f.safety(config.SafetySettings{WhatIf: true})
	only, from, to := "shows/Neon Harbour/Season 1/Neon Harbour S01E05.mkv", "in/Neon.Harbour.S01E05.1080p.WEB.mkv", "shows/Neon Harbour/Season 1/Neon Harbour S01E06.mkv"
	f.put(only, "720 100 h264", 20_000)
	f.put(from, "1080 100 h264", 40_000)
	f.scan()
	v := f.known(from)
	title := &media.Title{Kind: media.MediaSeries, TMDBID: f.known(only).TMDBID, Name: "Neon Harbour"}
	if err := f.st.AssignFiles(t.Context(), title, []store.Assignment{{FileID: v.ID, Season: 1, Episodes: []int{5}}}); err != nil {
		t.Fatal(err)
	}
	f.ready()
	f.move(from, to)
	f.look(time.Minute)
	f.safety(config.SafetySettings{})
	for _, when := range []string{"at once", "after a scan"} {
		if v := f.known(to); v.TMDBID != 0 && len(v.Episodes) == 1 && v.Episodes[0] == 5 {
			t.Errorf("%s: taken for S%02dE%v, %s", when, v.Season, v.Episodes, v.Match)
		}
		if _, _, err := f.RemoveVersions(t.Context(), f.deleter, []int64{f.known(only).ID}); err == nil {
			t.Errorf("%s: the only copy is offered for deletion", when)
		}
		f.scan()
	}
}

// Another program can put a better file where the old one was.
func TestAReplacedFileStaysKnown(t *testing.T) {
	f := newFixture(t)
	f.usual()
	f.safety(config.SafetySettings{WhatIf: true})
	at := housePlace + "Glasshouse.2015.mkv"
	f.put(at, "720 100 h264", 20_000)
	f.scan()
	f.put("in/Glasshouse.2015.mkv", "1080 100 h264", 40_000)
	f.ready()
	f.move("in/Glasshouse.2015.mkv", at)
	f.look(time.Minute)
	if v := f.known(at); v.TMDBID != 2 || v.Size != 40_000 {
		t.Errorf("title %d, %s, %d bytes", v.TMDBID, v.Match, v.Size)
	}
}
