package chain

import (
	"slices"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/sorting"
	"github.com/daknoblo/MediaManager/internal/store"
)

func person(permissions ...domain.Permission) domain.Actor {
	role := domain.RoleUser
	if len(permissions) == len(domain.Permissions) {
		role = domain.RoleAdmin
	}
	return domain.UserActor(domain.User{ID: 1, Role: role, Modules: permissions})
}

// Every situation has one state, a reason if it is stuck, and something to do for whoever
// can do it.
func TestEverySituationIsExplained(t *testing.T) {
	now := time.Now()
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	movie := media.Title{Kind: media.MediaMovie, TMDBID: 7, Name: "Glasshouse", ReleaseDate: "2015-03-01"}
	up := acquisition.Health{Configured: true, At: now}
	down := acquisition.Health{Configured: true, At: ago(time.Hour), Problem: domain.ProblemOffline}
	all := person(domain.Permissions...)
	download := func(state domain.DownloadState, problem string) acquisition.Loaded {
		return acquisition.Loaded{Download: store.Download{ID: 3, Title: movie, Purpose: domain.PurposeMissing, State: state, Problem: problem, Percent: 40, CreatedAt: ago(time.Hour), FinishedAt: ago(time.Minute)}, At: "in/Glasshouse"}
	}
	search := func(state domain.SearchState, problem string, fits int) acquisition.Trace {
		return acquisition.Trace{Search: store.Search{ID: 5, Title: movie, Purpose: domain.PurposeMissing, State: state, Problem: problem, Found: fits, CreatedAt: ago(2 * time.Hour), FinishedAt: ago(2 * time.Hour)}, Fits: fits, Usable: state == domain.SearchDone}
	}
	entry := func(state, reason string) sorting.Track {
		return sorting.Track{Item: 9, State: state, Reason: reason, DownloadID: 3, Title: movie, Changed: ago(time.Minute)}
	}
	base := facts{actor: all, now: now}
	base.trail.SABnzbd, base.trail.Prowlarr = up, up
	base.tracks.Folders = []string{"in"}
	with := func(change func(*facts)) facts { f := base; change(&f); return f }
	preview := with(func(f *facts) { f.tracks.Preview = "what_if" })
	loaded := []acquisition.Loaded{download(domain.DownloadDone, "")}

	for name, test := range map[string]struct {
		facts facts
		part  part
		there bool
		step  Step
		state string
		mood  Mood
		why   string
		do    string
	}{
		"missing":                           {base, part{}, false, StepWanted, Missing, Idle, "", DoSearch},
		"there":                             {base, part{}, true, StepThere, There, Done, "", ""},
		"a wish nobody has decided about":   {base, part{wish: &wish{state: domain.WishOpen}}, false, StepWanted, Asked, Asks, "", DoApprove},
		"an approved wish":                  {base, part{wish: &wish{state: domain.WishApproved}}, false, StepWanted, Approved, Waits, "", DoSearch},
		"nobody can search":                 {with(func(f *facts) { f.trail.Prowlarr = acquisition.Health{} }), part{wish: &wish{state: domain.WishApproved}}, false, StepWanted, Approved, Asks, "search setup", DoConnect},
		"a search":                          {base, part{searches: []acquisition.Trace{search(domain.SearchRunning, "", 0)}}, false, StepSearch, Searching, Busy, "", DoWatch},
		"Prowlarr is down":                  {base, part{searches: []acquisition.Trace{search(domain.SearchWaiting, domain.ProblemOffline, 0)}}, false, StepSearch, Searching, Waits, "search offline", DoWatch},
		"Prowlarr refuses the key":          {base, part{searches: []acquisition.Trace{search(domain.SearchWaiting, domain.ProblemKey, 0)}}, false, StepSearch, Searching, Asks, "search key", DoConnect},
		"nothing found":                     {base, part{searches: []acquisition.Trace{search(domain.SearchDone, domain.ProblemUnsure, 0)}}, false, StepSearch, NotFound, Idle, "search unsure", DoSearch},
		"nothing found for a wish":          {base, part{searches: []acquisition.Trace{search(domain.SearchDone, "", 0)}, wish: &wish{state: domain.WishApproved}}, false, StepSearch, NotFound, Waits, "", DoSearch},
		"releases to choose from":           {base, part{searches: []acquisition.Trace{search(domain.SearchDone, "", 4)}}, false, StepChoose, Choose, Asks, "", DoChoose},
		"it arrived without choosing":       {base, part{searches: []acquisition.Trace{search(domain.SearchDone, "", 4)}}, true, StepThere, There, Done, "", ""},
		"waiting for the limit":             {base, part{downloads: []acquisition.Loaded{download(domain.DownloadWaiting, domain.ProblemGrabs)}}, false, StepLoad, Queued, Waits, "download grabs", DoRetry},
		"without the category":              {base, part{downloads: []acquisition.Loaded{download(domain.DownloadWaiting, domain.ProblemCategory)}}, false, StepLoad, Queued, Asks, "download category", DoConnect},
		"a lost hand-over":                  {base, part{downloads: []acquisition.Loaded{download(domain.DownloadUnclear, domain.ProblemNotFound)}}, false, StepLoad, Unclear, Asks, "download notFound", DoRetry},
		"loading":                           {base, part{downloads: []acquisition.Loaded{download(domain.DownloadRunning, "")}}, false, StepLoad, Loading, Busy, "", DoDownloads},
		"loading while SABnzbd is down":     {with(func(f *facts) { f.trail.SABnzbd = down }), part{downloads: []acquisition.Loaded{download(domain.DownloadRunning, "")}}, false, StepLoad, Loading, Waits, "service offline", ""},
		"failed":                            {base, part{downloads: []acquisition.Loaded{download(domain.DownloadFailed, domain.ProblemLoad)}}, false, StepLoad, Failed, Asks, "download load", DoSearch},
		"failed with others to choose from": {base, part{downloads: []acquisition.Loaded{download(domain.DownloadFailed, domain.ProblemLoad)}, searches: []acquisition.Trace{search(domain.SearchDone, "", 4)}}, false, StepLoad, Failed, Asks, "download load", DoChoose},
		"taken out of SABnzbd":              {base, part{downloads: []acquisition.Loaded{download(domain.DownloadGone, "")}}, false, StepLoad, Removed, Idle, "", DoSearch},
		"just loaded":                       {base, part{downloads: loaded}, false, StepSort, Loaded, Busy, "", ""},
		"nobody looks there":                {with(func(f *facts) { f.tracks.Folders = nil }), part{downloads: loaded}, false, StepSort, Unwatched, Asks, "place noFolder", DoFolders},
		"the drive is down":                 {with(func(f *facts) { f.tracks.Problem = domain.ProblemTimeout }), part{downloads: loaded, tracks: []sorting.Track{entry(sorting.StateWaiting, sorting.WaitRead)}}, false, StepSort, Settling, Waits, "drive timeout", DoLook},
		"an unclear file":                   {base, part{downloads: loaded, tracks: []sorting.Track{entry(sorting.StateReview, sorting.WhyLength)}}, false, StepSort, Decide, Asks, "review length", DoSort},
		"the library has it":                {base, part{downloads: loaded, tracks: []sorting.Track{entry(sorting.StateReview, sorting.WhyClash)}}, true, StepSort, Decide, Asks, "review clash", DoSort},
		"certain":                           {base, part{downloads: loaded, tracks: []sorting.Track{entry(sorting.StateCertain, "")}}, false, StepSort, Ready, Asks, "", DoSort},
		"certain, and it is automatic":      {with(func(f *facts) { f.tracks.Auto = true }), part{downloads: loaded, tracks: []sorting.Track{entry(sorting.StateCertain, "")}}, false, StepSort, Ready, Busy, "", DoLook},
		"in preview mode":                   {preview, part{downloads: loaded, tracks: []sorting.Track{entry(sorting.StateCertain, "")}}, false, StepSort, WouldSort, Shown, "preview what_if", DoLook},
		"unclear in preview mode":           {preview, part{downloads: loaded, tracks: []sorting.Track{entry(sorting.StateReview, sorting.WhyLength)}}, false, StepSort, Decide, Asks, "review length", DoSort},
		"being sorted":                      {base, part{downloads: loaded, tracks: []sorting.Track{entry(sorting.StateWorking, "")}}, false, StepSort, Sorting, Busy, "", DoPlan},
		"stuck while being sorted":          {base, part{downloads: loaded, tracks: []sorting.Track{func() sorting.Track { t := entry(sorting.StateWorking, ""); t.Stop = domain.StopOffline; return t }()}}, false, StepSort, Sorting, Waits, "plan offline", DoPlan},
		"sorting did not work": {base, part{downloads: loaded, tracks: []sorting.Track{func() sorting.Track {
			t := entry(sorting.StateReview, sorting.WhyProblem)
			t.Stop = domain.StopFull
			return t
		}()}}, false, StepSort, Decide, Asks, "stop full", DoSort},
		"left where it is":          {base, part{downloads: loaded, tracks: []sorting.Track{entry(sorting.StateKept, "")}}, false, StepSort, Kept, Idle, "", DoLook},
		"another program took it":   {preview, part{downloads: loaded, tracks: []sorting.Track{entry(sorting.StateGone, "")}}, false, StepSort, Elsewhere, Waits, "", DoRead},
		"another program sorted it": {preview, part{downloads: loaded, tracks: []sorting.Track{entry(sorting.StateGone, "")}}, true, StepThere, There, Done, "", ""},
		"nowhere to be found":       {with(func(f *facts) { f.tracks.ReadAt = now }), part{downloads: loaded, tracks: []sorting.Track{entry(sorting.StateGone, "")}}, false, StepSort, Lost, Idle, "", DoSearch},
		"sorted and deleted again":  {base, part{downloads: loaded, tracks: []sorting.Track{func() sorting.Track { t := entry(sorting.StateGone, ""); t.Sorted = true; return t }()}}, false, StepWanted, Missing, Idle, "", DoSearch},
	} {
		test.part.title = movie
		c := test.facts.derive(&test.part, library.Presence{Owned: test.there})
		why := c.Why.Area
		if c.Why.Code != "" {
			why += " " + c.Why.Code
		}
		if c.Step != test.step || c.State != test.state || c.Mood != test.mood || why != test.why || c.Do != test.do {
			t.Errorf("%s: %s %s %s, why %q, do %q", name, c.Step, c.State, c.Mood, why, c.Do)
		}
		// Whoever cannot do it is not asked, but learns who can. Whoever only wished for it
		// learns nothing else than how far it is.
		watcher := test.facts
		watcher.actor = person(domain.LibraryView)
		if w := watcher.derive(&test.part, library.Presence{Owned: test.there}); w.Mood == Asks || w.State != c.State || w.Step != c.Step || (c.Mood == Asks && w.Needs == "") {
			t.Errorf("%s, for somebody who may only look: %+v", name, w)
		}
		if p := c.plainly(); p.Why != (Why{}) || p.Item+p.Download+p.Search != 0 || p.Plan != "" || p.Verdict != "" || p.Name != "" || p.State != c.roughly() {
			t.Errorf("%s says too much: %+v", name, p)
		}
	}
}

