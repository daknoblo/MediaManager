package sorting

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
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
