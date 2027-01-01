//go:build unix

package sorting

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/store"
)

const remade = "Glasshouse.1998.1080p.WEB.x264-GRP.mkv"

// Somebody takes a remake for the original. Then both stay, whatever the profile says.
func TestARemakeReplacesNothing(t *testing.T) {
	f := newFixture(t)
	f.usual()
	old := housePlace + "Glasshouse.2015.720p.mkv"
	f.put(old, "720 100 h264", 20_000)
	f.put("in/"+remade, "1080 100 h264", 40_000)
	f.scan()
	d := func() Detail { return f.entry(remade) }
	f.ready()
	if d().Main().TMDBID != 3 || len(d().Main().Clashes) != 0 {
		t.Fatalf("%+v", d().Main())
	}
	if err := f.Rename(t.Context(), f.deleter, d().ID, media.MediaMovie, 2); err != nil {
		t.Fatal(err)
	}
	m := d().Main()
	if len(m.Clashes) != 1 || !m.Clashes[0].OtherYear || m.Clashes[0].Replaceable || m.Clashes[0].Covers || d().State != StateReview {
		t.Fatalf("%s %+v", d().State, m)
	}
	for _, clash := range []string{ClashReplace, ClashDiscard} {
		if _, err := f.sort(f.deleter, remade, Order{Clash: clash}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", clash, err)
		}
	}
	if out := f.must(f.deleter, remade, Order{Clash: ClashBoth}); !out.Started || !f.has(old) || !f.has(housePlace+remade) {
		t.Fatal(f.tree())
	}

	// In the library they are no versions either, and one cannot be deleted as such.
	f.scan()
	list, err := f.files.Files(t.Context(), f.admin, inventory.FileQuery{Size: 100})
	if err != nil || len(list.Rows) != 2 {
		t.Fatalf("%+v %v", list.Rows, err)
	}
	for _, r := range list.Rows {
		if r.TMDBID != 2 || r.Versions > 1 {
			t.Errorf("%s: %d, %d versions", r.Path, r.TMDBID, r.Versions)
		}
		if _, _, err := f.RemoveVersions(t.Context(), f.deleter, []int64{r.ID}); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("%s: %v", r.Path, err)
		}
		other := list.Rows[0]
		if other.ID == r.ID {
			other = list.Rows[1]
		}
		step := domain.Step{Kind: domain.StepDelete, Source: r.Folder + "/" + r.Path, Needs: -1, Survivors: []domain.Survivor{{Path: other.Folder + "/" + other.Path}}}
		if _, _, err := f.changes.Propose(t.Context(), f.deleter, domain.PlanVersions, "", []domain.Step{step}); !errors.Is(err, fileops.ErrPlan) {
			t.Errorf("%s: %v", r.Path, err)
		}
	}
}

// Whoever names the title of a download, a person looks at it if the year is another one.
func TestATitleOfAnotherYearIsDoubtful(t *testing.T) {
	f := newFixture(t)
	f.usual()
	of := func(name string, r inventory.Recognition, arrival acquisition.Arrival, answer *Answer) File {
		t.Helper()
		v := File{Listed: Listed{Path: name}, Kind: KindVideo, Name: naming.Parse(domain.RoleDownload, name)}
		if err := f.identify(t.Context(), &store.IntakeItem{}, &v, r, arrival, Choice{}, answer); err != nil {
			t.Fatal(err)
		}
		f.weigh(&v, false)
		return v
	}
	ordered := acquisition.Arrival{Download: &store.Download{Title: media.Title{Kind: media.MediaMovie, TMDBID: 2, Name: "Glasshouse", Year: 2015}}}
	unclear := inventory.Recognition{Doubt: domain.DoubtYear, Asked: true}
	for name, v := range map[string]File{
		"what was ordered": of(remade, inventory.Recognition{Doubt: domain.DoubtUnknown}, ordered, nil),
		"a language model": of(remade, unclear, acquisition.Arrival{}, &Answer{Kind: media.MediaMovie, TMDBID: 2, Title: "Glasshouse", Year: 2015, Confidence: 100}),
		"nobody":           of(remade, unclear, acquisition.Arrival{}, nil),
	} {
		if v.Confidence != 0 || v.Reason != domain.DoubtYear {
			t.Errorf("%s: %d %q", name, v.Confidence, v.Reason)
		}
	}
	if v := of("Glasshouse.2015.1080p.mkv", unclear, ordered, nil); v.Confidence != sureOrder || v.Reason != "" {
		t.Errorf("%d %q", v.Confidence, v.Reason)
	}
}