func TestSeriesCountWhatIsThere(t *testing.T) {
	series := media.Title{Kind: media.MediaSeries, TMDBID: 11, Name: "Neon Harbour", Seasons: []media.Season{{Number: 1, EpisodeCount: 10}, {Number: 2, EpisodeCount: 8}}}
	there := library.Presence{Owned: true, Episodes: map[int]int{1: 10, 2: 1}, Numbers: map[[2]int]bool{{2, 3}: true}}
	f := facts{actor: person(domain.Permissions...), now: time.Now()}
	for _, test := range []struct {
		part  part
		state string
		have  int
		need  int
	}{
		{part{scope: domain.Scope{Season: 1}}, There, 10, 10},
		{part{scope: domain.Scope{Season: 2}}, Partly, 1, 8},
		{part{scope: domain.Scope{Season: 2, Episode: 3}}, There, 1, 1},
		{part{scope: domain.Scope{Season: 2, Episode: 4}}, Missing, 0, 1},
		{part{scope: domain.Scope{Season: 2}, episodes: []int{3, 4}}, Partly, 1, 2},
		{part{}, Partly, 11, 18},
	} {
		test.part.title = series
		if c := f.derive(&test.part, there); c.State != test.state || c.Have != test.have || c.Need != test.need {
			t.Errorf("%v %v: %s, %d of %d", test.part.scope, test.part.episodes, c.State, c.Have, c.Need)
		}
	}
	list := []Chain{{Title: series, Scope: domain.Scope{Season: 1}, Step: StepThere, Mood: Done}, {Title: series, Scope: domain.Scope{Season: 2}, Step: StepLoad, Mood: Busy}, {Title: series, Scope: domain.Scope{Season: 2}, Episodes: []int{7, 8}, Step: StepSort, Mood: Asks}}
	for scope, want := range map[domain.Scope]int{{}: 2, {Season: 1}: 0, {Season: 2}: 2, {Season: 2, Episode: 1}: 1, {Season: 2, Episode: 7}: 2, {Season: 3}: -1} {
		got := -1
		if c := For(list, series.Kind, series.TMDBID, scope); c != nil {
			for i := range list {
				if c == &list[i] {
					got = i
				}
			}
		}
		if got != want {
			t.Errorf("%v: %d, want %d", scope, got, want)
		}
	}
}

