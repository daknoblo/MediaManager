//go:build unix

package sorting

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/media"
)

var asked atomic.Int64

type counting struct{ next http.RoundTripper }

func (c counting) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host == "api.themoviedb.org" {
		asked.Add(1)
	}
	return c.next.RoundTrip(r)
}

func theSeries(at ...string) media.Item {
	one, five := 1, 5
	v := media.Item{ID: "s", Name: "Neon Harbour", Type: media.Series, ProductionYear: 2015, ProviderIDs: map[string]string{"Tmdb": "11"}}
	for _, p := range at {
		v.Episodes = append(v.Episodes, media.Item{ParentIndexNumber: &one, IndexNumber: &five, Path: "/media/" + p})
	}
	return v
}

func (f *fixture) awayForAMoment() {
	f.t.Helper()
	f.move("in", "elsewhere")
	if err := os.Mkdir(filepath.Join(f.root, "in"), 0o755); err != nil {
		f.t.Fatal(err)
	}
	f.look(time.Minute)
	if err := os.Remove(filepath.Join(f.root, "in")); err != nil {
		f.t.Fatal(err)
	}
	f.move("elsewhere", "in")
	f.look(time.Minute)
}

// the server knows only the new one, TMDB knows both.
func TestTheServerHasAnotherSeriesOfThisName(t *testing.T) {
	f := doubtful(t)
	f.folder("old", domain.RoleSeries, false)
	f.tmdb.answers["/search/tv"] = `{"results":[{"id":11,"name":"Neon Harbour","first_air_date":"2015-04-01","vote_count":900},{"id":13,"name":"Neon Harbour","first_air_date":"1987-04-01","vote_count":800}]}`
	f.serverKnows(theSeries("shows/Neon Harbour (2015)/Season 1/Neon.Harbour.S01E05.1080p.mkv"))
	f.put("shows/Neon Harbour (2015)/Season 1/Neon.Harbour.S01E05.1080p.mkv", "1080 45 h264", 40_000)
	f.put("old/Neon Harbour/Season 1/Neon.Harbour.S01E05.480p.mkv", "480 45 h264", 20_000)
	f.scan()
	f.kept("old/Neon Harbour/Season 1/Neon.Harbour.S01E05.480p.mkv")
}

// A flat file, and a folder that is one series.
func TestAPathOfTheServerHasToNameTheTitle(t *testing.T) {
	t.Run("flat movie", func(t *testing.T) {
		f := doubtful(t)
		f.tmdb.answers["/search/movie"] = `{"results":[{"id":6,"title":"Distant Lanterns","release_date":"2015-03-01"},{"id":7,"title":"Distant Lanterns","release_date":"1998-03-01"}]}`
		f.tmdb.answers["/movie/6"] = `{"id":6,"title":"Distant Lanterns","release_date":"2015-03-01","runtime":100}`
		f.serverKnows(media.Item{ID: "m", Name: "Distant Lanterns", Type: media.Movie, ProductionYear: 2015, ProviderIDs: map[string]string{"Tmdb": "6"}, Path: "/media/films/Distant Lanterns (2015)/Distant Lanterns.mkv"})
		f.put("films/Distant Lanterns (2015)/Distant Lanterns.mkv", "1080 100 h264", 40_000)
		f.put("films/Distant Lanterns.mkv", "480 99 h264", 20_000)
		f.scan()
		f.kept("films/Distant Lanterns.mkv")
	})
	t.Run("folder of one series", func(t *testing.T) {
		f := doubtful(t)
		f.folder("anime/Eiswelten", domain.RoleSeries, false)
		f.serverKnows(theSeries("shows/Neon Harbour/Season 1/S01E05.mkv"))
		f.put("shows/Neon Harbour/Season 1/S01E05.mkv", "1080 45 h264", 40_000)
		f.put("anime/Eiswelten/Season 1/S01E05.mkv", "720 45 h264", 20_000)
		f.scan()
		f.kept("anime/Eiswelten/Season 1/S01E05.mkv")
	})
}

