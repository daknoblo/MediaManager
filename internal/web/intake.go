package web

import (
	"slices"
	"strconv"
	"strings"

	"github.com/daknoblo/MediaManager/internal/clearing"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/i18n"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/quality"
	"github.com/daknoblo/MediaManager/internal/sorting"
)

// IntakeDone are the codes of successful changes about sorting.
var IntakeDone = []string{"looking", "refreshed", "asked", "kept", "titled", "started", "preview", "saved", "noted", "taken", "cleared", "returned", "named", "keeps", "released"}

// IntakeData is the model of the list of downloads to sort.
type IntakeData struct {
	Layout   Layout
	List     sorting.List
	Feedback Feedback
}

func (d IntakeData) url(show string, page int) string {
	if show == sorting.ShowReview {
		show = ""
	}
	n := ""
	if page > 1 {
		n = strconv.Itoa(page)
	}
	return link("/intake", "show", show, "page", n)
}

// IntakeItemData is the model of one download to sort.
type IntakeItemData struct {
	Layout    Layout
	Detail    sorting.Detail
	Searching bool
	Kind      string
	Query     string
	Results   []inventory.Candidate
	Feedback  Feedback
}

func (d IntakeItemData) address(rest string) string {
	return "/intake/" + strconv.FormatInt(d.Detail.ID, 10) + rest
}

// open reports whether something can be decided about the entry.
func (d IntakeItemData) open() bool {
	switch d.Detail.State {
	case sorting.StateReview, sorting.StateCertain, sorting.StateKept, sorting.StateDone:
		return len(d.Detail.Files) > 0
	default:
		return false
	}
}

func (d IntakeItemData) kind() string {
	if d.Kind != "" {
		return d.Kind
	}
	if f := d.Detail.Main(); f != nil && (f.TitleKind == media.MediaSeries || (f.TitleKind == "" && f.Name.Kind == domain.FileEpisode)) {
		return media.MediaSeries
	}
	return media.MediaMovie
}

func (d IntakeItemData) query() string {
	if d.Query != "" {
		return d.Query
	}
	f := d.Detail.Main()
	switch {
	case f == nil:
		return ""
	case f.Title != "":
		return f.Title
	default:
		return f.Name.Title
	}
}

// PlanData is the model of a plan, before and after somebody confirmed it.
type PlanData struct {
	Layout    Layout
	Plan      domain.Plan
	Reason    string // why confirming would change nothing
	Forbidden bool
	Feedback  Feedback
	Removal   *clearing.Removal // only for a plan that deletes whole titles
}

func (d PlanData) running() bool { return d.Plan.State == domain.PlanConfirmed }

// back is where somebody came from.
func (d PlanData) back() string {
	switch d.Plan.Kind {
	case domain.PlanSort:
		if title, ok := strings.CutPrefix(d.Plan.Ref, domain.RefTitle); ok {
			return "/title/" + title
		}
		return "/intake/" + d.Plan.Ref
	case domain.PlanVersions:
		return "/versions"
	case domain.PlanTitles:
		if d.Removal != nil && len(d.Removal.Titles) == 1 {
			return media.TitlePath(d.Removal.Titles[0].Kind, d.Removal.Titles[0].TMDBID)
		}
		return "/cleanup"
	default:
		return "/downloads"
	}
}

// ChangesData is the model of the journal.
type ChangesData struct {
	Layout   Layout
	Balance  fileops.Balance
	List     []fileops.Change
	Strays   []fileops.StrayFile
	Number   int
	Pages    int
	Feedback Feedback
}

// ComparisonData is the model of the result of the preview mode.
type ComparisonData struct {
	Layout   Layout
	Result   sorting.Comparison
	Preview  string
	Feedback Feedback
}

func (d ComparisonData) url(outcome string, page int) string {
	n := ""
	if page > 1 {
		n = strconv.Itoa(page)
	}
	return link("/intake/compare", "outcome", outcome, "page", n)
}

func outcomeKey(outcome string) string {
	if outcome == sorting.OutcomeOpen {
		return "open"
	}
	return outcome
}

func outcomeColor(outcome string) string {
	switch outcome {
	case sorting.OutcomeSame:
		return "bg-emerald-500/20 text-emerald-200"
	case sorting.OutcomeName, sorting.OutcomeTitle:
		return "bg-sky-500/20 text-sky-200"
	case sorting.OutcomeOpen, sorting.OutcomeSearching:
		return ""
	default:
		return "bg-amber-500/20 text-amber-200"
	}
}

