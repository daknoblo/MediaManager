// Package chain says how far a title, a season or an episode is on its way into the
// library: wanted, searched, chosen, loaded, sorted, there. Every page and every program
// asks here, so that no two of them tell a different story.
//
// Nothing is stored. The answer follows from what searches, downloads, entries of the
// download folders and the inventory say at the moment, and from what the asking person
// may know about them.
package chain

import (
	"time"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

// Step is one of the stages everything goes through.
type Step string

// The steps in their order.
const (
	StepWanted Step = "wanted" // it is missing, or somebody has asked for it
	StepSearch Step = "search"
	StepChoose Step = "choose"
	StepLoad   Step = "load"
	StepSort   Step = "sort"
	StepThere  Step = "there"
)

// Steps is the complete list.
var Steps = []Step{StepWanted, StepSearch, StepChoose, StepLoad, StepSort, StepThere}

// Mood says what has to happen for it to go on.
type Mood string

const (
	Idle  Mood = "idle"  // nothing is going on, but somebody could begin
	Busy  Mood = "busy"  // it goes on by itself
	Waits Mood = "waits" // it goes on once something else has happened, see Why and Needs
	Asks  Mood = "asks"  // the asking person has to do something
	Shown Mood = "shown" // it ends here, because files are only shown where they would go
	Done  Mood = "done"
)

// States within the steps.
const (
	Missing    = "missing"
	Asked      = "asked"    // a wish nobody has decided about
	Approved   = "approved" // a wish that is going to be searched for
	Unreleased = "unreleased"

	Searching = "searching"
	NotFound  = "notFound"
	Expired   = "expired" // the result is too old to choose from
	Choose    = "choose"

	Queued    = "queued"    // it will be handed over
	Unclear   = "unclear"   // nobody knows whether SABnzbd has it
	InLine    = "inLine"    // SABnzbd has it, but has not begun
	Loading   = "loading"   // see Percent
	Paused    = "paused"    // somebody has paused it in SABnzbd
	Unpacking = "unpacking" // repairing and unpacking
	Failed    = "failed"
	Removed   = "removed" // somebody took it out of SABnzbd

	Loaded    = "loaded"    // it is about to be looked at
	Unwatched = "unwatched" // it is where MediaManager does not look
	Nowhere   = "nowhere"   // nothing of it is in the download folder
	Settling  = "settling"  // it is not complete yet, or nobody can tell
	Decide    = "decide"
	Ready     = "ready"     // everything is clear, somebody or the automation sorts it
	WouldSort = "wouldSort" // it would be sorted if the preview mode was off
	Sorting   = "sorting"
	Kept      = "kept"      // a person wants it to stay in the download folder
	Elsewhere = "elsewhere" // another program took it, it is looked for
	Astray    = "astray"    // it was found, but not where it counts for this title
	Lost      = "lost"      // it was taken away and is nowhere to be found

	Partly = "partly" // some of it is there
	There  = "there"
)

// Areas a reason belongs to. The codes are those of the packages that found it.
const (
	AreaSearch   = "search"   // domain.Problem…, about Prowlarr
	AreaDownload = "download" // domain.Problem…, about the download
	AreaService  = "service"  // domain.Problem…, SABnzbd does not answer
	AreaWait     = "wait"     // sorting.Wait…
	AreaReview   = "review"   // sorting.Why…, domain.Doubt…
	AreaPlan     = "plan"     // domain.Stop…, why a change of files waits
	AreaStop     = "stop"     // domain.Stop…, what did not work
	AreaDrive    = "drive"    // domain.Problem…, about the download folder
	AreaPlace    = "place"    // PlaceOutside or PlaceUnknown
	AreaPreview  = "preview"  // fileops.WhatIf or fileops.ReadOnly
)

// Why a loaded file is not looked at.
const (
	PlaceOutside = "outside"  // it is not below the media directory
	PlaceNoRole  = "noFolder" // its folder is no download folder
)

// Why is the reason for a state.
type Why struct {
	Area string
	Code string
}

// Things the asking person can do next.
const (
	DoSearch    = "search"      // look for a release
	DoChoose    = "choose"      // choose one of a search
	DoWatch     = "watch"       // see how the search is going
	DoApprove   = "approve"     // decide about a wish
	DoRetry     = "retry"       // hand a download over again
	DoDownloads = "downloads"   // look at SABnzbd
	DoSort      = "sort"        // decide about an entry
	DoLook      = "look"        // look at an entry
	DoPlan      = "plan"        // see how a change of files is going
	DoRead      = "read"        // read the media folders
	DoCompare   = "compare"     // see where another program has put something
	DoFolders   = "folders"     // choose media folders
	DoConnect   = "connections" // set up SABnzbd or Prowlarr
	DoSafety    = "safety"      // switch the preview mode
)

// NeedsAdmin stands beside the permissions in Needs: nothing but being an administrator
// helps.
const NeedsAdmin domain.Permission = "admin"

// Chain is how far one part of a title is.
type Chain struct {
	Title media.Title
	// Name is that of an entry of a download folder whose title nobody knows.
	Name     string
	Scope    domain.Scope
	Episodes []int // if it is about several of one season
	Purpose  domain.Purpose

	Step  Step
	First Step // where it began; nothing is known about the steps before
	State string
	Mood  Mood
	Why   Why
	// Do is what the asking person can do next, empty if nothing. Needs is the permission of
	// those who can, if somebody else has to.
	Do    string
	Needs domain.Permission

	Percent int
	Have    int // released files that are there
	Need    int // released files
	Fits    int // releases to choose from
	// Best is the release that fits best, for people who may choose.
	Best *acquisition.Pick
	// Regular is set if nobody has asked for the search.
	Regular bool
	// Verdict says how the new file compares with what is there, see internal/quality.
	Verdict string
	Preview bool // files are only shown where they would go
	Other   bool // another program has sorted it
	Arrived bool // it has come this way, and was not there all the time
	Wished  bool

	Search   int64
	Download int64
	Item     int64
	Plan     string
	Changed  time.Time
	// Plain is set for people who only learn how far it is. All details are left out then.
	Plain bool
}

// Reached reports whether a step is over.
func (c Chain) Reached(s Step) bool {
	return index(s) < index(c.Step) || (s == c.Step && c.Mood == Done)
}

// Skipped reports whether nothing is known about a step.
func (c Chain) Skipped(s Step) bool { return index(s) < index(c.First) }

func index(s Step) int {
	for i, v := range Steps {
		if v == s {
			return i
		}
	}
	return 0
}

// Overlaps reports whether a chain is about at least a part of a scope.
func (c Chain) Overlaps(s domain.Scope) bool {
	if c.Scope.All() || s.All() {
		return true
	}
	if c.Scope.Season != s.Season {
		return false
	}
	if s.Episode == 0 || (c.Scope.Episode == 0 && len(c.Episodes) == 0) {
		return true
	}
	if len(c.Episodes) > 0 {
		for _, n := range c.Episodes {
			if n == s.Episode {
				return true
			}
		}
		return false
	}
	return c.Scope.Episode == s.Episode
}

// urgency orders chains by how much they matter to whoever looks.
func (c Chain) urgency() int {
	switch c.Mood {
	case Asks:
		return 0
	case Busy:
		return 1
	case Waits:
		return 2
	case Shown:
		return 3
	case Idle:
		return 4
	default:
		return 5
	}
}

// begun reports whether something has been done about it already.
func (c Chain) begun() bool { return c.Step != StepWanted && c.Step != StepThere }

// For returns the chain that says most about a part of a title: the one that is exactly
// about it, or else the most urgent of those that have something to do with it. It returns
// nil if there is none.
func For(list []Chain, kind string, id int64, scope domain.Scope) *Chain {
	var best *Chain
	for i := range list {
		c := &list[i]
		if c.Title.Kind != kind || c.Title.TMDBID != id || !c.Overlaps(scope) {
			continue
		}
		switch {
		case best == nil:
			best = c
		case c.begun() != best.begun():
			if c.begun() {
				best = c
			}
		case c.urgency() != best.urgency():
			if c.urgency() < best.urgency() {
				best = c
			}
		case c.Scope == scope && best.Scope != scope:
			best = c
		}
	}
	return best
}

// same reports whether two titles are one.
func same(a, b media.Title) bool { return a.Kind == b.Kind && a.TMDBID == b.TMDBID && a.TMDBID > 0 }