// What somebody has looked for and loaded by hand for a title TMDB does not know is never sorted
// without a person, however low the threshold is: nothing proves that it is the title.
func TestWhatWasLoadedForAnOwnTitleWaits(t *testing.T) {
	f := newFixture(t)
	f.usual()
	f.folder("docs", domain.RoleDocs, false)
	own, err := f.st.AddOwnTitle(t.Context(), media.Title{Kind: media.MediaSeries, Docs: true, Name: "Harbour Voices"}, false)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"Stimmen.S01E02.mkv": WhyOwn, "Stimmen.mkv": domain.DoubtEpisode} {
		v := File{Listed: Listed{Path: name}, Kind: KindVideo, Name: naming.Parse(domain.RoleDownload, name)}
		arrival := acquisition.Arrival{Download: &store.Download{Title: own}}
		if err := f.identify(t.Context(), &store.IntakeItem{}, &v, inventory.Recognition{Doubt: domain.DoubtUnknown}, arrival, Choice{}, nil); err != nil {
			t.Fatal(err)
		}
		if v.TMDBID != own.TMDBID || !v.Own() || v.Reason != want {
			t.Errorf("%s: %+v", name, v)
		}
		v.Target = "docs/x.mkv"
		if why := reasonOf(Proposal{Files: []File{v}}, Settings{Auto: true}, arrival, false, false); why == "" {
			t.Errorf("%s is sorted without a person", name)
		}
	}
}

// Connecting the title with one of TMDB while something is being loaded for it proves nothing
// about the download either.
func TestConnectingWhileLoadingSortsNothing(t *testing.T) {
	f := newFixture(t)
	f.usual()
	f.settings(func(v *Settings) { v.Auto = true })
	own, err := f.st.AddOwnTitle(t.Context(), media.Title{Kind: media.MediaMovie, Name: "Harbour Voices"}, false)
	if err != nil {
		t.Fatal(err)
	}
	const release = "Stimmen.1080p.WEB.x264-GRP"
	if _, _, err := f.st.AddDownload(t.Context(), store.Download{Title: own, Purpose: domain.PurposeMissing, Identity: "c", Release: release, Origin: domain.OriginPerson}, nil, func(int64) (domain.Task, error) {
		return domain.Task{Type: "y", Key: "y"}, nil
	}); err != nil {
		t.Fatal(err)
	}
	f.sql(`UPDATE downloads SET state = 'done', job = 'j', storage = ?, finished_at = updated_at`, f.root+"/in/"+release)
	if err := f.st.LinkOwnTitle(t.Context(), own.TMDBID, media.Title{Kind: media.MediaMovie, TMDBID: 2, Name: "Glasshouse", Year: 2015}); err != nil {
		t.Fatal(err)
	}
	f.put("in/"+release+"/"+release+".mkv", "1080 100 h264", 50_000)
	f.ready()
	f.look(time.Hour)
	f.look(time.Hour)
	if e := f.entry(release); e.State != StateReview || e.IntakeItem.Reason != domain.DoubtConnected || e.Main().TMDBID != 2 || !f.has("in/"+release+"/"+release+".mkv") {
		t.Errorf("%s, %q, %+v", e.State, e.IntakeItem.Reason, e.Main())
	}
}