// What was found in an independent review: wishes, better versions and what people learn who
// may not view the library.
func TestNothingElseHidesOrInvents(t *testing.T) {
	now, day := time.Now(), 24*time.Hour
	movie := media.Title{Kind: media.MediaMovie, TMDBID: 7, Name: "Glasshouse", ReleaseDate: "2015-03-01"}
	up := acquisition.Health{Configured: true, At: now}
	base := facts{actor: person(domain.Permissions...), now: now}
	base.trail.SABnzbd, base.trail.Prowlarr = up, up
	base.tracks.Folders = []string{"in"}
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	search := func(state domain.SearchState, at time.Time) []acquisition.Trace {
		return []acquisition.Trace{{Search: store.Search{ID: 5, Title: movie, Purpose: domain.PurposeMissing, State: state, CreatedAt: at, FinishedAt: at}}}
	}
	load := func(purpose domain.Purpose, state domain.DownloadState, at time.Time) []acquisition.Loaded {
		return []acquisition.Loaded{{Download: store.Download{ID: 3, Title: movie, Purpose: purpose, State: state, CreatedAt: at, FinishedAt: at}, At: "in/Glasshouse"}}
	}
	gone := func(outcome string) []sorting.Track {
		return []sorting.Track{{Item: 9, State: sorting.StateGone, DownloadID: 3, Title: movie, Outcome: outcome, Changed: ago(time.Minute)}}
	}
	open := &wish{title: movie, state: domain.WishOpen, at: now}
	for name, test := range map[string]struct {
		p     part
		there bool
		plain bool
		want  string
	}{
		"an old search does not hide an open wish":     {part{searches: search(domain.SearchDone, ago(20*day)), wish: open}, false, false, Asked},
		"nor does an old failure":                      {part{downloads: load(domain.PurposeMissing, domain.DownloadFailed, ago(20*day)), wish: open}, false, false, Asked},
		"what others search for is not told":           {part{searches: search(domain.SearchRunning, now), wish: open}, false, true, Asked},
		"a better version is still looked for":         {part{downloads: load(domain.PurposeBetter, domain.DownloadDone, ago(time.Hour)), tracks: gone(sorting.OutcomeSearching)}, true, false, Elsewhere},
		"a better version got lost":                    {part{downloads: load(domain.PurposeBetter, domain.DownloadDone, ago(time.Hour)), tracks: gone(sorting.OutcomeGone)}, true, false, Lost},
		"a better version was sorted by somebody else": {part{downloads: load(domain.PurposeBetter, domain.DownloadDone, ago(time.Hour)), tracks: gone(sorting.OutcomeSame)}, true, false, There},
		"a better version from long ago":               {part{downloads: load(domain.PurposeBetter, domain.DownloadDone, ago(40*day))}, true, false, There},
		"something from long ago is missing again":     {part{downloads: load(domain.PurposeMissing, domain.DownloadDone, ago(40*day))}, false, false, Missing},
	} {
		f := base
		f.plain = test.plain
		test.p.title = movie
		if c := f.derive(&test.p, library.Presence{Owned: test.there}); c.State != test.want {
			t.Errorf("%s: %s, want %s", name, c.State, test.want)
		}
	}
	for _, state := range []string{WouldSort, Elsewhere, Lost, Decide, Unwatched} {
		if c := (Chain{Title: movie, Step: StepSort, State: state, Mood: Shown, Needs: NeedsAdmin, Do: DoSort, Preview: true, Other: true}).plainly(); c.State != Loaded || c.Mood != Waits || c.Needs != "" || c.Do != "" || c.Preview || c.Other {
			t.Errorf("%s is told as %+v", state, c)
		}
	}
}

