package config

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/daknoblo/MediaManager/internal/store"
)

// Settings are stored as one row per section; secrets get their own rows so
// only ciphertext is ever marked as encrypted.
const (
	keyGeneral     = "general"
	keyTMDB        = "tmdb"
	keyAI          = "ai"
	keyScan        = "scan"
	keyCache       = "cache"
	keySources     = "sources"
	keyDownloads   = "downloads"
	keySafety      = "safety"
	secretTMDB     = "secret.tmdb"
	secretAI       = "secret.ai"
	secretSABnzbd  = "secret.sabnzbd"
	secretProwlarr = "secret.prowlarr"
	secretSourceID = "secret.source."
)

type generalRow struct {
	SchemaVersion int    `json:"schemaVersion"`
	Locale        string `json:"locale"`
	LogLevel      string `json:"logLevel"`
}

type tmdbRow struct {
	Language        string `json:"language"`
	Region          string `json:"region"`
	RegionConfirmed string `json:"regionConfirmed,omitempty"`
}

type aiRow struct {
	Enabled  bool   `json:"enabled"`
	Endpoint string `json:"endpoint"`
	Model    string `json:"model"`

	SuggestionsModel      string `json:"suggestionsModel,omitempty"`
	Deployment            string `json:"deployment,omitempty"`
	SuggestionsDeployment string `json:"suggestionsDeployment,omitempty"`
	Backend               string `json:"backend,omitempty"`
	Generation            string `json:"generation,omitempty"`
}

type downloadsRow struct {
	SABnzbd        string `json:"sabnzbd"`
	Prowlarr       string `json:"prowlarr"`
	Category       string `json:"category"`
	ReservePercent int    `json:"reservePercent"`

	Survey SurveySettings `json:"survey"`
	Gaps   GapSettings    `json:"gaps"`
}

func encodeRows(st stored) (map[string]store.Setting, error) {
	rows := map[string]store.Setting{}
	sources := append([]storedSource(nil), st.Sources...)
	for i := range sources {
		if enc := sources[i].Jellyfin.APIKeyEnc; enc != "" {
			rows[secretSourceID+sources[i].ID] = store.Setting{Value: enc, Encrypted: true}
		}
		sources[i].Jellyfin.APIKeyEnc = ""
	}
	for key, value := range map[string]any{
		keyGeneral: generalRow{SchemaVersion: st.SchemaVersion, Locale: st.Locale, LogLevel: st.LogLevel},
		keyTMDB:    tmdbRow{Language: st.TMDB.Language, Region: st.TMDB.Region, RegionConfirmed: st.TMDB.RegionConfirmed},
		keyAI: aiRow{Enabled: st.AI.Enabled, Endpoint: st.AI.Endpoint, Model: st.AI.Model, SuggestionsModel: st.AI.SuggestionsModel,
			Deployment: st.AI.Deployment, SuggestionsDeployment: st.AI.SuggestionsDeployment, Backend: st.AI.Backend, Generation: st.AI.Generation},
		keyScan:    st.Scan,
		keyCache:   st.Cache,
		keySources: sources,
		keyDownloads: downloadsRow{SABnzbd: st.Downloads.SABnzbd.URL, Prowlarr: st.Downloads.Prowlarr.URL, Category: st.Downloads.Category,
			ReservePercent: st.Downloads.ReservePercent, Survey: st.Downloads.Survey, Gaps: st.Downloads.Gaps},
		keySafety: st.Safety,
	} {
		data, err := json.Marshal(value)
		if err != nil {
			return nil, fmt.Errorf("config: encode %s: %w", key, err)
		}
		rows[key] = store.Setting{Value: string(data)}
	}
	if st.TMDB.APIKeyEnc != "" {
		rows[secretTMDB] = store.Setting{Value: st.TMDB.APIKeyEnc, Encrypted: true}
	}
	if st.AI.APIKeyEnc != "" {
		rows[secretAI] = store.Setting{Value: st.AI.APIKeyEnc, Encrypted: true}
	}
	if st.Downloads.SABnzbd.APIKeyEnc != "" {
		rows[secretSABnzbd] = store.Setting{Value: st.Downloads.SABnzbd.APIKeyEnc, Encrypted: true}
	}
	if st.Downloads.Prowlarr.APIKeyEnc != "" {
		rows[secretProwlarr] = store.Setting{Value: st.Downloads.Prowlarr.APIKeyEnc, Encrypted: true}
	}
	return rows, nil
}

