package web

import (
	"testing"

	"github.com/daknoblo/MediaManager/internal/clearing"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/i18n"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/sorting"
)

// Codes that come from services only turn into messages at run time.
func TestCodesAboutSortingHaveMessages(t *testing.T) {
	catalog, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string][]string{
		"intake.done.": IntakeDone,
		"intake.why.": {domain.DoubtTitle, domain.DoubtEpisode, domain.DoubtDate, domain.DoubtUnknown, domain.DoubtAmbiguous, domain.DoubtYear, sorting.WhyArchive, sorting.WhyDisc, sorting.WhyNoVideo, sorting.WhyFolder,
			sorting.WhyClash, sorting.WhyTwice, sorting.WhyFailed, sorting.WhyYear, sorting.WhyEpisode, sorting.WhyShort, sorting.WhyLength, sorting.WhyUnread, sorting.WhyPart, sorting.WhyOther, sorting.WhyAI,
			sorting.WhyUnsure, sorting.WhyProblem, sorting.WhySeveral, sorting.WhyHidden, sorting.WhyLeftover},
		"intake.wait.":     {sorting.WaitBusy, sorting.WaitQuiet, sorting.WaitRead, sorting.WaitGrow, sorting.WaitEmpty, sorting.WaitLookup},
		"intake.state.":    {sorting.StateWaiting, sorting.StateReview, sorting.StateCertain, sorting.StateWorking, sorting.StateDone, sorting.StateKept, sorting.StateGone},
		"intake.rule.":     {naming.RestSample, naming.RestProof, naming.RestJunk, naming.RestRepair},
		"intake.action.":   {sorting.ActionMove, sorting.ActionKeep, sorting.ActionDelete},
		"clash.":           {sorting.ClashBoth, sorting.ClashReplace, sorting.ClashDiscard},
		"plan.waits.":      {domain.StopWhatIf, domain.StopReadOnly, domain.StopOffline},
		"plan.state.":      {string(domain.PlanConfirmed), string(domain.PlanDone), string(domain.PlanPartly), string(domain.PlanFailed)},
		"plan.back.":       {string(domain.PlanSort), string(domain.PlanVersions), string(domain.PlanDownload), string(domain.PlanTitles)},
		"plan.step.":       {string(domain.StepPlanned), string(domain.StepWorking), string(domain.StepDone), string(domain.StepFailed), string(domain.StepUnclear)},
		"compare.nowhere.": {"open", sorting.OutcomeSearching, sorting.OutcomeGone},
		"compare.outcome.": {"open"},
		"plan.stop.": {domain.StopGone, domain.StopChanged, domain.StopExists, domain.StopLast, domain.StopYear, domain.StopTitle, domain.StopUnsupported, domain.StopReadOnly, domain.StopFull, domain.StopName, domain.StopDenied, domain.StopInUse,
			domain.StopPlace, domain.StopRule, domain.StopRights, domain.StopMismatch, domain.StopNeeds, domain.StopLost, domain.StopBusy, domain.StopExpired, domain.StopWhole, domain.StopWhatIf},
		"cleanup.left.":   {clearing.LeftUnsure, clearing.LeftUnconfirmed, clearing.LeftShared, clearing.LeftDownload, clearing.LeftTwice, clearing.LeftOther, clearing.LeftUnknown, clearing.LeftUnread},
		"cleanup.warn.":   {clearing.WarnWanted, clearing.WarnMine, clearing.WarnOpen, clearing.WarnApproved, clearing.WarnTracked, clearing.WarnKept},
		"cleanup.reason.": clearing.Reasons,
		"cleanup.sort.":   {clearing.SortSize, clearing.SortSeen, clearing.SortAdded, clearing.SortRating, clearing.SortName},
	}
	for _, o := range sorting.Outcomes {
		keys["compare.outcome."] = append(keys["compare.outcome."], outcomeKey(o))
	}
	for _, locale := range []string{"de", "en"} {
		tr := catalog.For(locale)
		for prefix, codes := range keys {
			for _, code := range codes {
				if text := tr.T(prefix + code); text == prefix+code {
					t.Errorf("%s: no message %s", locale, text)
				}
			}
		}
	}
}
