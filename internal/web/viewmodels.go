package web

import (
	"github.com/daknoblo/MediaManager/internal/acquisition"
	"strings"

	"github.com/daknoblo/MediaManager/internal/ai"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/i18n"
	"github.com/daknoblo/MediaManager/internal/logbuf"
	"github.com/daknoblo/MediaManager/internal/planning/suggest"
)

// Nav identifiers for highlighting the active page.
const (
	NavStart      = "start"
	NavWatchlist  = "watchlist"
	NavCalendar   = "calendar"
	NavDiscover   = "discover"
	NavProviders  = "providers"
	NavHistory    = "history"
	NavCheck      = "check"
	NavWishes     = "wishes"
	NavTitles     = "titles"
	NavCollection = "collection"
	NavFiles      = "files"
	NavVersions   = "versions"
	NavProgress   = "progress"
	NavDownloads  = "downloads"
	NavReleases   = "releases"

	NavImprovements = "improvements"
	NavIntake       = "intake"
	NavChanges      = "changes"
	NavCompare      = "compare"
	NavAudit        = "audit"
	NavDashboard    = "dashboard"
	NavStats        = "stats"
	NavCleanup      = "cleanup"
	NavSuggestions  = "suggestions"
	NavLogs         = "logs"
	NavSettings     = "settings"
	NavAbout        = "about"
	NavUsers        = "users"
	NavProfile      = "profile"
)

// LangOption is a selectable interface language.
type LangOption struct {
	Code   string
	Label  string
	Active bool
}

// Layout carries data shared by every page (header, navigation, footer).
type Layout struct {
	SetupNotices   []SetupNotice
	Region         *RegionHint
	Ring           Ring // for people who may view the library
	T              *i18n.Translator
	Active         string
	Version        string
	AssetVersion   string
	Repo           string
	KeysUnreadable bool
	Languages      []LangOption
	Query          string // what the page shows results for
}

type SetupNotice struct {
	CategoryKey        string
	MessageKey         string
	ActionKey          string
	URL                string
	VirtualAlternative bool
}

// StatusView is the display model for the scan status card.
type StatusView struct {
	SetupRequired    bool
	State            string
	StateLabel       string
	Running          bool
	LastScan         string
	NextScan         string
	Duration         string
	CurrentItem      string
	ItemsScanned     int
	LibrariesScanned int
	MissingTotal     int
	ItemsTotal       int    // while a scan compares titles
	Remaining        string // estimated time of the scan
	Slow             bool   // the scan waits for the configured request rate
	LastError        string
	Libraries        []LibraryStatusView
}

// LibraryStatusView is a per-library row in the scan status card.
type LibraryStatusView struct {
	Name    string
	Color   []string
	Scanned int
	Total   int
	Missing int
}

// LogEntryView is a display model for a single log line.
type LogEntryView struct {
	Time    string
	Level   string
	Message string
}

// DashboardData is the full model for the dashboard page.
type DashboardData struct {
	Layout    Layout
	Status    StatusView
	Findings  []FindingRow
	Libraries []LibraryFilter
	Logs      []LogEntryView
	Sort      string
	Dir       string
	DataState string
	Hidden    int // gaps that do not count
	Search    *acquisition.GapState
	Feedback  Feedback
}

// LibraryFilter is a selectable library for the dashboard findings filter.
type LibraryFilter struct {
	ID   string
	Name string
}

// Connection check states.
const (
	ConnOK         = "ok"
	ConnError      = "error"
	ConnIncomplete = "incomplete" // fields still missing
	ConnNeedsKey   = "needs-key"  // address changed, key not re-entered
	ConnIdle       = "idle"       // nothing to check (feature disabled)
)

// Save indicator states.
const (
	SaveOK       = "ok"
	SaveFailed   = "failed"
	SaveNeedsKey = "needs-key"
)

// ConnCheck is the result of testing a connection (Jellyfin, TMDB or AI).
type ConnCheck struct {
	Checked bool
	OK      bool
	State   string
	Message string
}

// SettingsFeedback is what a save sends back: the connection chips of the
// sections that were touched, plus the state of the save indicator.
type SettingsFeedback struct {
	Checks      map[string]ConnCheck
	Pending     []string
	SaveState   string
	SaveMessage string
	Metadata    bool
	HasTMDBKey  bool
}

// SettingsData is the full model for the settings page.
type SettingsData struct {
	Tab          string
	MetadataOpen bool
	Sources      SourcesData
	DataDir      string
	DBSize       string
	Layout       Layout
	Settings     config.Settings
	HasTMDBKey   bool
	HasAIKey     bool
	AI           ai.View // Azure AI Foundry, if the environment selects it
	CacheEntries int
	Message      string
	IsError      bool
	Checks       map[string]ConnCheck
}

// Check returns the connection result of a section, if one was produced.
func (d SettingsData) Check(section string) ConnCheck { return d.Checks[section] }

