// Package config defines the application settings, their on-disk JSON
// representation, and a thread-safe manager that transparently encrypts API
// keys at rest.
package config

import (
	"encoding/json"
	"log/slog"
	"os"
	"strings"
)

// SchemaVersion is the current on-disk config schema version. Bump it when the
// stored layout changes in a backwards-incompatible way.
//
// Version 2 dropped the Argon2id salt: the encryption key is no longer derived
// from a passphrase but generated once and stored in the data directory.
const SchemaVersion = 3

// DefaultCategory is the category of SABnzbd for jobs of MediaManager.
const DefaultCategory = "mediamanager"

// Supported UI locales.
const (
	LocaleEN = "en"
	LocaleDE = "de"
)

// Supported log levels (UI-selectable verbosity).
const (
	LogLevelInfo  = "info"
	LogLevelWarn  = "warn"
	LogLevelDebug = "debug"
)

// Library represents a Jellyfin library (collection folder) and whether it is
// included in scans.
type Library struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Type    string `json:"type"`    // e.g. "movies", "tvshows"
	Enabled bool   `json:"enabled"` // include in scans
}

// JellyfinSettings holds connection details for the Jellyfin server.
type JellyfinSettings struct {
	URL    string `json:"url"`
	APIKey string `json:"apiKey"` // plaintext in memory; encrypted on disk
	UserID string `json:"userId"`
}

// TMDBSettings holds connection details for The Movie Database.
type TMDBSettings struct {
	APIKey   string `json:"apiKey"` // plaintext in memory; encrypted on disk
	Language string `json:"language"`
	Region   string `json:"region"`
	// RegionConfirmed is the region somebody chose on purpose although it does
	// not fit the language of the interface.
	RegionConfirmed string `json:"regionConfirmed"`
}

// AISettings says which language model is used. Azure AI Foundry is configured in
// the environment; then only the deployments below apply, otherwise only the
// endpoint, its key and the models.
type AISettings struct {
	Enabled  bool   `json:"enabled"`
	Endpoint string `json:"endpoint"`
	APIKey   string `json:"apiKey"` // plaintext in memory; encrypted on disk
	Model    string `json:"model"`
	// SuggestionsModel replaces Model for suggestions. Empty means no exception.
	SuggestionsModel string `json:"suggestionsModel"`

	Deployment            string `json:"deployment"` // empty chooses automatically
	SuggestionsDeployment string `json:"suggestionsDeployment"`

	// Backend and Generation identify the service people agree to. The generation
	// changes with every change of the service, so that going back to an earlier one
	// does not bring back what somebody agreed to then.
	Backend    string `json:"backend,omitempty"`
	Generation string `json:"generation,omitempty"`
}

// ServiceSettings holds the connection to another service.
type ServiceSettings struct {
	URL    string `json:"url"`
	APIKey string `json:"apiKey"` // plaintext in memory; encrypted on disk
}

// Ready reports whether the connection is complete.
func (s ServiceSettings) Ready() bool { return s.URL != "" && s.APIKey != "" }

// DownloadSettings says where releases are searched and loaded.
type DownloadSettings struct {
	SABnzbd  ServiceSettings `json:"sabnzbd"`
	Prowlarr ServiceSettings `json:"prowlarr"`
	// Category is what SABnzbd files jobs of MediaManager under.
	Category string `json:"category"`
	// ReservePercent of the requests an indexer allows stays for people:
	// background searches stop before it.
	ReservePercent int `json:"reservePercent"`
	// Survey looks for smaller and better releases of what is there.
	Survey SurveySettings `json:"survey"`
	// Gaps looks for what is missing.
	Gaps GapSettings `json:"gaps"`
}

// GapSettings say how often it is looked for what is missing without anybody asking.
type GapSettings struct {
	Enabled bool `json:"enabled"`
	PerDay  int  `json:"perDay"` // movies and seasons, and so requests of each indexer
}

// MostGapSearches is the largest amount for a day that can be chosen.
const MostGapSearches = 200

// SurveySettings say how often it is looked for other releases without anybody asking.
type SurveySettings struct {
	Enabled bool `json:"enabled"`
	PerDay  int  `json:"perDay"` // movies and seasons, and so requests of each indexer
}

// MostSurveys is the largest amount for a day that can be chosen.
const MostSurveys = 500

// SafetySettings limit what has an effect outside MediaManager. They are only
// looked at in internal/fileops.
type SafetySettings struct {
	WhatIf          bool `json:"whatIf"`          // show what would happen, change nothing
	AgentsMayDelete bool `json:"agentsMayDelete"` // programs with the permission may delete
	// LoadInPreview lets SABnzbd be used while WhatIf is on: loading adds files and
	// changes none.
	LoadInPreview bool `json:"loadInPreview"`
}

// UnmarshalJSON treats what is missing like the safe value: whoever wrote it did not
// know about it.
func (s *SafetySettings) UnmarshalJSON(data []byte) error {
	type plain SafetySettings
	v := plain{WhatIf: true}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*s = SafetySettings(v)
	return nil
}

// Loosens reports whether v allows something that s does not.
func (s SafetySettings) Loosens(v SafetySettings) bool {
	return (s.WhatIf && !v.WhatIf) || (!s.AgentsMayDelete && v.AgentsMayDelete) || (!s.LoadInPreview && v.LoadInPreview)
}