// A sequel whose name ends with the number of a part.
func TestASequelIsNotTheFirstMovie(t *testing.T) {
	f := doubtful(t)
	f.put(housePlace+"Glasshouse.1080p.mkv", "1080 100 h264", 40_000)
	f.put(housePlace+"Glasshouse Part 2.mkv", "720 100 h264", 20_000)
	f.scan()
	f.kept(housePlace + "Glasshouse Part 2.mkv")
}

// The episodes that would go were not examined yet.
func TestUnexaminedEpisodesAreNotReplacedByOne(t *testing.T) {
	f := doubtful(t)
	var old []string
	for _, n := range []string{"05", "06", "07", "08"} {
		old = append(old, "shows/Neon Harbour/Season 1/Neon.Harbour.S01E"+n+".720p.mkv")
		f.put(old[len(old)-1], "720 45 h264", 20_000)
	}
	f.scan()
	f.sql(`UPDATE files SET probe='retry', technical='{}'`)
	const name = "Neon.Harbour.S01E05-08.Hours.1080p.mkv"
	f.put("in/"+name, "1080 45 h264", 40_000)
	f.ready()
	if err := f.files.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.sql(`UPDATE files SET probe='retry', technical='{}'`)
	_ = f.st.SetInventorySetting(t.Context(), "review", "1") // renews what was derived from the files
	out, err := f.sort(f.deleter, name, Order{Clash: ClashReplace})
	if err != nil {
		return
	}
	f.confirm(f.deleter, out.Plan.ID)
	for _, at := range old {
		if !f.has(at) {
			t.Errorf("DELETED: %s", at)
		}
	}
}

const (
	corrFrom = "shows/Neon Harbour/Season 1/Neon Harbour S01E05.mkv"
	corrTo   = "shows/Neon Harbour (2015)/Season 01/Neon Harbour S01E05.mkv"
	corrNext = "shows/Neon Harbour [tmdbid-11]/Season 01/Neon Harbour S01E05.mkv"
	corrReal = "shows/Neon Harbour/Season 1/Neon.Harbour.S01E05.1080p.mkv"
)

func corrected(t *testing.T) *fixture {
	f := doubtful(t)
	f.put(corrFrom, "720 45 h264", 20_000)
	f.put(corrReal, "1080 45 h264", 40_000)
	f.scan()
	f.assign(corrFrom, media.MediaSeries, 11, 1, 6)
	f.move(corrFrom, corrTo)
	f.touch(corrTo)
	f.scan()
	if v := f.known(corrTo); v.Match != domain.FileReview {
		t.Fatalf("%+v", v)
	}
	return f
}

// The question "moved" is forgotten by the next move, and by a changed role.
func TestAnOpenQuestionIsNotForgotten(t *testing.T) {
	t.Run("moved once more", func(t *testing.T) {
		f := corrected(t)
		f.move(corrTo, corrNext)
		f.scan()
		f.kept(corrNext)
	})
	t.Run("the folder was read anew", func(t *testing.T) {
		f := corrected(t)
		id := f.known(corrTo).FolderID
		for _, role := range []domain.FolderRole{domain.RoleDocs, domain.RoleSeries} {
			if err := f.files.UpdateFolder(t.Context(), f.admin, id, role, false); err != nil {
				t.Fatal(err)
			}
			f.idle()
		}
		f.scan()
		f.kept(corrTo)
	})
}

// A person has said which episode a file in the download folder is; then it is sorted.
func TestWhatWasSaidOnThePageOfTheFileCountsForSorting(t *testing.T) {
	f := doubtful(t)
	const in = "in/Neon.Harbour.S01E05.1080p.mkv"
	const real = "shows/Neon Harbour/Season 1/Neon Harbour S01E05.mkv"
	f.put(real, "720 45 h264", 20_000)
	f.put(in, "1080 45 h264", 40_000)
	f.scan()
	if _, err := f.files.Assign(t.Context(), f.sorter, inventory.Decision{File: f.known(in).ID, Kind: media.MediaSeries, TMDBID: 11, Number: true, Season: 1, Episodes: []int{6}}); err != nil {
		t.Fatal(err)
	}
	f.ready()
	m := f.entry("Neon.Harbour.S01E05.1080p.mkv").Main()
	if !m.ByPerson || !slices.Equal(m.Episodes, []int{6}) || len(m.Clashes) != 0 {
		t.Errorf("the entry says %+v", m)
	}
	out, err := f.sort(f.deleter, "Neon.Harbour.S01E05.1080p.mkv", Order{Clash: ClashReplace})
	if err != nil {
		return
	}
	if out.Plan.Deletes() {
		f.confirm(f.deleter, out.Plan.ID)
	}
	if !f.has(real) {
		t.Errorf("DELETED: %s", real)
	}
}

