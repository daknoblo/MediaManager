//go:build unix

package sorting

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

// Every case here once ended with a file that was gone although it was the only one of its
// kind: the application was certain about something it could not know.

func doubtful(t *testing.T) *fixture {
	f := newFixture(t)
	f.usual()
	f.safety(config.SafetySettings{})
	return f
}

// kept asks for the deletion of a version and confirms whatever is offered.
func (f *fixture) kept(at string) {
	f.t.Helper()
	plan, reason, err := f.RemoveVersions(f.t.Context(), f.deleter, []int64{f.known(at).ID})
	if err == nil && reason == "" {
		f.confirm(f.deleter, plan.ID)
	}
	if !f.has(at) {
		f.t.Errorf("%s is gone", at)
	} else if !errors.Is(err, ErrMisplaced) && !errors.Is(err, domain.ErrNotFound) {
		f.t.Errorf("%s: %v %s", at, err, reason)
	}
}

func (f *fixture) serverKnows(items ...media.Item) {
	f.t.Helper()
	settings := f.cfg.Get()
	for i := range settings.Sources {
		if settings.Sources[i].ID == "home" {
			settings.Sources[i].Libraries = []config.Library{{ID: "all", Name: "All", Enabled: true}}
		}
	}
	if err := f.cfg.Save(settings); err != nil {
		f.t.Fatal(err)
	}
	for i := range items {
		items[i].References = []media.Reference{{ID: "home", Type: media.Jellyfin, Name: "Home", LibraryID: "home/all"}}
	}
	src, _ := f.cfg.Get().Source("home")
	if err := f.st.SaveSourceAttempt(f.t.Context(), src.ID, src.Fingerprint(), &media.Snapshot{Items: items}, ""); err != nil {
		f.t.Fatal(err)
	}
}

func TestTheSameSeasonOfAnotherSeriesIsNoMatch(t *testing.T) {
	f := doubtful(t)
	one, five := 1, 5
	f.serverKnows(media.Item{ID: "s", Name: "Neon Harbour", Type: media.Series, ProductionYear: 2015, ProviderIDs: map[string]string{"Tmdb": "11"},
		Episodes: []media.Item{{ParentIndexNumber: &one, IndexNumber: &five, Path: "/media/tv/Neon Harbour/Season 1/S01E05.mkv"}}})
	f.put("shows/Neon Harbour/Season 1/S01E05.mkv", "1080 45 h264", 40_000)
	f.put("shows/Eiswelten/Season 1/S01E05.mkv", "720 45 h264", 20_000)
	f.scan()
	if v := f.known("shows/Neon Harbour/Season 1/S01E05.mkv"); v.TMDBID != 11 {
		t.Errorf("the server is not believed about its own file: %+v", v)
	}
	f.kept("shows/Eiswelten/Season 1/S01E05.mkv")
}

func TestAMovedAssignmentHasToBeConfirmed(t *testing.T) {
	const real = housePlace + "glasshouse.720p.mkv"
	for _, dir := range []string{"S21 - Sunken Station", "Series 7 - The Winners", "Glasshouse Season 3", "Glasshouse"} {
		t.Run(dir, func(t *testing.T) {
			f := doubtful(t)
			from, to := housePlace+"GH-master.mkv", "films/"+dir+"/GH-master.mkv"
			f.put(from, "1080 100 h264", 40_000)
			f.put(real, "720 100 h264", 20_000)
			f.put("films/Glasshouse/glasshouse.1998.mkv", "720 100 h264", 21_000) // a directory without a year can be that of the original
			f.scan()
			f.assign(from, media.MediaMovie, 2, 0)
			f.move(from, to)
			f.scan()
			f.kept(real)
			f.kept(to)
		})
	}
}

func TestACorrectionIsNotForgotten(t *testing.T) {
	const from, to, real = "shows/Neon Harbour/Season 1/Neon Harbour S01E05.mkv", "shows/Neon Harbour (2015)/Season 01/Neon Harbour S01E05.mkv", "shows/Neon Harbour (2015)/Season 01/Neon.Harbour.S01E05.1080p.mkv"
	for _, how := range []string{"not examined yet", "with a new time"} {
		t.Run(how, func(t *testing.T) {
			f := doubtful(t)
			f.put(from, "720 45 h264", 20_000)
			f.put(real, "1080 45 h264", 40_000)
			f.scan()
			f.assign(from, media.MediaSeries, 11, 1, 6)
			if how == "not examined yet" {
				db, err := sql.Open("sqlite", "file:"+f.st.Path())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec(`UPDATE files SET probe = 'retry' WHERE id = ?`, f.known(from).ID); err != nil {
					t.Fatal(err)
				}
				_ = db.Close()
			}
			f.move(from, to)
			if how == "with a new time" {
				f.touch(to)
			}
			f.scan()
			if v := f.known(to); v.Match == domain.FileFound {
				t.Errorf("it counts as %v again", v.Episodes)
			}
			f.kept(to)
		})
	}
}

