package chain

import (
	"cmp"
	"slices"
	"time"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/quality"
	"github.com/daknoblo/MediaManager/internal/sorting"
)

// soon is how long a complete download may take to appear in its folder.
const soon = 15 * time.Minute

// derive works out how far a part is. What is going on right now counts first, then
// whatever happened last, and only then what is there or missing.
func (f *facts) derive(p *part, there library.Presence) Chain {
	c := Chain{Title: p.title, Scope: p.scope, Episodes: p.episodes, Wished: p.wish != nil, First: StepWanted}
	if p.title.TMDBID <= 0 {
		c.Name = p.name
	}
	c.Have, c.Need = held(p, there)
	complete := c.Need > 0 && c.Have >= c.Need

	d, q, t := newest(p.downloads), newestSearch(p.searches), track(p.tracks)
	if d != nil && t != nil && t.DownloadID != d.ID && t.Changed.Before(d.CreatedAt) {
		t = nil // it has to do with something from before
	}
	if q != nil {
		c.Search, c.Purpose = q.ID, q.Purpose
	}
	if d != nil {
		c.Download, c.Purpose = d.ID, d.Purpose
	}
	if t != nil {
		c.Item, c.Plan, c.Verdict = t.Item, t.Plan, t.Verdict
	}
	switch {
	case p.wish != nil || c.Purpose == domain.PurposeMissing:
	case q != nil:
		c.First = StepSearch
	case d != nil:
		c.First = StepChoose
	case t != nil:
		c.First = StepSort
	}
	upgrade := c.Purpose != "" && c.Purpose != domain.PurposeMissing
	later := q != nil && (d == nil || q.CreatedAt.After(d.CreatedAt))
	handled := q != nil && t != nil && t.Changed.After(q.FinishedAt)
	arrived := t != nil && t.Arrived()
	c.Arrived = arrived || (complete && d != nil && d.State == domain.DownloadDone && t == nil && !upgrade)
	// Entries are only told about for some time. After that nobody knows more than what is there.
	forgotten := d != nil && t == nil && d.State == domain.DownloadDone && f.now.Sub(d.FinishedAt) > sorting.TrackedFor
	// Somebody has cleared the comparison, so nobody knows any more where it went.
	unknown := t != nil && t.State == sorting.StateGone && !t.Sorted && t.Outcome == sorting.OutcomeOpen
	// A better version is only there once it was sorted.
	better := upgrade && !forgotten && d != nil && (d.State == domain.DownloadFailed || (d.State == domain.DownloadDone && !arrived && !unknown))
	undecided := p.wish != nil && p.wish.state == domain.WishOpen && !complete
	switch {
	case undecided && f.plain:
		// What others have begun with it is nothing somebody learns from an own wish.
		f.wanted(&c, p)
	case d != nil && d.State.Active():
		f.loading(&c, d)
	case t != nil && open(t):
		f.sorting(&c, t)
	case later && q.State.Open():
		f.searching(&c, q)
	case undecided:
		f.wanted(&c, p)
	case later && q.State == domain.SearchDone && (!complete || upgrade) && !handled:
		f.found(&c, p, q, complete)
	case complete && !better:
		c.is(StepThere, There, Done, cmpTime(ended(d, t), last(p)))
		c.Other = arrived && t.State == sorting.StateGone && !t.Sorted
	case t != nil:
		f.over(&c, t)
	case forgotten:
		f.rest(&c, d.FinishedAt)
	case d != nil && d.State == domain.DownloadDone:
		f.arriving(&c, d)
	case d != nil && d.State == domain.DownloadFailed:
		f.failed(&c, p, d, q)
	case d != nil && d.State == domain.DownloadGone:
		c.is(StepLoad, Removed, Idle, d.FinishedAt)
		f.may(&c, DoSearch, domain.Download)
	default:
		f.wanted(&c, p)
	}
	return c
}

func (c *Chain) is(step Step, state string, mood Mood, at time.Time) {
	c.Step, c.State, c.Mood, c.Changed = step, state, mood, at
}

// may offers something to do. If the asking person cannot do it, it says who can, and what
// asked for them only waits.
func (f *facts) may(c *Chain, do string, p domain.Permission) {
	able := f.actor.Can(p)
	if p == NeedsAdmin {
		able = f.actor.Administrator()
	}
	if able {
		c.Do = do
		return
	}
	c.Needs = p
	if c.Mood == Asks {
		c.Mood = Waits
	}
}