// An entry that was sorted in part comes back.
func TestWhatWasLeftBehindStays(t *testing.T) {
	for _, blink := range []bool{false, true} {
		t.Run(fmt.Sprint("blink ", blink), func(t *testing.T) {
			f := doubtful(t)
			const e = "Neon.Harbour.S01.1080p-GRP"
			f.put("in/"+e+"/Neon.Harbour.S01E05.1080p.mkv", "1080 45 h264", 40_000)
			f.put("in/"+e+"/Neon.Harbour.S01E06.1080p.mkv", "1080 45 h264", 41_000)
			f.put("in/"+e+"/info.txt", "x", 100)
			f.ready()
			f.must(f.sorter, e, Order{Files: map[string]FileChoice{"Neon.Harbour.S01E06.1080p.mkv": {Action: ActionKeep}, "info.txt": {Action: ActionKeep}}})
			if v := f.entry(e); v.State != StateDone {
				t.Fatalf("%s %s", v.State, v.IntakeItem.Reason)
			}
			f.settings(func(v *Settings) { v.Auto, v.AutoDelete = true, true })
			if blink {
				f.awayForAMoment()
			}
			f.look(20 * time.Minute)
			f.look(20 * time.Minute)
			if !f.has("in/"+e+"/Neon.Harbour.S01E06.1080p.mkv") || !f.has("in/"+e+"/info.txt") {
				t.Errorf("what a person left there was taken: %v", f.tree())
			}
		})
	}
}

// A comparison somebody decided, after the drive was away.
func TestAComparisonOutlivesAnAbsentDrive(t *testing.T) {
	for _, blink := range []bool{false, true} {
		t.Run(fmt.Sprint("blink ", blink), func(t *testing.T) {
			f := doubtful(t)
			f.safety(config.SafetySettings{WhatIf: true})
			const e = "Glasshouse.2015.1080p.mkv"
			f.put("in/"+e, "1080 100 h264", 40_000)
			f.ready()
			f.must(f.sorter, e, Order{})
			if blink {
				f.awayForAMoment()
			}
			f.look(3 * 24 * time.Hour)
			f.move("in/"+e, "films/House of Glass/other name.mkv")
			f.look(time.Minute)
			f.scan()
			f.look(time.Minute)
			for _, d := range must(f.st.Decisions(t.Context(), true, false, 100)) {
				if d.Found == "" {
					t.Error("the comparison is lost")
				}
			}
		})
	}
}

// Many files of one series while TMDB does not answer: every file asks again.
func TestManyUncertainFilesAskOnce(t *testing.T) {
	f := doubtful(t)
	http.DefaultTransport = counting{http.DefaultTransport} // the fixture puts the old one back
	for i := range 24 {
		f.put(fmt.Sprintf("shows/Neon Harbour/Season 1/Neon.Harbour.S01E%03d.mkv", i+1), "720 45 h264", 2_000)
	}
	f.scan()
	for _, down := range []bool{false, true} {
		f.sql(`UPDATE files SET unsure = 1`)
		f.tmdb.mu.Lock()
		f.tmdb.down = down
		f.tmdb.mu.Unlock()
		before := asked.Load()
		f.scan()
		n := asked.Load() - before
		if n > 2 {
			t.Errorf("TMDB down %v: %d requests", down, n)
		}
	}
}