// SortingData is the model of the settings about sorting.
type SortingData struct {
	Layout   Layout
	Settings sorting.Settings
	Notes    []sorting.FolderNote
	Service  string // the AI service, empty if none is set up
	Preview  string
	Feedback Feedback
}

// TakeoverData is the model of taking over from AutoFileMover.
type TakeoverData struct {
	Layout   Layout
	Found    *sorting.Takeover
	Feedback Feedback
}

func (d TakeoverData) notes(inside bool) []sorting.TakenNote {
	return slices.DeleteFunc(slices.Clone(d.Found.Notes), func(n sorting.TakenNote) bool { return (n.Path != "") != inside })
}

func intakeState(s string) string {
	switch s {
	case sorting.StateReview:
		return "bg-amber-500/20 text-amber-200"
	case sorting.StateCertain, sorting.StateDone:
		return "bg-emerald-500/20 text-emerald-200"
	case sorting.StateWorking:
		return "bg-sky-500/20 text-sky-200"
	default:
		return ""
	}
}

func stepColor(s domain.StepState) string {
	switch s {
	case domain.StepDone:
		return "bg-emerald-500/20 text-emerald-200"
	case domain.StepFailed, domain.StepUnclear:
		return "bg-rose-500/20 text-rose-200"
	case domain.StepWorking:
		return "bg-sky-500/20 text-sky-200"
	default:
		return ""
	}
}

func verdictColor(v string) string {
	switch v {
	case inventory.VerdictBetter:
		return "bg-emerald-500/20 text-emerald-200"
	case inventory.VerdictWorse:
		return "bg-rose-500/20 text-rose-200"
	default:
		return "bg-amber-500/20 text-amber-200"
	}
}

// sortedTitle names the title and episodes of a file.
func sortedTitle(f sorting.File) string {
	out := f.Title
	if f.Year > 0 {
		out += " (" + strconv.Itoa(f.Year) + ")"
	}
	if text := episodesText(f.Season, f.Episodes); text != "" {
		out += " " + text
	}
	return out
}

func noteTitle(n domain.StepNote) string {
	return sortedTitle(sorting.File{Title: n.Title, Year: n.Year, Season: n.Season, Episodes: n.Episodes})
}

// techFile lets the usual badges describe a file that is not in the inventory.
func techFile(f sorting.File) *domain.File {
	return &domain.File{Path: f.Path, Size: f.Size, Name: f.Name, Tech: f.Tech, Probe: f.Probe, ProbeError: "invalid"}
}

func shownPath(name string, f sorting.File) string {
	if f.Path == "" {
		return name
	}
	return f.Path
}

// verdictOf says how the videos of an entry compare with what the library has already.
func verdictOf(e sorting.Entry) string {
	var all []string
	for _, f := range e.Files {
		if f.Verdict != "" {
			all = append(all, f.Verdict)
		}
	}
	return quality.Together(all...)
}

func dirName(path string) string {
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		return path[:i]
	}
	return ""
}

// actions are what can be chosen for a file.
func actions(f sorting.File, mayDelete bool) []string {
	var out []string
	if (f.Kind == sorting.KindVideo && f.Known()) || (f.Kind == sorting.KindSidecar && f.Target != "") {
		out = append(out, sorting.ActionMove)
	}
	out = append(out, sorting.ActionKeep)
	if mayDelete {
		out = append(out, sorting.ActionDelete)
	}
	return out
}

// firstAction is the action that is selected first.
func firstAction(f sorting.File, mayDelete bool) string {
	if slices.Contains(actions(f, mayDelete), f.Action) {
		return f.Action
	}
	return sorting.ActionKeep
}

func clashChoices(f sorting.File, mayDelete bool) []string {
	out := []string{sorting.ClashBoth}
	if !mayDelete {
		return out
	}
	replace, discard := true, false
	for _, c := range f.Clashes {
		replace = replace && c.File != nil && c.Replaceable
		discard = discard || (c.File != nil && c.Covers)
	}
	if replace {
		out = append(out, sorting.ClashReplace)
	}
	if discard {
		out = append(out, sorting.ClashDiscard)
	}
	return out
}

// blockedText says why two files cannot be compared.
func blockedText(t *i18n.Translator, code string) string {
	switch code {
	case inventory.BlockedTitle, quality.BlockedLength, quality.BlockedUnread, quality.BlockedUnconfirmed, quality.BlockedProfile:
		return t.T("versions.blocked." + code)
	default:
		return ""
	}
}