// held returns how much of a part is there and how much there could be.
func held(p *part, there library.Presence) (have, need int) {
	switch {
	case p.title.TMDBID <= 0:
		return 0, 0
	case p.title.Kind == media.MediaSeries && len(p.episodes) > 0:
		for _, n := range p.episodes {
			if there.Numbers[[2]int{p.scope.Season, n}] {
				have++
			}
		}
		return have, len(p.episodes)
	default:
		return there.Part(p.title, p.scope)
	}
}

func newest(list []acquisition.Loaded) *acquisition.Loaded {
	var best *acquisition.Loaded
	for i := range list {
		d := &list[i]
		if d.State == domain.DownloadCancelled {
			continue
		}
		if best == nil || (d.State.Active() && !best.State.Active()) || (d.State.Active() == best.State.Active() && d.ID > best.ID) {
			best = d
		}
	}
	return best
}

func newestSearch(list []acquisition.Trace) *acquisition.Trace {
	var best *acquisition.Trace
	for i := range list {
		q := &list[i]
		if q.State == domain.SearchCancelled || q.State == domain.SearchFailed {
			continue
		}
		if best == nil || (q.State.Open() && !best.State.Open()) || (q.State.Open() == best.State.Open() && q.ID > best.ID) {
			best = q
		}
	}
	return best
}

// open reports whether an entry is still in the download folder and nobody has settled it.
func open(t *sorting.Track) bool {
	switch t.State {
	case sorting.StateWaiting, sorting.StateReview, sorting.StateCertain, sorting.StateWorking:
		return true
	}
	return false
}

// track returns the entry that counts: one something has to be done with, or the last one.
func track(list []sorting.Track) *sorting.Track {
	var best *sorting.Track
	for i := range list {
		t := &list[i]
		if best == nil || (open(t) && !open(best)) || (open(t) == open(best) && t.Changed.After(best.Changed)) {
			best = t
		}
	}
	return best
}

func ended(d *acquisition.Loaded, t *sorting.Track) time.Time {
	switch {
	case t != nil:
		return t.Changed
	case d != nil:
		return d.FinishedAt
	}
	return time.Time{}
}

func last(p *part) time.Time {
	var at time.Time
	for _, q := range p.searches {
		if q.CreatedAt.After(at) {
			at = q.CreatedAt
		}
	}
	if p.wish != nil && p.wish.at.After(at) {
		at = p.wish.at
	}
	return at
}

// broken are problems that only end when somebody changes the settings.
func broken(problem string) bool {
	return slices.Contains([]string{domain.ProblemSetup, domain.ProblemKey, domain.ProblemHost, domain.ProblemCategory}, problem)
}

func (f *facts) loading(c *Chain, d *acquisition.Loaded) {
	c.Percent = d.Percent
	switch d.State {
	case domain.DownloadWaiting, domain.DownloadSubmitting:
		c.is(StepLoad, Queued, Busy, d.CreatedAt)
		if d.Problem == "" {
			return
		}
		c.Mood, c.Why = Waits, Why{AreaDownload, d.Problem}
		switch {
		case d.Problem == domain.ProblemWhatIf:
			f.may(c, DoSafety, NeedsAdmin)
		case broken(d.Problem):
			c.Mood = Asks
			f.may(c, DoConnect, domain.Settings)
		default:
			f.may(c, DoRetry, domain.Download)
		}
	case domain.DownloadUnclear:
		c.is(StepLoad, Unclear, Busy, d.UpdatedAt)
		if d.Problem != "" {
			c.Mood, c.Why = Asks, Why{AreaDownload, d.Problem}
			f.may(c, DoRetry, domain.Download)
		}
	default:
		state := Loading
		switch {
		case d.State == domain.DownloadProcessing:
			state = Unpacking
		case d.Paused:
			state = Paused
		case d.State == domain.DownloadQueued:
			state = InLine
		}
		c.is(StepLoad, state, Busy, d.SubmittedAt)
		if d.Problem != "" {
			c.Why = Why{AreaDownload, d.Problem}
		}
		switch h := f.trail.SABnzbd; {
		case !h.Configured:
			c.Mood, c.Why = Asks, Why{AreaService, domain.ProblemSetup}
			f.may(c, DoConnect, domain.Settings)
		case h.Problem != "":
			c.Mood, c.Why = Waits, Why{AreaService, h.Problem}
			if broken(h.Problem) {
				c.Mood = Asks
				f.may(c, DoConnect, domain.Settings)
			}
		case state == Paused:
			c.Mood = Waits
			f.may(c, DoDownloads, domain.Download)
		default:
			f.may(c, DoDownloads, domain.LibraryView)
		}
	}
}