// Ordinary cases that have to go on working.
func TestCertainFilesAreStillOffered(t *testing.T) {
	offered := func(f *fixture, at string) {
		f.t.Helper()
		if _, _, err := f.RemoveVersions(f.t.Context(), f.deleter, []int64{f.known(at).ID}); err != nil {
			f.t.Errorf("%s: %v", at, err)
		}
	}
	t.Run("title and year", func(t *testing.T) {
		f := doubtful(t)
		f.put(housePlace+"Glasshouse.2015.1080p.BluRay.x264-GRP.mkv", "1080 100 h264", 40_000)
		f.put(housePlace+"Glasshouse (2015).mkv", "720 100 h264", 20_000)
		f.scan()
		offered(f, housePlace+"Glasshouse (2015).mkv")
	})
	t.Run("a short name sorted by MediaManager", func(t *testing.T) {
		f := doubtful(t)
		f.put(housePlace+"Glasshouse (2015).mkv", "720 100 h264", 20_000)
		f.scan()
		f.put("in/Glasshouse.2015.1080p-GRP/grp-gh1080.mkv", "1080 100 h264", 40_000)
		f.ready()
		f.must(f.deleter, "Glasshouse.2015.1080p-GRP", Order{Clash: ClashBoth})
		f.scan()
		offered(f, housePlace+"Glasshouse (2015).mkv")
	})
	t.Run("a series without a year the server knows", func(t *testing.T) {
		f := doubtful(t)
		f.tmdb.answers["/search/tv"] = `{"results":[{"id":11,"name":"Neon Harbour","first_air_date":"2015-04-01","vote_count":9000},{"id":13,"name":"Neon Harbour","first_air_date":"1987-04-01","vote_count":8}]}`
		a, b := "shows/Neon Harbour/Season 1/Neon.Harbour.S01E05.1080p.mkv", "shows/Neon Harbour/Season 1/Neon.Harbour.S01E05.720p.mkv"
		f.put(a, "1080 45 h264", 40_000)
		f.put(b, "720 45 h264", 20_000)
		f.scan()
		if !f.known(a).Unsure {
			t.Error("it is no guess")
		}
		f.serverKnows(theSeries(a))
		f.scan()
		f.kept(b) // what lies beside it proves nothing
		f.serverKnows(theSeries(a, b))
		f.scan()
		offered(f, b)
	})
}

func (f *fixture) sql(query string, args ...any) {
	f.t.Helper()
	db, err := sql.Open("sqlite", "file:"+f.st.Path())
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(query, args...); err != nil {
		f.t.Fatal(err)
	}
}