func TestEpisodesToChooseForAreOneEntry(t *testing.T) {
	entry := func(id int64, season, episode, fits int, state string) Chain {
		return Chain{Title: media.Title{Kind: media.MediaSeries, TMDBID: id}, Scope: domain.Scope{Season: season, Episode: episode}, State: state, Fits: fits, Search: int64(episode), Regular: episode != 3, Best: &acquisition.Pick{}}
	}
	list := []Chain{entry(1, 1, 5, 2, Choose), entry(2, 1, 1, 1, Choose), entry(1, 1, 4, 3, Choose), entry(1, 2, 3, 1, Choose), entry(1, 1, 7, 0, Failed), entry(1, 2, 2, 1, Choose), entry(1, 2, 0, 4, Choose)}
	got := bundle(list)
	if len(got) != 5 {
		t.Fatalf("%+v", got)
	}
	if b := got[0]; !slices.Equal(b.Episodes, []int{4, 5}) || b.Fits != 5 || b.Scope.Episode != 0 || b.Search != 0 || b.Best != nil || !b.Regular {
		t.Errorf("%+v", b)
	}
	if got[1].Search != 1 || got[1].Best == nil || got[2].Regular || got[3].State != Failed || got[4].Search != 0 || got[4].Fits != 4 {
		t.Errorf("%+v", got)
	}
}