func (f *facts) sorting(c *Chain, t *sorting.Track) {
	c.Preview = f.tracks.Preview != ""
	switch t.State {
	case sorting.StateWaiting:
		c.is(StepSort, Settling, Busy, t.Changed)
		if t.Reason != "" {
			c.Why = Why{AreaWait, t.Reason}
		}
		if t.Reason == sorting.WaitRead || t.Reason == sorting.WaitLookup || t.Reason == sorting.WaitEmpty {
			c.Mood = Waits
		}
		if f.tracks.Problem != "" {
			c.Mood, c.Why = Waits, Why{AreaDrive, f.tracks.Problem}
		}
		f.may(c, DoLook, domain.LibraryView)
	case sorting.StateWorking:
		c.is(StepSort, Sorting, Busy, t.Changed)
		if t.Stop != "" {
			c.Mood, c.Why = Waits, Why{AreaPlan, t.Stop}
		}
		f.may(c, DoPlan, domain.LibraryView)
	case sorting.StateCertain:
		if c.Preview {
			f.shown(c, t)
			return
		}
		c.is(StepSort, Ready, Asks, t.Changed)
		if f.tracks.Auto {
			c.Mood = Busy
			f.may(c, DoLook, domain.LibraryView)
			return
		}
		f.may(c, DoSort, domain.Sort)
	default:
		if c.Preview && t.Decided {
			f.shown(c, t)
			return
		}
		c.is(StepSort, Decide, Asks, t.Changed)
		c.Why = Why{AreaReview, t.Reason}
		if t.Reason == sorting.WhyProblem && t.Stop != "" {
			c.Why = Why{AreaStop, t.Stop}
		}
		f.may(c, DoSort, domain.Sort)
	}
}

// shown is where everything ends in preview mode, unless another program goes on.
func (f *facts) shown(c *Chain, t *sorting.Track) {
	c.is(StepSort, WouldSort, Shown, t.Changed)
	c.Why = Why{AreaPreview, f.tracks.Preview}
	f.may(c, DoLook, domain.LibraryView)
}

func (f *facts) searching(c *Chain, q *acquisition.Trace) {
	c.is(StepSearch, Searching, Busy, q.CreatedAt)
	if q.State == domain.SearchWaiting {
		c.Mood, c.Why = Waits, Why{AreaSearch, q.Problem}
		if broken(q.Problem) {
			c.Mood = Asks
			f.may(c, DoConnect, domain.Settings)
			return
		}
	}
	f.may(c, DoWatch, domain.Download)
}

func (f *facts) found(c *Chain, p *part, q *acquisition.Trace, complete bool) {
	if q.Usable && q.Fits > 0 {
		c.Fits, c.Regular = q.Fits, q.Origin == domain.OriginGap
		if f.actor.Can(domain.Download) {
			c.Best = q.Best
		}
		c.is(StepChoose, Choose, Asks, q.FinishedAt)
		if complete {
			c.Mood = Idle // it is there, so nobody has to choose
		}
		f.may(c, DoChoose, domain.Download)
		return
	}
	c.is(StepSearch, NotFound, Idle, q.FinishedAt)
	if q.Problem != "" {
		c.Why = Why{AreaSearch, q.Problem}
	}
	if q.Found > 0 && !q.Usable {
		c.State = Expired
	}
	if p.wish != nil && p.wish.state == domain.WishApproved && f.trail.Prowlarr.Configured {
		c.Mood = Waits // it is looked for every day
	}
	f.may(c, DoSearch, domain.Download)
}

// over is about an entry nothing happens with any more.
func (f *facts) over(c *Chain, t *sorting.Track) {
	if t.State == sorting.StateKept {
		c.is(StepSort, Kept, Idle, t.Changed)
		f.may(c, DoLook, domain.LibraryView)
		return
	}
	if t.State == sorting.StateDone || t.Sorted {
		// It was there once. If it is not any more, it is missing again.
		f.rest(c, t.Changed)
		return
	}
	c.Other = true
	switch t.Outcome {
	case sorting.OutcomeSame, sorting.OutcomeName, sorting.OutcomeTitle, sorting.OutcomeOther, sorting.OutcomeFolder, sorting.OutcomeKept:
		c.is(StepSort, Astray, Idle, t.Changed)
		f.may(c, DoCompare, domain.LibraryView)
	default:
		if t.Outcome != sorting.OutcomeGone && !f.tracks.ReadAt.After(t.Changed) {
			c.is(StepSort, Elsewhere, Waits, t.Changed)
			f.may(c, DoRead, domain.Sort)
			return
		}
		c.is(StepSort, Lost, Idle, t.Changed)
		f.may(c, DoSearch, domain.Download)
	}
}

