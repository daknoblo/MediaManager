package web

import (
	"strings"
	"testing"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/i18n"
	"github.com/daknoblo/MediaManager/internal/quality"
	"github.com/daknoblo/MediaManager/internal/releases"
)

// Codes that come from services only turn into messages at run time.
func TestCodesAboutDownloadsHaveMessages(t *testing.T) {
	catalog, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string][]string{
		"dl.done.": DownloadsDone,
		"dl.problem.": {domain.ProblemSetup, domain.ProblemOffline, domain.ProblemKey, domain.ProblemHost, domain.ProblemAnswer, domain.ProblemQuota, domain.ProblemReserve, domain.ProblemGrabs,
			domain.ProblemNoIndexer, domain.ProblemIndexer, domain.ProblemUnsure, domain.ProblemExpired, domain.ProblemFile, domain.ProblemPlace, domain.ProblemCategory, domain.ProblemWhatIf,
			domain.ProblemRejected, domain.ProblemSameName, domain.ProblemBusy, domain.ProblemNotFound, domain.ProblemOtherPlace, domain.ProblemLoad, domain.ProblemRights, domain.ProblemMetadata},
		"rel.problem.":  {domain.ProblemSetup, domain.ProblemOffline, domain.ProblemKey, domain.ProblemAnswer, domain.ProblemQuota, domain.ProblemReserve, domain.ProblemNoIndexer, domain.ProblemUnsure, domain.ProblemMetadata},
		"svc.problem.":  {domain.ProblemSetup, domain.ProblemOffline, domain.ProblemKey, domain.ProblemHost, domain.ProblemAnswer, domain.ProblemNoIndexer},
		"survey.pause.": {acquisition.PauseSearches, acquisition.PauseLost, domain.ProblemReserve, domain.ProblemQuota},
		"rel.skipped.":  {domain.ProblemQuota, domain.ProblemReserve, domain.ProblemNoIndexer},
		"rel.origin.":   {domain.OriginPerson, domain.OriginAgent, domain.OriginWish},
		"dl.job.":       jobStates,
		"dl.priority.":  jobPriorities,
		"quality.note.": {releases.OtherTitle, releases.OtherYear, releases.OtherSeason, releases.OtherEpisode, releases.NoEpisode, releases.WholeSeason, releases.OnlyPart, releases.OtherCut, releases.Recorded,
			releases.NoSize, releases.NotSmaller, releases.HardlySmall, releases.NotBetter, releases.TooSmall, releases.ExtraFile, releases.Smaller, releases.Larger, releases.FitsProfile, releases.SeveralParts, releases.NameDiffers, releases.Compressed, releases.OnlyWritten},
		"settings.tab.": {"downloads", "safety"},
		"role.":         {string(domain.RoleAdmin), string(domain.RoleUser)},
		"role.hint.":    {string(domain.RoleAdmin), string(domain.RoleUser)},
	}
	for _, s := range append([]domain.DownloadState{domain.DownloadDone, domain.DownloadFailed, domain.DownloadGone, domain.DownloadCancelled}, domain.DownloadsActive...) {
		keys["dl.state."] = append(keys["dl.state."], string(s))
		if stateHint(s) {
			keys["dl.stateHint."] = append(keys["dl.stateHint."], string(s))
		}
	}
	for _, s := range []domain.SearchState{domain.SearchQueued, domain.SearchRunning, domain.SearchWaiting, domain.SearchDone, domain.SearchFailed, domain.SearchCancelled} {
		keys["rel.state."] = append(keys["rel.state."], string(s))
	}
	for _, p := range domain.Modules {
		keys["module."] = append(keys["module."], string(p))
		keys["module.hint."] = append(keys["module.hint."], string(p))
	}
	for _, p := range domain.Purposes {
		keys["rel.purpose."] = append(keys["rel.purpose."], string(p))
		keys["rel.purposeHint."] = append(keys["rel.purposeHint."], string(p))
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
		for want, note := range map[string]quality.Note{"5": {Code: releases.Smaller, Args: []any{int64(5e9)}}, "2015": {Code: releases.OtherYear, Args: []any{2015, 2020}}, "4K": {Code: "lowerHeight", Args: []any{1080, 2160}}} {
			if text := noteText(tr, note); !strings.Contains(text, want) || strings.Contains(text, "%!") {
				t.Errorf("%s: %q", locale, text)
			}
		}
	}
}
