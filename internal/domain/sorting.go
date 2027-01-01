package domain

import (
	"strings"
	"time"
)

// Stamp tells one state of a file from another. Inode numbers are no part of it,
// because network drives make them up.
type Stamp struct {
	Size    int64  `json:"size"`
	ModTime int64  `json:"mtime"` // nanoseconds
	Print   string `json:"print"` // hash of some places of the content
}

// StepKind is what happens to a file.
type StepKind string

const (
	StepMove   StepKind = "move"
	StepDelete StepKind = "delete"
	StepTidy   StepKind = "tidy" // remove a directory if nothing is left in it
)

// StepState is how far a step is.
type StepState string

const (
	StepPlanned StepState = "planned"
	StepWorking StepState = "working"
	StepDone    StepState = "done"
	StepFailed  StepState = "failed"  // nothing happened, or it was taken back
	StepUnclear StepState = "unclear" // a person has to look where the file is
)

// Reasons why a step ends without success or waits.
const (
	StopGone        = "gone"        // the file is not there any more
	StopChanged     = "changed"     // the file is different from what was shown
	StopExists      = "exists"      // something of this name is at the target
	StopLast        = "last"        // it would have been the last version
	StopYear        = "otherYear"   // the names speak of different years
	StopTitle       = "otherTitle"  // one of the files lies in the directory of another title
	StopUnsupported = "unsupported" // the drive cannot move without the risk of overwriting
	StopReadOnly    = "readOnly"    // the media are mounted for reading only
	StopFull        = "full"        // no space left
	StopName        = "name"        // the drive does not accept the name
	StopDenied      = "denied"      // no permission of the file system
	StopInUse       = "inUse"       // another program uses the file
	StopPlace       = "place"       // the folder is not meant for that
	StopRule        = "rule"        // it may not be deleted without a person
	StopRights      = "rights"      // whoever confirmed it lost the permission
	StopMismatch    = "mismatch"    // the copy was different from the original
	StopNeeds       = "needs"       // a step before did not work
	StopLost        = "lost"        // neither at its place nor at the target
	StopWhatIf      = "whatIf"      // the preview mode was switched on
	StopOffline     = "offline"     // the drive does not answer
	StopBusy        = "busy"        // something else is going on with the title
	StopExpired     = "expired"     // it waited too long since it was confirmed
	StopWhole       = "whole"       // another file of the plan was not as shown, so the rest stays
)

// Survivor is a file that must be there while another one is deleted.
type Survivor struct {
	Path  string `json:"path"`
	Stamp Stamp  `json:"stamp"`
	// Moved is set for a file that was just put there: a copy can have another time.
	Moved bool `json:"moved,omitempty"`
}

// StepNote says what a file is, for the inventory and for display.
type StepNote struct {
	TitleKind string     `json:"titleKind,omitempty"`
	TMDBID    int64      `json:"tmdbId,omitempty"`
	Title     string     `json:"title,omitempty"`
	Original  string     `json:"original,omitempty"` // in the original language
	Year      int        `json:"year,omitempty"`
	Season    int        `json:"season,omitempty"`
	Episodes  []int      `json:"episodes,omitempty"`
	ByPerson  bool       `json:"byPerson,omitempty"` // the title was chosen by a person
	Guessed   bool       `json:"guessed,omitempty"`  // the title comes from a language model
	Unsure    bool       `json:"unsure,omitempty"`   // several titles have this name
	Tech      *Technical `json:"tech,omitempty"`     // if it was examined
}

// Step is one change of a file. Paths are below the root.
type Step struct {
	ID     int64
	Plan   string
	Seq    int
	Kind   StepKind
	Source string
	Target string
	Stamp  Stamp
	// Survivors protect a deletion: it only happens while one of them is there.
	Survivors []Survivor
	Needs     int    // number of the step that has to be done before, or -1
	Rule      string // why it may be deleted without a person, empty if a person decided
	Note      StepNote

	State    StepState
	Phase    string
	Aside    string
	Partial  string
	Checksum string
	Problem  string

	StartedAt  time.Time
	FinishedAt time.Time
}

// PlanKind is what a plan is for.
type PlanKind string

const (
	PlanSort     PlanKind = "sort"
	PlanVersions PlanKind = "versions"
	PlanDownload PlanKind = "download"
	// PlanTitles deletes whole titles or seasons: nothing of them stays. Only a person can make
	// and confirm one, never a program or the application itself.
	PlanTitles PlanKind = "titles"
)

// PlanState is how far a plan is.
type PlanState string

const (
	PlanOpen      PlanState = "open" // only shown
	PlanConfirmed PlanState = "confirmed"
	PlanDone      PlanState = "done"
	PlanPartly    PlanState = "partly"
	PlanFailed    PlanState = "failed"
)

// Plan is a list of changes that was shown and can be confirmed once.
type Plan struct {
	ID        string
	Kind      PlanKind
	Ref       string
	ActorType string
	UserID    int64
	TokenID   int64
	Actor     string
	Concealed bool // concerns folders only administrators may see
	State     PlanState
	Problem   string // why it waits
	Steps     []Step

	CreatedAt   time.Time
	ConfirmedAt time.Time
	FinishedAt  time.Time
}

// RefTitle begins the reference of a plan that gives the directory of a title another name.
// Only these move files inside the library.
const RefTitle = "title:"

// Renames reports whether it is such a plan.
func (p Plan) Renames() bool { return p.Kind == PlanSort && strings.HasPrefix(p.Ref, RefTitle) }

// Deletes reports whether files disappear.
func (p Plan) Deletes() bool {
	for _, s := range p.Steps {
		if s.Kind == StepDelete {
			return true
		}
	}
	return false
}