// decodeRows returns ok=false for a database without stored settings.
func decodeRows(rows map[string]store.Setting) (st stored, ok bool, err error) {
	if len(rows) == 0 {
		return st, false, nil
	}
	var general generalRow
	var tmdb tmdbRow
	var ai aiRow
	for key, target := range map[string]any{
		keyGeneral: &general, keyTMDB: &tmdb, keyAI: &ai,
		keyScan: &st.Scan, keyCache: &st.Cache, keySources: &st.Sources,
	} {
		row, found := rows[key]
		if !found {
			return st, false, fmt.Errorf("config: stored settings lack %q", key)
		}
		if err := json.Unmarshal([]byte(row.Value), target); err != nil {
			return st, false, fmt.Errorf("config: parse setting %q: %w", key, err)
		}
	}
	st.SchemaVersion, st.Locale, st.LogLevel = general.SchemaVersion, general.Locale, general.LogLevel
	st.TMDB.Language, st.TMDB.Region, st.TMDB.RegionConfirmed = tmdb.Language, tmdb.Region, tmdb.RegionConfirmed
	st.AI.Enabled, st.AI.Endpoint, st.AI.Model, st.AI.SuggestionsModel = ai.Enabled, ai.Endpoint, ai.Model, ai.SuggestionsModel
	st.AI.Deployment, st.AI.SuggestionsDeployment = ai.Deployment, ai.SuggestionsDeployment
	st.AI.Backend, st.AI.Generation = ai.Backend, ai.Generation
	// Earlier versions did not have these. What is there but cannot be read stops the
	// start, so that nobody loses the limits they set.
	defaults := Defaults()
	st.Safety = defaults.Safety
	downloads := downloadsRow{Category: defaults.Downloads.Category, ReservePercent: defaults.Downloads.ReservePercent, Survey: defaults.Downloads.Survey, Gaps: defaults.Downloads.Gaps}
	for key, target := range map[string]any{keyDownloads: &downloads, keySafety: &st.Safety} {
		if row, found := rows[key]; found {
			if err := json.Unmarshal([]byte(row.Value), target); err != nil {
				return st, false, fmt.Errorf("config: parse setting %q: %w", key, err)
			}
		}
	}
	st.Downloads.SABnzbd.URL, st.Downloads.Prowlarr.URL = downloads.SABnzbd, downloads.Prowlarr
	st.Downloads.Category, st.Downloads.ReservePercent, st.Downloads.Survey, st.Downloads.Gaps = downloads.Category, downloads.ReservePercent, downloads.Survey, downloads.Gaps
	st.Downloads.SABnzbd.APIKeyEnc, st.Downloads.Prowlarr.APIKeyEnc = rows[secretSABnzbd].Value, rows[secretProwlarr].Value
	st.TMDB.APIKeyEnc = rows[secretTMDB].Value
	st.AI.APIKeyEnc = rows[secretAI].Value
	for key, row := range rows {
		if id, found := strings.CutPrefix(key, secretSourceID); found {
			for i := range st.Sources {
				if st.Sources[i].ID == id {
					st.Sources[i].Jellyfin.APIKeyEnc = row.Value
				}
			}
		}
	}
	return st, true, nil
}

func (m *Manager) readStored() (stored, bool, error) {
	rows, err := m.db.Settings(context.Background())
	if err != nil {
		return stored{}, false, fmt.Errorf("config: %w", err)
	}
	return decodeRows(rows)
}

func (m *Manager) persist(st stored) error {
	st.SchemaVersion = SchemaVersion
	rows, err := encodeRows(st)
	if err != nil {
		return err
	}
	if err := m.db.ReplaceSettings(context.Background(), rows); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	return nil
}
