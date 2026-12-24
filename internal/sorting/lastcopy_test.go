package sorting

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
)

// protected asserts that the only copy of something is no version of anything else.
func (f *fixture) protected(at string) {
	f.t.Helper()
	f.safety(config.SafetySettings{})
	for _, when := range []string{"at once", "after a scan"} {
		if _, _, err := f.RemoveVersions(f.t.Context(), f.deleter, []int64{f.known(at).ID}); err == nil {
			f.t.Errorf("%s: the only copy is offered for deletion: %s", when, at)
		}
		f.scan()
	}
}

func (f *fixture) assign(at string, kind string, title int64, season int, episodes ...int) {
	f.t.Helper()
	if err := f.st.AssignFiles(f.t.Context(), &media.Title{Kind: kind, TMDBID: title, Name: "x"}, []store.Assignment{{FileID: f.known(at).ID, Season: season, Episodes: episodes}}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) touch(at string) {
	f.t.Helper()
	now := time.Now()
	if err := os.Chtimes(filepath.Join(f.root, at), now, now); err != nil {
		f.t.Fatal(err)
	}
}

// Ways found in a review in which the last copy of something could have been taken for a
// version of something else.
func TestTheLastCopyIsNeverAVersion(t *testing.T) {
	const five, six, load = "shows/Neon Harbour/Season 1/Neon Harbour S01E05.mkv", "shows/Neon Harbour/Season 1/Neon Harbour S01E06.mkv", "in/Neon.Harbour.S01E05.1080p.WEB.mkv"
	begin := func(t *testing.T) *fixture {
		f := newFixture(t)
		f.usual()
		f.safety(config.SafetySettings{WhatIf: true})
		return f
	}
	t.Run("the download folder was added again", func(t *testing.T) {
		f := begin(t)
		f.put(five, "720 100 h264", 20_000)
		f.put(load, "1080 100 h264", 40_000)
		f.scan()
		f.ready()
		if err := f.files.RemoveFolder(t.Context(), f.admin, f.known(load).FolderID); err != nil {
			t.Fatal(err)
		}
		f.folder("in", domain.RoleDownload, false)
		f.scan()
		f.assign(load, media.MediaSeries, 11, 1, 5)
		f.ready()
		f.move(load, six)
		f.look(time.Minute)
		f.protected(five)
	})
	t.Run("the new name says which title it is", func(t *testing.T) {
		f := begin(t)
		f.put(housePlace+"glasshouse.720p.mkv", "720 100 h264", 20_000)
		f.scan()
		f.put("in/Glasshouse.2015.1080p.mkv", "1080 100 h264", 40_000)
		f.ready()
		f.move("in/Glasshouse.2015.1080p.mkv", "films/Glasshouse [tmdbid-3]/Glasshouse.mkv")
		f.look(time.Minute)
		if v := f.known("films/Glasshouse [tmdbid-3]/Glasshouse.mkv"); v.TMDBID == 2 {
			t.Error("the number in the name was ignored")
		}
		f.protected(housePlace + "glasshouse.720p.mkv")
	})
	t.Run("a language model has guessed", func(t *testing.T) {
		f := begin(t)
		f.put("in/Glasshouse.mkv", "1080 100 h264", 40_000)
		f.scan()
		v := f.known("in/Glasshouse.mkv")
		folders, err := f.st.Folders(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		f.move("in/Glasshouse.mkv", "films/Glasshouse/Glasshouse.mkv")
		d := store.SortDecision{FolderID: v.FolderID, Source: "in/Glasshouse.mkv", Size: v.Size, ModTime: v.ModTime.UnixNano(), Title: []byte(`{"titleKind":"movie","tmdbId":2,"title":"Glasshouse","year":2015,"guessed":true}`)}
		if err := f.arrived(t.Context(), d, "films/Glasshouse/Glasshouse.mkv", nil, folders); err != nil {
			t.Fatal(err)
		}
		if v := f.known("films/Glasshouse/Glasshouse.mkv"); v.TMDBID != 0 {
			t.Errorf("the guess counts as found: %d", v.TMDBID)
		}
	})
	t.Run("an episode in another season", func(t *testing.T) {
		f := begin(t)
		f.put(five, "720 100 h264", 20_000)
		from := "in/Neon.Harbour.S01.1080p/E05.mkv"
		f.put(from, "1080 100 h264", 40_000)
		f.scan()
		f.assign(from, media.MediaSeries, 11, 1, 5)
		f.move(from, "shows/Neon Harbour/Season 2/E05.mkv")
		f.scan()
		f.protected(five)
	})
	t.Run("a language model has guessed and a person has said it", func(t *testing.T) {
		f := begin(t)
		f.put(five, "720 100 h264", 20_000)
		f.put(load, "1080 100 h264", 40_000)
		f.scan()
		f.assign(load, media.MediaSeries, 11, 1, 5)
		v := f.known(load)
		folders, err := f.st.Folders(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		f.move(load, six)
		d := store.SortDecision{FolderID: v.FolderID, Source: load, Size: v.Size, ModTime: v.ModTime.UnixNano(), Title: []byte(`{"titleKind":"series","tmdbId":11,"title":"Neon Harbour","year":2015,"season":1,"episodes":[5],"guessed":true}`)}
		if err := f.arrived(t.Context(), d, six, nil, folders); err != nil {
			t.Fatal(err)
		}
		f.protected(five)
	})
	for name, from := range map[string]string{"in its name": "in/Glasshouse.2015.Directors.Cut.1080p.mkv", "two directories above": "in/Glasshouse.2015.Directors.Cut.1080p/film/glasshouse.mkv"} {
		t.Run("a cut only the download had "+name, func(t *testing.T) {
			f := begin(t)
			f.put(housePlace+"glasshouse.720p.mkv", "720 100 h264", 20_000)
			f.scan()
			f.put(from, "1080 100 h264", 40_000)
			f.ready()
			f.move(from, housePlace+"Glasshouse (2015).mkv")
			f.look(time.Minute)
			f.protected(housePlace + "glasshouse.720p.mkv")
		})
	}
	t.Run("a library that was copied and then renamed", func(t *testing.T) {
		f := begin(t)
		f.safety(config.SafetySettings{})
		entry := "Glasshouse.1998.1080p-GRP"
		f.put(housePlace+"glasshouse.720p.mkv", "720 100 h264", 20_000)
		f.put("in/"+entry+"/glasshouse.mkv", "1080 100 h264", 40_000)
		f.scan()
		f.ready()
		if err := f.Rename(t.Context(), f.deleter, f.entry(entry).ID, media.MediaMovie, 2); err != nil {
			t.Fatal(err)
		}
		f.must(f.deleter, entry, Order{Clash: ClashBoth})
		if err := f.files.RemoveFolder(t.Context(), f.admin, f.known(housePlace+"glasshouse.mkv").FolderID); err != nil {
			t.Fatal(err)
		}
		f.move("films", "movies")
		f.touch("movies/Glasshouse (2015)/glasshouse.mkv")
		f.folder("movies", domain.RoleMovies, false)
		f.scan()
		f.move("movies/Glasshouse (2015)/glasshouse.mkv", "movies/Glasshouse (2015)/movie.mkv")
		f.scan()
		f.protected("movies/Glasshouse (2015)/glasshouse.720p.mkv")
	})
}

// A file that was assigned by hand and then put into the directory of another title may be
// that other title. The assignment stays, but nothing goes because of it, in either direction.
func TestAFileInTheDirectoryOfAnotherTitleIsNoReasonToDelete(t *testing.T) {
	const from, to, real = "films/Glasshouse (2015)/GH-master.mkv", "films/Another One/GH-master.mkv", housePlace + "glasshouse.720p.mkv"
	f := newFixture(t)
	f.usual()
	f.safety(config.SafetySettings{})
	f.put(from, "1080 100 h264", 40_000)
	f.put(real, "720 100 h264", 20_000)
	f.scan()
	f.assign(from, media.MediaMovie, 2, 0)
	groups := must(f.files.AllVersions(t.Context(), f.deleter))
	if len(groups) != 1 || groups[0].Blocked != "" {
		t.Fatalf("at its place it is an ordinary version: %+v", groups)
	}
	plan, _, err := f.RemoveVersions(t.Context(), f.deleter, []int64{f.known(real).ID})
	if err != nil {
		t.Fatal(err)
	}
	f.move(from, to)
	f.scan()
	if v := f.known(to); v.Match != domain.FileManual || v.TMDBID != 2 {
		t.Errorf("the assignment is lost: %s %d", v.Match, v.TMDBID)
	}
	// What was shown before the move is refused as well.
	if _, _, err := f.Confirm(t.Context(), f.deleter, plan.ID); err != nil {
		t.Fatal(err)
	}
	f.idle()
	if !f.has(real) || !f.has(to) {
		t.Fatal("a file is gone")
	}
	for _, at := range []string{to, real} {
		if _, _, err := f.RemoveVersions(t.Context(), f.deleter, []int64{f.known(at).ID}); !errors.Is(err, ErrMisplaced) {
			t.Errorf("%s: %v", at, err)
		}
	}
	groups = must(f.files.AllVersions(t.Context(), f.deleter))
	if len(groups) != 1 || groups[0].Blocked != inventory.BlockedTitle || groups[0].Keep != nil || groups[0].Saving != 0 {
		t.Errorf("no reason is shown: %+v", groups)
	}
	// Whoever goes around the inventory is stopped before the drive.
	stamp := func(at string) domain.Stamp { return stampOfFile(f.known(at)) }
	step := domain.Step{Kind: domain.StepDelete, Source: real, Stamp: stamp(real), Needs: -1, Survivors: []domain.Survivor{{Path: to, Stamp: stamp(to)}}, Note: domain.StepNote{TitleKind: media.MediaMovie, TMDBID: 2, Title: "Glasshouse", Year: 2015}}
	if _, _, err := f.ops.Propose(t.Context(), f.deleter, domain.PlanVersions, "", []domain.Step{step}); !errors.Is(err, fileops.ErrMisplaced) {
		t.Errorf("proposed: %v", err)
	}
	// A new download does not replace it either.
	f.put("in/Glasshouse.2015.1080p.mkv", "1080 100 h264", 30_000)
	f.ready()
	for _, v := range f.entry("Glasshouse.2015.1080p.mkv").Files {
		for _, c := range v.Clashes {
			if c.Path == to && (!c.Misplaced || c.Replaceable || c.Covers) {
				t.Errorf("clash: %+v", c)
			}
		}
	}
	// Somebody who looks at it there and says the same again settles it.
	f.assign(to, media.MediaMovie, 2, 0)
	if _, _, err := f.RemoveVersions(t.Context(), f.deleter, []int64{f.known(real).ID}); err != nil {
		t.Errorf("after it was confirmed: %v", err)
	}
}

// A correction of a person goes with a file that only gets another place, and with it the
// real episode of that name stays safe.
func TestACorrectionGoesWithTheFile(t *testing.T) {
	const name = "Neon Harbour S01E05.mkv"
	type move struct {
		from, to, real string
		season         int
	}
	const first = "Neon Harbour/other/Neon.Harbour.S01E05.720p.mkv"
	for what, m := range map[string]move{
		"another name of the directory": {"Neon Harbour/Season 1/" + name, "Neon Harbour (2015)/Season 01/" + name, first, 1},
		"a tag was added":               {"Neon Harbour/Season 1/" + name, "Neon Harbour [tmdbid-11]/Season 1/" + name, first, 1},
		"a tag was removed":             {"Neon Harbour [tmdbid-11]/Season 1/" + name, "Neon Harbour/Season 1/" + name, first, 1},
		"into its season":               {"Neon Harbour/" + name, "Neon Harbour/Season 1/" + name, first, 1},
		"into another season":           {"Neon Harbour/Season 1/E05.mkv", "Neon Harbour/Season 2/E05.mkv", "Neon Harbour/other/Neon.Harbour.S02E05.720p.mkv", 2},
	} {
		t.Run(what, func(t *testing.T) {
			f := newFixture(t)
			f.usual()
			from, to, five := "shows/"+m.from, "shows/"+m.to, "shows/"+m.real
			f.put(from, "1080 100 h264", 40_000)
			f.put(five, "720 100 h264", 20_000)
			f.scan()
			f.assign(from, media.MediaSeries, 11, m.season, 6)
			f.move(from, to)
			f.scan()
			if v := f.known(to); v.Match != domain.FileManual || len(v.Episodes) != 1 || v.Episodes[0] != 6 {
				t.Errorf("%s E%v", v.Match, v.Episodes)
			}
			f.protected(five)
		})
	}
}