// arriving is about a complete download nobody has found in a download folder.
func (f *facts) arriving(c *Chain, d *acquisition.Loaded) {
	switch {
	case d.At == "":
		c.is(StepSort, Unwatched, Asks, d.FinishedAt)
		c.Why = Why{AreaPlace, PlaceOutside}
		f.may(c, DoConnect, domain.Settings)
	case !f.tracks.Watched(d.At):
		c.is(StepSort, Unwatched, Asks, d.FinishedAt)
		c.Why = Why{AreaPlace, PlaceNoRole}
		f.may(c, DoFolders, NeedsAdmin)
	case f.now.Sub(d.FinishedAt) < soon || f.tracks.Problem != "":
		c.is(StepSort, Loaded, Busy, d.FinishedAt)
		if f.tracks.Problem != "" {
			c.Mood, c.Why = Waits, Why{AreaDrive, f.tracks.Problem}
		}
	default:
		c.is(StepSort, Nowhere, Idle, d.FinishedAt)
		f.may(c, DoSearch, domain.Download)
	}
}

func (f *facts) failed(c *Chain, p *part, d *acquisition.Loaded, q *acquisition.Trace) {
	c.is(StepLoad, Failed, Asks, d.FinishedAt)
	if f.now.Sub(d.FinishedAt) > RecentFor {
		c.Mood = Idle // nobody cared
	}
	c.Why = Why{AreaDownload, d.Problem}
	if q != nil && q.Usable && q.Fits > 1 {
		c.Fits = q.Fits
		f.may(c, DoChoose, domain.Download) // another one of the same search
		return
	}
	f.may(c, DoSearch, domain.Download)
}

func (f *facts) wanted(c *Chain, p *part) {
	switch {
	case p.wish == nil:
		f.rest(c, last(p))
	case p.wish.state == domain.WishOpen:
		c.is(StepWanted, Asked, Asks, p.wish.at)
		f.may(c, DoApprove, domain.WishApprove)
	case p.title.ReleaseDate > f.now.Format(time.DateOnly):
		c.is(StepWanted, Unreleased, Waits, p.wish.at)
	case !f.trail.Prowlarr.Configured:
		c.is(StepWanted, Approved, Asks, p.wish.at)
		c.Why = Why{AreaSearch, domain.ProblemSetup}
		f.may(c, DoConnect, domain.Settings)
	default:
		c.is(StepWanted, Approved, Waits, p.wish.at)
		f.may(c, DoSearch, domain.Download)
	}
}

// rest is what is left if nothing is going on.
func (f *facts) rest(c *Chain, at time.Time) {
	c.is(StepWanted, Missing, Idle, at)
	if c.Have > 0 && c.Have < c.Need {
		c.State = Partly
	}
	if c.Have > 0 && c.Have >= c.Need {
		c.is(StepThere, There, Done, at)
		return
	}
	f.may(c, DoSearch, domain.Download)
}

// roughly are the states people learn who may not view the library. Which program has a file
// and why it is not sorted yet is nothing for them.
func (c Chain) roughly() string {
	switch {
	case c.Step == StepSort:
		return Loaded
	case c.State == Unclear:
		return Queued
	default:
		return c.State
	}
}

// plainly leaves out what only people who may view the library learn: names, numbers and
// reasons say more than how far something is.
func (c Chain) plainly() Chain {
	out := Chain{Title: c.Title, Scope: c.Scope, Step: c.Step, First: StepWanted, State: c.roughly(), Mood: c.Mood, Percent: c.Percent, Wished: c.Wished, Changed: c.Changed, Plain: true}
	switch {
	case c.State == Asked:
		out.Do, out.Needs = c.Do, c.Needs
	case c.Mood != Done:
		out.Mood = Waits
	}
	return out
}

// Compared reports whether there is a verdict worth a warning.
func (c Chain) Compared() bool {
	return cmp.Or(c.Verdict, quality.VerdictUnknown) != quality.VerdictUnknown
}