func TestAnEntryThatComesBackStays(t *testing.T) {
	f := doubtful(t)
	const e = "Glasshouse.2015.1080p.WEB-GRP"
	f.put("in/"+e+"/"+e+".mkv", "1080 100 h264", 40_000)
	f.put("in/"+e+"/info.txt", "x", 100)
	f.settings(func(v *Settings) { v.Auto, v.AutoDelete = true, true })
	f.safety(config.SafetySettings{WhatIf: true})
	f.ready()
	if err := f.Keep(t.Context(), f.deleter, f.entry(e).ID, true); err != nil {
		t.Fatal(err)
	}
	f.safety(config.SafetySettings{})
	f.move("in", "elsewhere") // the drive is away for a moment
	if err := os.Mkdir(filepath.Join(f.root, "in"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.look(time.Minute)
	if v := f.entry(e); v.State != StateGone {
		t.Fatalf("it is %s", v.State)
	}
	if err := os.Remove(filepath.Join(f.root, "in")); err != nil {
		t.Fatal(err)
	}
	f.move("elsewhere", "in")
	f.look(time.Minute)
	f.look(20 * time.Minute)
	if v := f.entry(e); v.State != StateKept || !f.has("in/"+e+"/"+e+".mkv") || !f.has("in/"+e+"/info.txt") {
		t.Errorf("a person wanted it to stay, it is %s: %v", v.State, f.tree())
	}
}

func TestTheOwnNameOfAFileCounts(t *testing.T) {
	const episode, other = "shows/Neon Harbour/Season 1/Neon.Harbour.S01E05.1080p.mkv", "shows/Neon Harbour/Season 1/Eiswelten.S01E05.720p.mkv"
	t.Run("movie", func(t *testing.T) {
		f := doubtful(t)
		f.put(housePlace+"glasshouse.1080p.mkv", "1080 100 h264", 40_000)
		f.put(housePlace+"Deep.Ice.2016.720p.mkv", "720 100 h264", 20_000)
		f.scan()
		f.kept(housePlace + "Deep.Ice.2016.720p.mkv")
		// Somebody who looks at it can say that it is right.
		f.assign(housePlace+"Deep.Ice.2016.720p.mkv", media.MediaMovie, 2, 0)
		if _, _, err := f.RemoveVersions(t.Context(), f.deleter, []int64{f.known(housePlace + "Deep.Ice.2016.720p.mkv").ID}); errors.Is(err, ErrMisplaced) {
			t.Errorf("after it was confirmed: %v", err)
		}
	})
	t.Run("episode another program put there", func(t *testing.T) {
		f := doubtful(t)
		f.safety(config.SafetySettings{WhatIf: true})
		f.put(episode, "1080 45 h264", 40_000)
		f.put("in/Eiswelten.S01E05.720p.mkv", "720 45 h264", 20_000)
		f.scan()
		f.ready()
		f.move("in/Eiswelten.S01E05.720p.mkv", other)
		f.look(time.Minute)
		f.scan()
		f.safety(config.SafetySettings{})
		f.kept(other)
		f.kept(episode)
	})
}

func TestOneEpisodeIsNotSeveral(t *testing.T) {
	for _, name := range []string{"Neon.Harbour.S01E05-08.Hours.1080p.mkv", "Neon.Harbour.S01E05-E08.1080p.mkv"} {
		f := doubtful(t)
		for _, n := range []string{"05", "06", "07", "08"} {
			f.put("shows/Neon Harbour/Season 1/Neon.Harbour.S01E"+n+".720p.mkv", "720 45 h264", 20_000)
		}
		f.scan()
		f.put("in/"+name, "1080 45 h264", 40_000)
		f.ready()
		if _, err := f.sort(f.deleter, name, Order{Clash: ClashReplace}); err == nil {
			t.Errorf("%s replaces four episodes", name)
		}
	}
	f := doubtful(t)
	f.put("shows/Neon Harbour/Season 1/Neon.Harbour.S01E05-08.Hours.mkv", "1080 45 h264", 40_000)
	f.scan()
	const only = "Neon.Harbour.S01E07.1080p.mkv"
	f.put("in/"+only, "1080 45 h264", 30_000)
	f.ready()
	if _, err := f.sort(f.deleter, only, Order{Clash: ClashDiscard}); err == nil {
		t.Error("the only real episode is thrown away")
	}
}

func TestTheBestKnownOfSeveralMoviesIsAGuess(t *testing.T) {
	f := doubtful(t)
	f.tmdb.answers["/search/movie"] = `{"results":[{"id":2,"title":"Glasshouse","release_date":"2015-03-01","vote_count":4000},{"id":3,"title":"Glasshouse","release_date":"1998-03-01","vote_count":30}]}`
	const old = "films/Glasshouse/Glasshouse.mkv" // the one from 1998
	f.put(housePlace+"glasshouse.1080p.mkv", "1080 100 h264", 40_000)
	f.put(old, "720 98 h264", 20_000)
	f.scan()
	if v := f.known(old); v.TMDBID != 2 || !v.Unsure {
		t.Fatalf("%+v", v)
	}
	f.kept(old)
}
