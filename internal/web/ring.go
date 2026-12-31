package web

import (
	"strconv"
	"strings"

	"github.com/daknoblo/MediaManager/internal/activity"
	"github.com/daknoblo/MediaManager/internal/i18n"
)

// Kinds of work in the background, in the order in which the ring prefers them: first what
// changes files or somebody waits for, then what goes on by itself.
const (
	WorkSort      = "sort"
	WorkDelete    = "delete"
	WorkFolders   = "folders"
	WorkDownloads = "downloads"
	WorkSearch    = "search"
	WorkMine      = "mine" // history and suggestions of the viewer
	WorkScan      = "scan"
	WorkSources   = "sources"
	WorkSurvey    = "survey"
	WorkIdeas     = "suggestions"
	WorkCache     = "cache"
	WorkProviders = "providers"
	WorkServers   = "servers"
	WorkAI        = "ai"
	WorkCleanup   = "cleanup"
)

// Works is the complete list.
var Works = []string{WorkSort, WorkDelete, WorkFolders, WorkDownloads, WorkSearch, WorkMine, WorkScan, WorkSources, WorkSurvey, WorkIdeas, WorkCache, WorkProviders, WorkServers, WorkAI, WorkCleanup}

// Work is something that runs in the background. It has no name of a title or folder: the
// ring is on every page, and not everybody may know all of them.
type Work struct {
	Kind    string
	Percent int // -1 if nobody knows how much there is to do
}

// Ring is the small circle in the header: what is going on, and whether something is wrong.
type Ring struct {
	Severity activity.Severity
	Works    []Work // in the order of the list above
}

// shown is the work the ring stands for: the first one whose extent is known, or else the
// first one.
func (r Ring) shown() *Work {
	for i := range r.Works {
		if r.Works[i].Percent >= 0 {
			return &r.Works[i]
		}
	}
	if len(r.Works) > 0 {
		return &r.Works[0]
	}
	return nil
}

// text says everything for the tooltip and for screen readers.
func (r Ring) text(t *i18n.Translator) string {
	var parts []string
	if r.Severity != "" {
		parts = append(parts, t.T(HealthKey(r.Severity)))
	}
	for _, w := range r.Works {
		text := t.T("ring.work." + w.Kind)
		if w.Percent >= 0 {
			text += " " + strconv.Itoa(w.Percent) + " %"
		}
		parts = append(parts, text)
	}
	if len(r.Works) == 0 {
		parts = append(parts, t.T("ring.idle"))
	}
	return strings.Join(parts, " · ")
}

func (r Ring) path() string {
	if r.Severity != "" {
		return "/logs#diagnostics"
	}
	return "/logs"
}

func (r Ring) color() string {
	switch {
	case r.Severity == activity.Error:
		return "text-rose-400 hover:text-rose-300"
	case r.Severity != "":
		return "text-amber-400 hover:text-amber-300"
	case len(r.Works) > 0:
		return "text-indigo-300 hover:text-indigo-200"
	default:
		return "text-slate-500 hover:text-slate-300"
	}
}
