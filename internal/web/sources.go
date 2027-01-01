package web

import (
	"net/url"
	"strconv"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/i18n"
	"github.com/daknoblo/MediaManager/internal/media"
)

func emptyGaps(t *i18n.Translator, unconfirmed bool) string {
	if unconfirmed {
		return t.T("sources.incomplete")
	}
	return t.T("stats.noGaps")
}

type SourcesData struct {
	AddDraft           config.Source
	EditDraftID        string
	Layout             Layout
	Sources            []config.Source
	Message            string
	Failed             bool
	OpenID             string
	AddOpen            bool
	DefaultScanMinutes int
	IntervalDraft      string
	HasIntervalDraft   bool
	NextRuns           map[string]string
}

func (d SourcesData) OrderedSources() []config.Source {
	out := make([]config.Source, 0, len(d.Sources))
	for _, src := range d.Sources {
		if src.Type == media.Virtual {
			out = append(out, src)
		}
	}
	for _, src := range d.Sources {
		if src.Type != media.Virtual {
			out = append(out, src)
		}
	}
	return out
}

func SourceSettingsURL(id string) string {
	return SettingsURL("media") + "&source=" + url.QueryEscape(id)
}

func SourceProviderName(kind string) string {
	switch kind {
	case media.Jellyfin:
		return "Jellyfin"
	case "emby":
		return "Emby"
	case "plex":
		return "Plex"
	default:
		return kind
	}
}

func SourceProviderTone(kind string) string {
	switch kind {
	case media.Jellyfin:
		return "provider-jellyfin"
	case "emby":
		return "provider-emby"
	case "plex":
		return "provider-plex"
	default:
		return ""
	}
}

func SourceScanSummary(t *i18n.Translator, src config.Source, defaultMinutes int) string {
	if !src.Enabled {
		return t.T("sources.disabled")
	}
	if minutes := src.ScanInterval(defaultMinutes); minutes > 0 {
		return t.T("sources.scanEvery", minutes)
	}
	return t.T("sources.manualScan")
}

func SelectedLibraryCount(src config.Source) int {
	count := 0
	for _, library := range src.Libraries {
		if library.Enabled {
			count++
		}

	}
	return count
}

func (d SourcesData) IntervalValue(src config.Source) string {
	if d.HasIntervalDraft && (d.EditDraftID == src.ID || (d.AddOpen && src.ID == d.AddDraft.ID)) {
		return d.IntervalDraft
	}
	return strconv.Itoa(src.ScanInterval(d.DefaultScanMinutes))
}

type CollectionData struct {
	Revision   int64
	Layout     Layout
	Entries    []media.VirtualEntry
	Results    []media.VirtualEntry
	Query      string
	Kind       string
	Message    string
	Searched   bool
	Configured bool
	Updating   bool
	Ownership  map[string]string
	Hidden     map[string]bool // titles that do not count as gaps
	Taken      string          // how many titles a file has brought
	Failed     string          // code of what was wrong with a file
}