// ScanSettings controls scan scheduling and TMDB request behaviour.
type ScanSettings struct {
	IntervalMinutes  int     `json:"intervalMinutes"`  // legacy default inherited by new sources
	RunOnStart       bool    `json:"runOnStart"`       // scan once at startup
	TMDBRateLimitRPS float64 `json:"tmdbRateLimitRps"` // requests per second
	IncludeSpecials  bool    `json:"includeSpecials"`  // include season 0 / specials
	EpisodeRatings   bool    `json:"episodeRatings"`   // collect per-episode ratings (one TMDB call per season)
}

// CacheSettings controls the background refresh of cached TMDB responses. The
// refresher periodically re-fetches the oldest slice of the cache so data stays
// current without re-loading everything on each scan, and a nightly cleanup
// prunes entries no longer used by any scan or suggestion.
type CacheSettings struct {
	RefreshEnabled         bool `json:"refreshEnabled"`         // run the background refresher
	RefreshIntervalMinutes int  `json:"refreshIntervalMinutes"` // minutes between refresh batches
	RefreshPercent         int  `json:"refreshPercent"`         // percent of cache refreshed per batch (1-100)
	CleanupEnabled         bool `json:"cleanupEnabled"`         // run the nightly orphan cleanup
	CleanupMaxAgeDays      int  `json:"cleanupMaxAgeDays"`      // remove entries unused for this many days
}

// Settings is the full in-memory configuration with decrypted API keys.
type Settings struct {
	Sources  []Source      `json:"sources"`
	Locale   string        `json:"locale"`
	LogLevel string        `json:"logLevel"`
	TMDB     TMDBSettings  `json:"tmdb"`
	AI       AISettings    `json:"ai"`
	Scan     ScanSettings  `json:"scan"`
	Cache    CacheSettings `json:"cache"`

	Downloads DownloadSettings `json:"downloads"`
	Safety    SafetySettings   `json:"safety"`
}

// Defaults returns a Settings value with sensible defaults.
func Defaults() Settings {
	return Settings{
		Sources:  []Source{VirtualSource()},
		Locale:   LocaleEN,
		LogLevel: LogLevelInfo,
		TMDB: TMDBSettings{
			Language: "en-US",
			Region:   "DE",
		},
		Scan: ScanSettings{
			IntervalMinutes:  60,
			RunOnStart:       true,
			TMDBRateLimitRPS: 5,
			IncludeSpecials:  false,
		},
		Cache: CacheSettings{
			RefreshEnabled:         true,
			RefreshIntervalMinutes: 15,
			RefreshPercent:         1,
			CleanupEnabled:         true,
			CleanupMaxAgeDays:      30,
		},
		Downloads: DownloadSettings{Category: DefaultCategory, ReservePercent: 10, Survey: SurveySettings{PerDay: 20}, Gaps: GapSettings{Enabled: true, PerDay: 20}},
		Safety:    SafetySettings{WhatIf: true, LoadInPreview: true},
	}
}

// Clone returns a deep copy of the settings.
func (s Settings) Clone() Settings {
	cp := s
	cp.Sources = append([]Source(nil), s.Sources...)
	for i := range cp.Sources {
		cp.Sources[i].Libraries = append([]Library(nil), s.Sources[i].Libraries...)
		cp.Sources[i].ScanIntervalMinutes = cloneInt(s.Sources[i].ScanIntervalMinutes)
	}
	return cp
}

// Redacted returns a copy of the settings with API keys blanked out, suitable
// for logging or non-sensitive display.
func (s Settings) Redacted() Settings {
	cp := s.Clone()
	cp.TMDB.APIKey = ""
	cp.AI.APIKey = ""
	cp.Downloads.SABnzbd.APIKey, cp.Downloads.Prowlarr.APIKey = "", ""
	for i := range cp.Sources {
		cp.Sources[i].Jellyfin.APIKey = ""
	}
	return cp
}

// NormalizeLocale returns a supported locale, defaulting to English.
func NormalizeLocale(loc string) string {
	switch strings.ToLower(strings.TrimSpace(loc)) {
	case LocaleDE:
		return LocaleDE
	default:
		return LocaleEN
	}
}

// NormalizeLogLevel returns a supported log level string, defaulting to "info".
func NormalizeLogLevel(level string) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case LogLevelWarn:
		return LogLevelWarn
	case LogLevelDebug:
		return LogLevelDebug
	default:
		return LogLevelInfo
	}
}

// ParseLogLevel maps a log level string to an slog.Level.
func ParseLogLevel(level string) slog.Level {
	switch NormalizeLogLevel(level) {
	case LogLevelWarn:
		return slog.LevelWarn
	case LogLevelDebug:
		return slog.LevelDebug
	default:
		return slog.LevelInfo
	}
}

// DataDir resolves the directory holding the database and the encryption key:
// MM_DATA_DIR is set to /appdata by the image; local development uses ./appdata.
func DataDir() string {
	if dir := strings.TrimSpace(os.Getenv("MM_DATA_DIR")); dir != "" {
		return dir
	}
	return "appdata"
}