// What was found out before an update is found out again, except for what a person said.
func TestOldProposalsAreMadeAgain(t *testing.T) {
	f := newFixture(t)
	f.usual()
	f.put("in/"+remade, "1080 100 h264", 40_000)
	f.put("in/random.mkv", "1080 100 h264", 40_000)
	f.ready()
	if err := f.Rename(t.Context(), f.sorter, f.entry("random.mkv").ID, media.MediaMovie, 4); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{remade, "random.mkv"} {
		item := f.entry(name).IntakeItem
		p := proposalOf(&item)
		p.Parser = 0
		p.Files[0].TMDBID, p.Files[0].Year, p.Files[0].Target = 2, 2015, housePlace+name
		item.Proposal = must(json.Marshal(p))
		if err := f.st.SaveIntake(t.Context(), &item); err != nil {
			t.Fatal(err)
		}
	}
	// Before that nothing is done with what an older version thought.
	if _, err := f.sort(f.sorter, remade, Order{}); !errors.Is(err, ErrChanged) || f.has(housePlace+remade) {
		t.Fatal(err)
	}
	if m := f.entry(remade).Main(); m.TMDBID != 3 {
		t.Errorf("%+v", m)
	}
	f.look(0)
	if m := f.entry(remade).Main(); m.TMDBID != 3 || m.Target != "films/Glasshouse (1998)/"+remade {
		t.Errorf("%+v", m)
	}
	if m := f.entry("random.mkv").Main(); m.TMDBID != 4 || !m.ByPerson {
		t.Errorf("%+v", m)
	}
}

// A download often has its year only in the name of its directory.
func TestTheDirectoryOfADownloadCounts(t *testing.T) {
	f := newFixture(t)
	f.usual()
	old, entry := housePlace+"glasshouse.720p.mkv", "Glasshouse.1998.1080p-GRP"
	f.put(old, "720 100 h264", 20_000)
	f.put("in/"+entry+"/film/glasshouse.mkv", "1080 100 h264", 40_000)
	f.scan()
	f.ready()
	if err := f.Rename(t.Context(), f.deleter, f.entry(entry).ID, media.MediaMovie, 2); err != nil {
		t.Fatal(err)
	}
	if c := f.entry(entry).Main().Clashes; len(c) != 1 || !c[0].OtherYear || c[0].Replaceable || c[0].Covers {
		t.Fatalf("%+v", c)
	}
	for _, clash := range []string{ClashReplace, ClashDiscard} {
		if _, err := f.sort(f.deleter, entry, Order{Clash: clash}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", clash, err)
		}
	}
}

// With nothing but a directory between, two movies are still two movies.
func TestDeeperDirectoriesAreNoVersions(t *testing.T) {
	f := newFixture(t)
	f.usual()
	for at, text := range map[string]string{"films/Glasshouse (1998)/720p/glasshouse.mkv": "720 100 h264", "films/Glasshouse (2015)/1080p/glasshouse.mkv": "1080 100 h264"} {
		f.put(at, text, 20_000)
	}
	f.scan()
	files, err := f.st.Files(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var ids []store.Assignment
	for _, x := range files {
		ids = append(ids, store.Assignment{FileID: x.ID})
	}
	if err := f.st.AssignFiles(t.Context(), &media.Title{Kind: media.MediaMovie, TMDBID: 2, Name: "Glasshouse", Year: 2015}, ids); err != nil {
		t.Fatal(err)
	}
	for _, v := range ids {
		if _, _, err := f.RemoveVersions(t.Context(), f.deleter, []int64{v.FileID}); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("%v", err)
		}
	}
}

