package web

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/i18n"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/quality"
	"github.com/daknoblo/MediaManager/internal/releases"
)

// DownloadsDone are the codes of successful changes about downloads and searches.
var DownloadsDone = []string{"loading", "existing", "changed", "partly", "removed", "deleted", "deleting", "readOnly", "retried", "cancelled", "saved", "preview", "agentsMayNotDelete", "reading", "hidden", "turnedDown", "termForgotten"}

// DownloadsData is the model of the page about downloads.
type DownloadsData struct {
	Layout   Layout
	Overview acquisition.Overview
	Feedback Feedback
}

// ReleasesData is the model of the list of searches.
type ReleasesData struct {
	Layout   Layout
	Searches []acquisition.Search
	Found    []FoundGroup // by the regular search
	Some     bool         // only those of one title are shown
	Indexers []acquisition.IndexerState
	Health   acquisition.Health
	Feedback Feedback
}

// ReleaseData is the model of one search with its result.
type ReleaseData struct {
	Layout   Layout
	Result   acquisition.Result
	All      bool // also what does not fit
	Asks     bool // a language model can suggest terms
	Names    Names
	Feedback Feedback
}

// RemovalData is the model of the question before something is deleted.
type RemovalData struct {
	Layout  Layout
	Removal acquisition.Removal
}

// ConnectionsData is the model of the settings about downloads.
type ConnectionsData struct {
	Layout   Layout
	State    acquisition.Connections
	Settings config.DownloadSettings
	Feedback Feedback
}

// SafetyData is the model of the settings about what may have an effect.
type SafetyData struct {
	Layout   Layout
	Safety   config.SafetySettings
	ReadOnly bool // the media are mounted for reading only
	Feedback Feedback
}

// releaseName is the name without a password that may follow it.
func releaseName(d acquisition.Download) string {
	name, _ := releases.Password(d.Release)
	return name
}

func releasePath(id int64) string { return "/releases/" + strconv.FormatInt(id, 10) }

// scopeText names a part of a series, or nothing for all of a title.
func scopeText(t *i18n.Translator, kind string, s domain.Scope) string {
	switch {
	case kind != media.MediaSeries:
		return ""
	case s.All():
		return t.T("wish.wholeSeries")
	case s.Episode > 0:
		return episodesText(s.Season, []int{s.Episode})
	default:
		return t.T("title.season", s.Season)
	}
}

func titleText(v media.Title) string {
	if year := yearText(v.ReleaseDate, v.Year); year != "" {
		return v.Name + " (" + year + ")"
	}
	return v.Name
}

// known picks a text for a code of another program, or shows the code itself.
func known(t *i18n.Translator, prefix, code string, codes []string) string {
	if slices.Contains(codes, code) {
		return t.T(prefix + code)
	}
	return code
}

var jobStates = []string{"downloading", "queued", "paused", "grabbing", "fetching", "checking", "propagating", "idle", "completed", "failed", "verifying", "repairing", "extracting", "moving", "running", "quickcheck"}

func jobState(t *i18n.Translator, status string) string {
	return known(t, "dl.job.", strings.ToLower(status), jobStates)
}

var jobPriorities = []string{"low", "normal", "high", "force"}

func priorityText(t *i18n.Translator, p string) string {
	return known(t, "dl.priority.", p, jobPriorities)
}

func stateColor(s domain.DownloadState) string {
	switch s {
	case domain.DownloadDone:
		return "bg-emerald-500/20 text-emerald-200"
	case domain.DownloadFailed, domain.DownloadGone:
		return "bg-rose-500/20 text-rose-200"
	case domain.DownloadUnclear:
		return "bg-amber-500/20 text-amber-200"
	case domain.DownloadCancelled:
		return ""
	default:
		return "bg-sky-500/20 text-sky-200"
	}
}

// byWhom says who asked for a download.
func byWhom(t *i18n.Translator, d acquisition.Download) string {
	switch {
	case d.Agent != "":
		return t.T("dl.byProgram", d.Agent)
	case d.User != "":
		return t.T("dl.byPerson", d.User)
	default:
		return ""
	}
}

