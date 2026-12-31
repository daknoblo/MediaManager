package domain

import "slices"

// Scope is the part of a title somebody wants. Season 0 and episode 0 mean all of
// it, season 0 with an episode is a special.
type Scope struct {
	Season  int
	Episode int
}

// All reports whether the scope is the whole title.
func (s Scope) All() bool { return s.Season == 0 && s.Episode == 0 }

// Valid reports whether the numbers make sense.
func (s Scope) Valid() bool {
	return s.Season >= 0 && s.Season <= 9999 && s.Episode >= 0 && s.Episode <= 9999
}

// Purpose says why somebody looks for a release.
type Purpose string

const (
	PurposeMissing Purpose = "missing" // nothing of it is there
	PurposeSmaller Purpose = "smaller"
	PurposeBetter  Purpose = "better"
)

// Purposes is the complete list in display order.
var Purposes = []Purpose{PurposeMissing, PurposeSmaller, PurposeBetter}

// Valid reports whether p is a known purpose.
func (p Purpose) Valid() bool { return slices.Contains(Purposes, p) }

// Origins of searches and downloads.
const (
	OriginPerson = "person"
	OriginAgent  = "agent"
	OriginWish   = "wish"
	OriginGap    = "gap" // the regular search for what is missing
)

// SearchState is the state of a search for releases.
type SearchState string

const (
	SearchQueued    SearchState = "queued"
	SearchRunning   SearchState = "running"
	SearchWaiting   SearchState = "waiting" // is repeated by itself, see the problem
	SearchDone      SearchState = "done"
	SearchFailed    SearchState = "failed"
	SearchCancelled SearchState = "cancelled"
)

// Open reports whether there is something left to happen.
func (s SearchState) Open() bool {
	return s == SearchQueued || s == SearchRunning || s == SearchWaiting
}

// DownloadState is the state of a download from its confirmation on.
type DownloadState string

const (
	DownloadWaiting    DownloadState = "waiting"    // has not been handed over
	DownloadSubmitting DownloadState = "submitting" // is being handed over right now
	DownloadUnclear    DownloadState = "unclear"    // nobody knows whether SABnzbd has it
	DownloadQueued     DownloadState = "queued"
	DownloadRunning    DownloadState = "downloading"
	DownloadProcessing DownloadState = "processing" // repairing, unpacking
	DownloadDone       DownloadState = "done"
	DownloadFailed     DownloadState = "failed"
	DownloadGone       DownloadState = "gone" // somebody removed it in SABnzbd
	DownloadCancelled  DownloadState = "cancelled"
)

// DownloadsActive lists the states before the end.
var DownloadsActive = []DownloadState{DownloadWaiting, DownloadSubmitting, DownloadUnclear, DownloadQueued, DownloadRunning, DownloadProcessing}

// Active reports whether the download is still going on.
func (s DownloadState) Active() bool { return slices.Contains(DownloadsActive, s) }

// Submitted reports whether SABnzbd has the job.
func (s DownloadState) Submitted() bool {
	return s == DownloadQueued || s == DownloadRunning || s == DownloadProcessing
}

// Reasons why a search or download waits or ended without success. They are codes
// for display and never contain anything another service said.
const (
	ProblemSetup      = "setup"      // the service is not set up
	ProblemOffline    = "offline"    // no answer
	ProblemKey        = "key"        // the API key is refused
	ProblemHost       = "host"       // SABnzbd does not know the name it was asked under
	ProblemAnswer     = "answer"     // an answer nobody understands
	ProblemQuota      = "quota"      // no requests left
	ProblemReserve    = "reserve"    // only the reserve for people is left
	ProblemGrabs      = "grabs"      // no downloads left
	ProblemNoIndexer  = "noIndexer"  // no indexer can be asked
	ProblemIndexer    = "indexer"    // the indexer did not deliver
	ProblemUnsure     = "unsure"     // nothing found, or something went wrong
	ProblemExpired    = "expired"    // the file is no longer offered
	ProblemFile       = "file"       // no NZB file
	ProblemPlace      = "place"      // the link leads into the own network
	ProblemCategory   = "category"   // SABnzbd does not have the category
	ProblemWhatIf     = "whatIf"     // the preview mode is on
	ProblemRejected   = "rejected"   // SABnzbd did not accept it
	ProblemSameName   = "sameName"   // SABnzbd has a job of this name already
	ProblemBusy       = "busy"       // other jobs come first
	ProblemNotFound   = "notFound"   // SABnzbd has no such job after an unclear hand-over
	ProblemOtherPlace = "otherPlace" // it ended up in another category
	ProblemLoad       = "load"       // SABnzbd could not complete it
	ProblemRights     = "rights"     // whoever confirmed it lost the permission
	ProblemMetadata   = "metadata"   // TMDB does not answer
)
