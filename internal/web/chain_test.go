package web

import (
	"bytes"
	"strings"
	"testing"

	"github.com/daknoblo/MediaManager/internal/chain"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/i18n"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/sorting"
)

// Whatever a chain says at run time has words in every language.
func TestChainsHaveWords(t *testing.T) {
	catalog, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	states := map[chain.Step][]string{
		chain.StepWanted: {chain.Missing, chain.Asked, chain.Approved, chain.Unreleased, chain.Partly},
		chain.StepSearch: {chain.Searching, chain.NotFound, chain.Expired},
		chain.StepChoose: {chain.Choose},
		chain.StepLoad:   {chain.Queued, chain.Unclear, chain.InLine, chain.Loading, chain.Paused, chain.Unpacking, chain.Failed, chain.Removed},
		chain.StepSort: {chain.Loaded, chain.Unwatched, chain.Nowhere, chain.Settling, chain.Decide, chain.Ready, chain.WouldSort, chain.Sorting, chain.Kept, chain.Elsewhere,
			chain.Astray, chain.Lost},
		chain.StepThere: {chain.There},
	}
	whys := map[string][]string{
		chain.AreaWait: {sorting.WaitBusy, sorting.WaitQuiet, sorting.WaitRead, sorting.WaitGrow, sorting.WaitEmpty, sorting.WaitLookup}, chain.AreaPlan: {domain.StopWhatIf, domain.StopReadOnly, domain.StopOffline},
		chain.AreaPlace: {chain.PlaceOutside, chain.PlaceNoRole}, chain.AreaPreview: {"what_if", "read_only"}, chain.AreaDrive: {domain.ProblemTimeout, domain.ProblemRoot}, chain.AreaService: {domain.ProblemOffline},
		chain.AreaStop: {domain.StopFull, domain.StopDenied}, chain.AreaReview: {sorting.WhyClash}, chain.AreaDownload: {domain.ProblemLoad}, chain.AreaSearch: {domain.ProblemUnsure},
	}
	for _, locale := range []string{"de", "en"} {
		tr := catalog.For(locale)
		draw := func(name string, c chain.Chain) {
			t.Helper()
			var b bytes.Buffer
			ctx := WithViewer(t.Context(), Viewer{User: domain.User{Role: &domain.Role{Builtin: domain.BuiltinAdmin}}})
			if err := chainCard(tr, c, true).Render(ctx, &b); err != nil {
				t.Fatal(err)
			}
			for _, prefix := range []string{"chain.", "intake.", "plan.", "dl.", "rel.", "svc.", "folder.", "%!"} {
				if strings.Contains(b.String(), ">"+prefix) || strings.Contains(b.String(), "%!") {
					t.Errorf("%s, %s: a message is missing: %s", locale, name, b.String())
				}
			}
		}
		title := media.Title{Kind: media.MediaSeries, TMDBID: 1, Name: "Neon Harbour"}
		for step, list := range states {
			for _, state := range list {
				for _, plain := range []bool{false, true} {
					if plain && ((step == chain.StepSort && state != chain.Loaded) || state == chain.Unclear) {
						continue // nobody is told that
					}
					draw(state, chain.Chain{Title: title, Step: step, State: state, Plain: plain, Have: 1, Need: 2, Fits: 2, Verdict: "worse"})
				}
			}
		}
		for area, codes := range whys {
			for _, code := range codes {
				draw(area+" "+code, chain.Chain{Title: title, Step: chain.StepLoad, State: chain.Queued, Why: chain.Why{Area: area, Code: code}})
			}
		}
		for _, do := range []string{chain.DoSearch, chain.DoChoose, chain.DoWatch, chain.DoApprove, chain.DoRetry, chain.DoDownloads, chain.DoSort, chain.DoLook, chain.DoPlan, chain.DoRead, chain.DoCompare, chain.DoFolders, chain.DoConnect, chain.DoSafety} {
			draw(do, chain.Chain{Title: title, Step: chain.StepLoad, State: chain.Queued, Do: do, Plan: "abc"})
		}
		for _, needs := range []domain.Permission{domain.Download, domain.Sort, domain.Settings, domain.WishApprove, chain.NeedsAdmin} {
			draw(string(needs), chain.Chain{Title: title, Step: chain.StepLoad, State: chain.Queued, Mood: chain.Waits, Needs: needs})
		}
	}
}
