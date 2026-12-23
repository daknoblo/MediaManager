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
	secretTMDB     = "secret.tmdb"
	secretAI       = "secret.ai"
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
			Deployment: st.AI.Deployment, SuggestionsDeployment: st.AI.SuggestionsDeployment},
		keyScan:    st.Scan,
		keyCache:   st.Cache,
		keySources: sources,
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