// Sorting replaces the directory of a download by that of the title, and with it a year that
// speaks against the title. The file remembers it wherever it goes from there.
func TestAYearIsNotForgotten(t *testing.T) {
	old, entry := housePlace+"glasshouse.720p.mkv", "Glasshouse.1998.1080p-GRP"
	setup := func(t *testing.T) *fixture {
		f := newFixture(t)
		f.usual()
		f.put(old, "720 100 h264", 20_000)
		f.put("in/"+entry+"/glasshouse.mkv", "1080 100 h264", 40_000)
		f.scan()
		f.ready()
		if err := f.Rename(t.Context(), f.deleter, f.entry(entry).ID, media.MediaMovie, 2); err != nil {
			t.Fatal(err)
		}
		return f
	}
	apart := func(f *fixture, when string, places ...string) {
		t.Helper()
		if groups := must(f.files.AllVersions(t.Context(), f.admin)); len(groups) != 0 {
			t.Errorf("%s: they count as versions", when)
		}
		files := must(f.st.Files(t.Context()))
		seen := 0
		for _, x := range files {
			at := x.Folder + "/" + x.Path
			if x.Role != domain.RoleMovies {
				continue
			}
			seen++
			if x.TMDBID != 2 || !slices.Contains(places, at) {
				t.Errorf("%s: %s belongs to %d", when, at, x.TMDBID)
			}
			if _, _, err := f.RemoveVersions(t.Context(), f.deleter, []int64{x.ID}); !errors.Is(err, domain.ErrNotFound) {
				t.Errorf("%s: %s: %v", when, at, err)
			}
			other := places[0]
			if at == other {
				other = places[1]
			}
			step := domain.Step{Kind: domain.StepDelete, Source: at, Needs: -1, Survivors: []domain.Survivor{{Path: other}}, Note: domain.StepNote{TitleKind: media.MediaMovie, TMDBID: 2, Title: "Glasshouse", Year: 2015}}
			if _, _, err := f.changes.Propose(t.Context(), f.deleter, domain.PlanVersions, "", []domain.Step{step}); !errors.Is(err, fileops.ErrPlan) {
				t.Errorf("%s: %s: %v", when, at, err)
			}
		}
		if seen != 2 {
			t.Errorf("%s: %d files", when, seen)
		}
	}
	t.Run("sorted here", func(t *testing.T) {
		f := setup(t)
		fresh := housePlace + "glasshouse.mkv"
		if out := f.must(f.deleter, entry, Order{Clash: ClashBoth}); !out.Started || !f.has(fresh) {
			t.Fatal(f.tree())
		}
		apart(f, "at once", old, fresh)
		f.scan()
		apart(f, "after a scan", old, fresh)

		// A better version of either cannot replace the other one later.
		f.put("in/Glasshouse.2015.2160p.WEB-GRP.mkv", "2160 100 hevc", 60_000)
		f.scan()
		f.ready()
		for _, c := range f.entry("Glasshouse.2015.2160p.WEB-GRP.mkv").Main().Clashes {
			if came := c.Path == fresh; c.OtherYear != came || c.Replaceable == came {
				t.Errorf("%s: %+v", c.Path, c)
			}
		}
		if err := os.Remove(filepath.Join(f.root, "in/Glasshouse.2015.2160p.WEB-GRP.mkv")); err != nil {
			t.Fatal(err)
		}

		// Another name given by somebody, and the folder removed and added again.
		renamed := housePlace + "another name.mkv"
		if err := os.Rename(filepath.Join(f.root, fresh), filepath.Join(f.root, renamed)); err != nil {
			t.Fatal(err)
		}
		f.scan()
		apart(f, "renamed", old, renamed)
		for _, x := range must(f.st.Folders(t.Context())) {
			if x.Role == domain.RoleMovies {
				if err := f.files.RemoveFolder(t.Context(), f.admin, x.ID); err != nil {
					t.Fatal(err)
				}
			}
		}
		f.folder("films", domain.RoleMovies, false)
		f.scan()
		apart(f, "added again", old, renamed)
	})
	t.Run("sorted by another program", func(t *testing.T) {
		f := setup(t)
		settings := f.cfg.Get()
		settings.Safety.WhatIf = true
		if err := f.cfg.Save(settings); err != nil {
			t.Fatal(err)
		}
		f.look(0)
		moved := housePlace + "Glasshouse.mkv"
		if err := os.Rename(filepath.Join(f.root, "in", entry, "glasshouse.mkv"), filepath.Join(f.root, moved)); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(f.root, "in", entry)); err != nil {
			t.Fatal(err)
		}
		f.scan()
		f.look(0)
		apart(f, "found again", old, moved)
	})
}