// open lists downloads SABnzbd does not have (yet), ended ones without success
// included for a while.
func (d DownloadsData) open() []acquisition.Download {
	var out []acquisition.Download
	for _, v := range d.Overview.Downloads {
		if v.State.Active() || (v.State == domain.DownloadFailed && time.Since(v.FinishedAt) < 7*24*time.Hour) {
			out = append(out, v)
		}
	}
	return out
}

func (d DownloadsData) ended() []acquisition.Download {
	open := map[int64]bool{}
	for _, v := range d.open() {
		open[v.ID] = true
	}
	for _, e := range d.Overview.History {
		if e.Download != nil {
			open[e.Download.ID] = true
		}
	}
	var out []acquisition.Download
	for _, v := range d.Overview.Downloads {
		if !open[v.ID] {
			out = append(out, v)
		}
	}
	return out
}

func (d ReleaseData) offers() []acquisition.Offer {
	if d.All || d.Result.Fitting == 0 {
		return d.Result.Offers
	}
	var out []acquisition.Offer
	for _, o := range d.Result.Offers {
		if o.Fits || o.Download != nil || doubtful(o) {
			out = append(out, o)
		}
	}
	return out
}

// Names are further terms for a title, once somebody has asked for them.
type Names struct {
	List    []string
	Asked   string // tmdb or ai, empty if nobody has asked
	Problem bool
}

// doubtful reports whether a release only came up because of a term, so that it can be any
// title.
func doubtful(o acquisition.Offer) bool {
	return slices.ContainsFunc(o.Against, func(n quality.Note) bool { return n.Code == releases.OwnTerm })
}

// progressPath is where the page of a title says how far it is.
func progressPath(t media.Title) string { return media.TitlePath(t.Kind, t.TMDBID) + "#progress" }

// worse reports whether a release would be a step back.
func worse(o acquisition.Offer) bool { return o.Compared.Verdict == quality.VerdictWorse }

// used is how much of a limit is gone.
func used(t *i18n.Translator, n, limit int) string {
	if limit == 0 {
		return t.T("svc.noLimit", n)
	}
	return t.T("svc.ofLimit", n, limit)
}

func windowText(t *i18n.Translator, d time.Duration) string {
	if d <= time.Hour {
		return t.T("svc.hour")
	}
	return t.T("svc.day")
}

func speedText(t *i18n.Translator, bytes int64) string { return sizeText(t, bytes) + "/s" }

func stateHint(s domain.DownloadState) bool {
	return s == domain.DownloadWaiting || s == domain.DownloadUnclear || s == domain.DownloadGone
}

func timeNow() time.Time { return time.Now() }

// releaseBadges are the properties the name of a release tells.
func releaseBadges(t *i18n.Translator, o acquisition.Offer) []string {
	var out []string
	r := o.Release
	for _, v := range []string{linesText(r.Tech.Lines()), codecText(r.Tech.Codec), rangeText(r.Tech.Range)} {
		if v != "" && v != "SDR" {
			out = append(out, v)
		}
	}
	languages := func(tracks []domain.Track) string {
		var codes []string
		for _, a := range tracks {
			if a.Language != "" && !slices.Contains(codes, strings.ToUpper(a.Language)) {
				codes = append(codes, strings.ToUpper(a.Language))
			}
		}
		return strings.Join(codes, ", ")
	}
	if heard := languages(r.Tech.Audio); heard != "" {
		out = append(out, heard)
	}
	if read := languages(r.Tech.Subtitles); read != "" {
		out = append(out, t.T("rel.subtitles", read))
	}
	return out
}

// fileScope is the part of a title a file contains.
func fileScope(f *domain.File) domain.Scope {
	if f.TitleKind != media.MediaSeries {
		return domain.Scope{}
	}
	s := domain.Scope{Season: f.Season}
	if len(f.Episodes) > 0 {
		s.Episode = f.Episodes[0]
	}
	return s
}