// What is said after the entry was looked at makes the proposal old.
func TestAProposalIsOldAfterAnAssignment(t *testing.T) {
	f := doubtful(t)
	const name, real = "Neon.Harbour.S01E05.1080p.mkv", "shows/Neon Harbour/Season 1/Neon Harbour S01E05.mkv"
	f.put(real, "720 45 h264", 20_000)
	f.put("in/"+name, "1080 45 h264", 40_000)
	f.scan()
	f.ready()
	if m := f.entry(name).Main(); len(m.Clashes) != 1 {
		t.Fatalf("%+v", m)
	}
	if _, err := f.files.Assign(t.Context(), f.sorter, inventory.Decision{File: f.known("in/" + name).ID, Kind: media.MediaSeries, TMDBID: 11, Number: true, Season: 1, Episodes: []int{6}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.sort(f.deleter, name, Order{Clash: ClashReplace}); !errors.Is(err, ErrChanged) {
		t.Errorf("the old proposal was carried out: %v", err)
	}
	if m := f.entry(name).Main(); len(m.Clashes) != 0 || !slices.Equal(m.Episodes, []int{6}) || !f.has(real) {
		t.Errorf("%+v", m)
	}
}

const (
	twoSeries = `{"results":[{"id":11,"name":"Neon Harbour","first_air_date":"2015-04-01","vote_count":9000},{"id":13,"name":"Neon Harbour","first_air_date":"1987-04-01","vote_count":8}]}`
	twoMovies = `{"results":[{"id":2,"title":"Glasshouse","release_date":"2015-03-01","vote_count":4000},{"id":3,"title":"Glasshouse","release_date":"1998-03-01","vote_count":30}]}`
)

func theMovie(at string) media.Item {
	return media.Item{ID: "m", Name: "Glasshouse", Type: media.Movie, ProductionYear: 2015, ProviderIDs: map[string]string{"Tmdb": "2"}, Path: "/media/" + at}
}

// The same path in another media folder, which the server does not have.
func TestTheSamePathInAnotherFolderIsNoProof(t *testing.T) {
	t.Run("series", func(t *testing.T) {
		f := doubtful(t)
		f.folder("old", domain.RoleSeries, false)
		f.tmdb.answers["/search/tv"] = twoSeries
		f.serverKnows(theSeries("shows/Neon Harbour/Season 1/S01E05.mkv"))
		f.put("shows/Neon Harbour/Season 1/S01E05.mkv", "1080 45 h264", 40_000)
		f.put("old/Neon Harbour/Season 1/S01E05.mkv", "480 45 h264", 20_000) // the one from 1987
		f.scan()
		f.kept("old/Neon Harbour/Season 1/S01E05.mkv")
	})
	t.Run("movie", func(t *testing.T) {
		f := doubtful(t)
		f.folder("old", domain.RoleMovies, false)
		f.tmdb.answers["/search/movie"] = twoMovies
		f.serverKnows(theMovie("films/Glasshouse/Glasshouse.mkv"))
		f.put("films/Glasshouse/Glasshouse.mkv", "1080 100 h264", 40_000)
		f.put("old/Glasshouse/Glasshouse.mkv", "480 99 h264", 20_000) // the one from 1998
		f.scan()
		f.kept("old/Glasshouse/Glasshouse.mkv")
	})
}

// A directory of a genre, in which the server has one of two movies of the same name.
func TestANeighbourIsNoProof(t *testing.T) {
	f := doubtful(t)
	f.tmdb.answers["/search/movie"] = twoMovies
	f.serverKnows(theMovie("films/Mystery/Glasshouse.1080p.mkv"))
	f.put("films/Mystery/Glasshouse.1080p.mkv", "1080 100 h264", 40_000)
	f.put("films/Mystery/Glasshouse.480p.mkv", "480 99 h264", 20_000)
	f.scan()
	f.scan()
	f.kept("films/Mystery/Glasshouse.480p.mkv")
}

// MediaManager puts a guess into the directory of the guess, and the neighbour there confirms it.
func TestAGuessDoesNotProveItself(t *testing.T) {
	for _, server := range []bool{false, true} {
		t.Run(map[bool]string{false: "control", true: "server"}[server], func(t *testing.T) {
			f := doubtful(t)
			f.tmdb.answers["/search/tv"] = twoSeries
			const there = "shows/Neon Harbour (2015)/Season 1/Neon.Harbour.S01E05.1080p.mkv"
			if server {
				f.serverKnows(theSeries(there))
			}
			f.put(there, "1080 45 h264", 40_000)
			f.put("in/Neon.Harbour.S01E05.480p.mkv", "480 45 h264", 20_000) // from 1987
			f.scan()
			f.ready()
			f.must(f.deleter, "Neon.Harbour.S01E05.480p.mkv", Order{Clash: ClashBoth})
			const at = "shows/Neon Harbour (2015)/Season 1/Neon.Harbour.S01E05.480p.mkv"
			f.scan()
			f.kept(at)
		})
	}
}

// The directory of a download excuses a file that clearly says another title and year.
func TestADownloadCanHoldTwoMovies(t *testing.T) {
	f := doubtful(t)
	f.safety(config.SafetySettings{WhatIf: true})
	f.put(housePlace+"glasshouse.1080p.mkv", "1080 100 h264", 40_000)
	f.scan()
	const from = "in/Glasshouse.2015.Double.Feature.720p-GRP/Deep.Ice.2016.720p.mkv"
	f.put(from, "720 100 h264", 20_000)
	f.ready()
	f.move(from, housePlace+"Deep.Ice.2016.720p.mkv")
	f.look(time.Minute)
	f.scan()
	f.safety(config.SafetySettings{})
	f.kept(housePlace + "Deep.Ice.2016.720p.mkv")
}

// The one that stays gets another assignment between the plan and its confirmation.
func TestACorrectionStopsAnOlderPlan(t *testing.T) {
	const a, b = "shows/Neon Harbour/Season 1/Neon.Harbour.S01E05.1080p.mkv", "shows/Neon Harbour/Season 1/Neon.Harbour.S01E05.720p.mkv"
	for name, wrong := range map[string]string{"the one that stays": a, "the one that goes": b} {
		t.Run(name, func(t *testing.T) {
			f := doubtful(t)
			f.put(a, "1080 45 h264", 40_000)
			f.put(b, "720 45 h264", 20_000)
			f.scan()
			plan, _, err := f.RemoveVersions(t.Context(), f.deleter, []int64{f.known(b).ID})
			if err != nil {
				t.Fatal(err)
			}
			f.assign(wrong, media.MediaSeries, 11, 1, 6)
			if _, _, err := f.Confirm(t.Context(), f.deleter, plan.ID); err != nil {
				t.Fatal(err)
			}
			f.idle()
			if !f.has(b) {
				t.Errorf("DELETED: %s", b)
			}
		})
	}
}

// A new file of the same name takes the place of one that is being looked for.
func TestAComparisonSurvivesAnotherFileOfTheSameName(t *testing.T) {
	f := doubtful(t)
	f.safety(config.SafetySettings{WhatIf: true})
	const e = "Glasshouse.2015.1080p.mkv"
	f.put("in/"+e, "1080 100 h264", 40_000)
	f.ready()
	f.must(f.sorter, e, Order{})
	f.move("in/"+e, "films/House of Glass/other name.mkv")
	f.look(time.Minute)
	f.put("in/"+e, "1080 100 h264", 50_000)
	f.ready()
	f.scan()
	f.look(time.Minute)
	found := false
	for _, d := range must(f.st.Decisions(t.Context(), true, false, 100)) {
		found = found || d.Size == 40_000
	}
	if !found {
		t.Error("the comparison of the first file is lost")
	}
}

func (f *fixture) carriedOut(name string, o Order) {
	f.t.Helper()
	out, err := f.sort(f.deleter, name, o)
	if err != nil {
		f.t.Errorf("offered, then refused: %v", err)
		return
	}
	p := f.confirm(f.deleter, out.Plan.ID)
	if p.State != domain.PlanDone {
		f.t.Errorf("the plan stopped halfway: %s, %v", p.State, f.tree())
	}
}

// A real double episode replaces two single ones.
func TestADoubleEpisodeReplacesSingles(t *testing.T) {
	f := doubtful(t)
	f.put("shows/Neon Harbour/Season 1/Neon.Harbour.S01E05.720p.mkv", "720 45 h264", 20_000)
	f.put("shows/Neon Harbour/Season 1/Neon.Harbour.S01E06.720p.mkv", "720 45 h264", 20_000)
	f.scan()
	const n = "Neon.Harbour.S01E05-E06.1080p.mkv"
	f.put("in/"+n, "1080 90 h264", 40_000)
	f.scan()
	f.ready()
	f.carriedOut(n, Order{Clash: ClashReplace})
}

// The same double episode, better, and the single one that is thrown away.
func TestOrdinaryPlansAreCarriedOut(t *testing.T) {
	t.Run("double for double, same name", func(t *testing.T) {
		f := doubtful(t)
		const n = "Neon.Harbour.S01E05-E06.mkv"
		f.put("shows/Neon Harbour/Season 1/"+n, "720 90 h264", 20_000)
		f.put("in/"+n, "1080 90 h264", 40_000)
		f.scan()
		f.ready()
		f.carriedOut(n, Order{Clash: ClashReplace})
	})
	t.Run("a single one is discarded for a double one", func(t *testing.T) {
		f := doubtful(t)
		const n = "Neon.Harbour.S01E05.720p.mkv"
		f.put("shows/Neon Harbour/Season 1/Neon.Harbour.S01E05-E06.1080p.mkv", "1080 90 h264", 40_000)
		f.put("in/"+n, "720 45 h264", 20_000)
		f.scan()
		f.ready()
		f.carriedOut(n, Order{Clash: ClashDiscard})
	})
	t.Run("a version with subtitles", func(t *testing.T) {
		f := doubtful(t)
		f.put(housePlace+"Glasshouse.2015.1080p.mkv", "1080 100 h264", 40_000)
		f.put(housePlace+"Glasshouse.2015.720p.mkv", "720 100 h264", 20_000)
		f.put(housePlace+"Glasshouse.2015.720p.de.srt", "x", 100)
		f.scan()
		p, _, err := f.RemoveVersions(t.Context(), f.deleter, []int64{f.known(housePlace + "Glasshouse.2015.720p.mkv").ID})
		if err != nil {
			t.Fatal(err)
		}
		if p = f.confirm(f.deleter, p.ID); p.State != domain.PlanDone || f.has(housePlace+"Glasshouse.2015.720p.de.srt") {
			t.Errorf("%s %v", p.State, f.tree())
		}
	})
}

// A person names the title of the entry; the inventory still has its own guess about the download.
func TestADownloadWithAChosenTitleCanGo(t *testing.T) {
	f := doubtful(t)
	f.tmdb.answers["/search/movie"] = twoMovies
	f.put("films/Glasshouse (1998)/Glasshouse.1998.1080p.mkv", "1080 100 h264", 40_000)
	const n = "Glasshouse.480p.mkv"
	f.put("in/"+n, "480 100 h264", 20_000)
	f.scan()
	f.ready()
	if err := f.Rename(t.Context(), f.deleter, f.entry(n).ID, media.MediaMovie, 3); err != nil {
		t.Fatal(err)
	}
	f.carriedOut(n, Order{Clash: ClashDiscard})
}

// A release under the English title of a movie that is called otherwise here and originally.
func TestAReplacementNeverStopsHalfway(t *testing.T) {
	f := doubtful(t)
	f.tmdb.answers["/search/movie"] = `{"results":[{"id":8,"title":"House of Glass","original_title":"Kuca od stakla","release_date":"2012-03-01"}]}`
	f.tmdb.answers["/movie/8"] = `{"id":8,"title":"Das Glashaus","original_title":"Kuca od stakla","release_date":"2012-03-01","runtime":100}`
	f.put("films/Das Glashaus (2012)/Das Glashaus (2012) [tmdbid-8].mkv", "720 100 h264", 20_000)
	f.scan()
	const n = "House.of.Glass.2012.1080p.mkv"
	f.put("in/"+n, "1080 100 h264", 40_000)
	f.ready()
	if _, err := f.sort(f.deleter, n, Order{Clash: ClashReplace}); err == nil {
		t.Error("it would stop halfway")
	}
	// Whoever chooses the title has said that it is right.
	if err := f.Rename(t.Context(), f.deleter, f.entry(n).ID, media.MediaMovie, 8); err != nil {
		t.Fatal(err)
	}
	f.carriedOut(n, Order{Clash: ClashReplace})
}

// A guess was put into the directory of the guess; somebody renames that directory.
func TestARenameProvesNothing(t *testing.T) {
	f := doubtful(t)
	f.tmdb.answers["/search/tv"] = twoSeries
	f.put("shows/Neon Harbour (2015)/Season 1/Neon.Harbour.S01E05.1080p.mkv", "1080 45 h264", 40_000)
	f.put("in/Neon.Harbour.S01E05.480p.mkv", "480 45 h264", 20_000) // from 1987
	f.scan()
	f.ready()
	f.must(f.deleter, "Neon.Harbour.S01E05.480p.mkv", Order{Clash: ClashBoth})
	f.move("shows/Neon Harbour (2015)/Season 1", "shows/Neon Harbour (2015)/Season 01")
	f.scan()
	const at = "shows/Neon Harbour (2015)/Season 01/Neon.Harbour.S01E05.480p.mkv"
	f.kept(at)
}

// The directory in the library has no year, so only the download says that it is another movie.
func TestADownloadOfAnotherMovieReplacesNothing(t *testing.T) {
	const old, name = "films/Glasshouse/Glasshouse.2015.1080p.mkv", "Glasshouse (2015)"
	for _, order := range []string{ClashReplace, ClashDiscard} {
		f := doubtful(t)
		f.put(old, "1080 100 h264", 40_000)
		f.put("in/"+name+"/Deep.Ice.2016.720p.mkv", "720 100 h264", 20_000)
		f.scan()
		f.ready()
		if _, err := f.sort(f.deleter, name, Order{Clash: order}); err == nil {
			t.Errorf("%s is offered", order)
		}
		f.must(f.deleter, name, Order{Clash: ClashBoth})
		f.scan()
		const at = "films/Glasshouse/Deep.Ice.2016.720p.mkv"
		if v := f.known(at); v.TMDBID == 2 && !v.Unsure {
			t.Errorf("it counts as certain now: %+v", v)
		}
		f.kept(at)
		f.kept(old)
	}
}