// AboutData is the model for the about page.
type AboutData struct {
	Layout     Layout
	Version    string
	VersionURL string // release page, empty for untagged builds
	Ref        string // the release tag, or the short commit for untagged builds
	RefURL     string
	RefIsTag   bool
	DBSize     string
	GoVersion  string
	Repo       string
}

// SuggestionsData is the model for the suggestions page.
type SuggestionsData struct {
	Layout     Layout
	Running    bool
	Configured bool
	Result     *suggest.Result
	ForYou     ForYouData
}

// LogPageData is the model for the dedicated activity-log page.
type LogPageData struct {
	LogCapacity int
	Level       string
	Layout      Layout
	Logs        []LogEntryView
	Activities  []ActivityView
	Diagnostics DiagnosticsData
	Tasks       []domain.Task
}

// LangChoice is a selectable metadata language for TMDB.
type LangChoice struct {
	Code  string
	Label string
}

// metadataLanguages is the curated list of common TMDB metadata languages.
var metadataLanguages = []LangChoice{
	{"en-US", "English (US)"},
	{"en-GB", "English (UK)"},
	{"de-DE", "Deutsch"},
	{"fr-FR", "Fran\u00e7ais"},
	{"es-ES", "Espa\u00f1ol"},
	{"it-IT", "Italiano"},
	{"nl-NL", "Nederlands"},
	{"pt-PT", "Portugu\u00eas"},
	{"pt-BR", "Portugu\u00eas (Brasil)"},
	{"ru-RU", "\u0420\u0443\u0441\u0441\u043a\u0438\u0439"},
	{"ja-JP", "\u65e5\u672c\u8a9e"},
	{"ko-KR", "\ud55c\uad6d\uc5b4"},
	{"zh-CN", "\u4e2d\u6587 (\u7b80\u4f53)"},
	{"pl-PL", "Polski"},
	{"sv-SE", "Svenska"},
	{"da-DK", "Dansk"},
	{"fi-FI", "Suomi"},
	{"nb-NO", "Norsk"},
	{"cs-CZ", "\u010ce\u0161tina"},
	{"hu-HU", "Magyar"},
	{"tr-TR", "T\u00fcrk\u00e7e"},
}

// MetadataLanguages returns the curated language list, ensuring the current
// value is present (added at the top if it is not already in the list).
func MetadataLanguages(current string) []LangChoice {
	current = strings.TrimSpace(current)
	if current == "" {
		return metadataLanguages
	}
	for _, lc := range metadataLanguages {
		if lc.Code == current {
			return metadataLanguages
		}
	}
	return append([]LangChoice{{Code: current, Label: current}}, metadataLanguages...)
}

// regionChoices is the curated list of common TMDB regions (ISO 3166-1).
var regionChoices = []LangChoice{
	{"US", "United States"},
	{"GB", "United Kingdom"},
	{"DE", "Germany"},
	{"AT", "Austria"},
	{"CH", "Switzerland"},
	{"FR", "France"},
	{"ES", "Spain"},
	{"IT", "Italy"},
	{"NL", "Netherlands"},
	{"BE", "Belgium"},
	{"PT", "Portugal"},
	{"BR", "Brazil"},
	{"RU", "Russia"},
	{"JP", "Japan"},
	{"KR", "South Korea"},
	{"CN", "China"},
	{"PL", "Poland"},
	{"SE", "Sweden"},
	{"DK", "Denmark"},
	{"FI", "Finland"},
	{"NO", "Norway"},
	{"CZ", "Czechia"},
	{"HU", "Hungary"},
	{"TR", "Turkey"},
	{"CA", "Canada"},
	{"AU", "Australia"},
	{"IE", "Ireland"},
	{"NZ", "New Zealand"},
	{"MX", "Mexico"},
}

// Regions returns the curated region list with a leading "none" option,
// ensuring the current value is present.
func Regions(current string) []LangChoice {
	current = strings.TrimSpace(current)
	out := []LangChoice{{Code: "", Label: "\u2014"}}
	found := current == ""
	for _, r := range regionChoices {
		if r.Code == current {
			found = true
		}
	}
	if !found {
		out = append(out, LangChoice{Code: current, Label: current})
	}
	return append(out, regionChoices...)
}

// BuildLogViews converts buffered log entries (newest first) into view models.
func BuildLogViews(entries []logbuf.Entry, levels ...string) []LogEntryView {
	level := ""
	if len(levels) > 0 {
		level = levels[0]
	}
	out := make([]LogEntryView, 0, len(entries))
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		if level != "" && e.Level != level {
			continue
		}
		out = append(out, LogEntryView{
			Time:    FormatTimeValue(e.Time),
			Level:   e.Level,
			Message: e.Message,
		})
	}
	return out
}

// LanguageOptions builds the interface-language choices used in settings.
func LanguageOptions(active string) []LangOption {
	labels := map[string]string{
		config.LocaleEN: "English",
		config.LocaleDE: "Deutsch",
	}
	codes := []string{config.LocaleEN, config.LocaleDE}
	out := make([]LangOption, 0, len(codes))
	for _, c := range codes {
		out = append(out, LangOption{Code: c, Label: labels[c], Active: c == active})
	}
	return out
}
