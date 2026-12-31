package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/daknoblo/MediaManager/internal/crypto"
	"github.com/daknoblo/MediaManager/internal/maintenance"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
)

// stored is the persisted representation of the configuration. API keys are
// stored only in their encrypted form.
type stored struct {
	Sources       []storedSource `json:"sources"`
	SchemaVersion int            `json:"schemaVersion"`
	Locale        string         `json:"locale"`
	LogLevel      string         `json:"logLevel"`

	TMDB struct {
		APIKeyEnc string `json:"apiKeyEnc"`
		Language  string `json:"language"`
		Region    string `json:"region"`

		RegionConfirmed string `json:"regionConfirmed,omitempty"`
	} `json:"tmdb"`

	AI struct {
		Enabled   bool   `json:"enabled"`
		Endpoint  string `json:"endpoint"`
		APIKeyEnc string `json:"apiKeyEnc"`
		Model     string `json:"model"`

		SuggestionsModel      string `json:"suggestionsModel,omitempty"`
		Deployment            string `json:"deployment,omitempty"`
		SuggestionsDeployment string `json:"suggestionsDeployment,omitempty"`
		Backend               string `json:"backend,omitempty"`
		Generation            string `json:"generation,omitempty"`
	} `json:"ai"`

	Scan  ScanSettings  `json:"scan"`
	Cache CacheSettings `json:"cache"`

	Downloads struct {
		SABnzbd        storedService `json:"sabnzbd"`
		Prowlarr       storedService `json:"prowlarr"`
		Category       string        `json:"category"`
		ReservePercent int           `json:"reservePercent"`

		Survey SurveySettings `json:"survey"`
		Gaps   GapSettings    `json:"gaps"`
	} `json:"downloads"`
	Safety SafetySettings `json:"safety"`
}

type storedService struct {
	URL       string `json:"url"`
	APIKeyEnc string `json:"apiKeyEnc"`
}

type storedSource struct {
	ScanIntervalMinutes  *int      `json:"scanIntervalMinutes,omitempty"`
	CredentialGeneration string    `json:"credentialGeneration,omitempty"`
	KeyUnreadable        bool      `json:"keyUnreadable,omitempty"`
	ID                   string    `json:"id"`
	Type                 string    `json:"type"`
	Name                 string    `json:"name"`
	Enabled              bool      `json:"enabled"`
	Revision             int64     `json:"revision"`
	Libraries            []Library `json:"libraries,omitempty"`
	Jellyfin             struct {
		URL       string `json:"url"`
		UserID    string `json:"userId"`
		APIKeyEnc string `json:"apiKeyEnc"`
	} `json:"jellyfin,omitempty,omitzero"`
}

// KeyFileName is the name of the file inside the data directory that holds the
// automatically generated encryption key.
const KeyFileName = "master.key"

// Manager loads and persists the configuration and transparently handles
// encryption of API keys. It is safe for concurrent use.
type Manager struct {
	mu             sync.RWMutex
	db             *store.Store
	ownsDB         bool
	keyPath        string
	cipher         *crypto.Cipher
	keyCreated     bool
	keysUnreadable bool
	settings       Settings
	disk           stored
	gate           *maintenance.Gate
}

// DatabaseFileName is the SQLite database inside the data directory.
const DatabaseFileName = "mediamanager.db"

// Load opens the database in dataDir and reads the configuration from it.
// Close releases the database again.
func Load(dataDir string) (*Manager, error) {
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return nil, fmt.Errorf("config: create data dir: %w", err)
	}
	db, err := store.Open(filepath.Join(dataDir, DatabaseFileName))
	if err != nil {
		return nil, err
	}
	m, err := LoadStore(dataDir, db)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	m.ownsDB = true
	return m, nil
}

// LoadStore reads (or initialises) the configuration kept in db.
//
// The encryption key is read from dataDir/master.key and generated on first
// start. Losing that file makes previously stored API keys undecryptable; they
// are then reported via KeysUnreadable and must be entered again.
//
// The returned Manager always contains a usable Settings value, even on first
// run, in which case defaults are stored.
func LoadStore(dataDir string, db *store.Store) (*Manager, error) {
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return nil, fmt.Errorf("config: create data dir: %w", err)
	}
	m := &Manager{db: db, keyPath: filepath.Join(dataDir, KeyFileName), gate: maintenance.New()}

	cipher, created, err := crypto.LoadOrCreateKeyFile(m.keyPath)
	if err != nil {
		return nil, err
	}
	m.cipher = cipher
	m.keyCreated = created

	st, found, err := m.readStored()
	if err != nil {
		return nil, err
	}
	if !found {
		// First run: start from defaults.
		st = storedFromSettings(Defaults())
	}
	if st.SchemaVersion > SchemaVersion {
		return nil, fmt.Errorf("config: schema %d is newer than supported schema %d", st.SchemaVersion, SchemaVersion)
	}

	foundVirtual := false
	for i, src := range st.Sources {
		if src.ID == "virtual" {
			foundVirtual = true
			st.Sources[i] = storedSource{ID: "virtual", Type: "virtual", Name: media.VirtualName, Enabled: true}
		} else if src.ScanIntervalMinutes == nil {
			st.Sources[i].ScanIntervalMinutes = cloneInt(&st.Scan.IntervalMinutes)
		}
	}
	if !foundVirtual {
		st.Sources = append(st.Sources, storedSource{ID: "virtual", Type: "virtual", Name: media.VirtualName, Enabled: true})
	}
	m.settings, m.keysUnreadable = m.decryptStored(st)
	if err := validateSources(m.settings); err != nil {
		return nil, err
	}
	if err := m.initializeCredentialGenerations(&st); err != nil {
		return nil, err
	}
	m.disk = st

	if err := m.persist(st); err != nil {
		return nil, err
	}
	return m, nil
}

// Close releases the database when the manager opened it itself.
func (m *Manager) Close() error {
	if m.ownsDB {
		return m.db.Close()
	}
	return nil
}

// KeyCreated reports whether the encryption key was generated during Load.
func (m *Manager) KeyCreated() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.keyCreated
}

// KeysUnreadable reports whether stored API keys exist that cannot be decrypted
// with the current encryption key. They have to be entered again.
func (m *Manager) KeysUnreadable() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.keysUnreadable
}

// KeyPath returns the path of the encryption key file.
func (m *Manager) KeyPath() string { return m.keyPath }

// Path returns the path of the database holding the configuration.
func (m *Manager) Path() string { return m.db.Path() }

// Get returns a copy of the current settings with decrypted API keys.
func (m *Manager) Get() Settings {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.settings.Clone()
}

// Save validates and persists new settings, encrypting API keys at rest.
func (m *Manager) Save(s Settings) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.saveLocked(s)
}

func (m *Manager) saveLocked(s Settings, replacedCredentials ...string) error {
	s = s.Clone()
	normalizeSources(&s)
	s.Locale = NormalizeLocale(s.Locale)
	if err := validate(s); err != nil {
		return err
	}
	if err := validateSources(s); err != nil {
		return err
	}

	if old := m.settings.AI; s.AI.Endpoint != old.Endpoint || s.AI.Backend != old.Backend || s.AI.Generation == "" {
		generation, err := newCredentialGeneration()
		if err != nil {
			return err
		}
		s.AI.Generation = generation
	} else {
		s.AI.Generation = old.Generation
	}
	st := storedFromSettings(s)

	tEnc, err := m.cipher.Encrypt(s.TMDB.APIKey)
	if err != nil {
		return fmt.Errorf("config: encrypt tmdb key: %w", err)
	}
	aEnc, err := m.cipher.Encrypt(s.AI.APIKey)
	if err != nil {
		return fmt.Errorf("config: encrypt ai key: %w", err)
	}
	sEnc, err := m.cipher.Encrypt(s.Downloads.SABnzbd.APIKey)
	if err != nil {
		return fmt.Errorf("config: encrypt sabnzbd key: %w", err)
	}
	pEnc, err := m.cipher.Encrypt(s.Downloads.Prowlarr.APIKey)
	if err != nil {
		return fmt.Errorf("config: encrypt prowlarr key: %w", err)
	}
	st.Downloads.SABnzbd.APIKeyEnc, st.Downloads.Prowlarr.APIKeyEnc = sEnc, pEnc
	st.TMDB.APIKeyEnc = tEnc
	st.AI.APIKeyEnc = aEnc
	// A missing master key must never erase unreadable ciphertext on an
	// unrelated save. Keep it until a replacement key is explicitly supplied.
	preserve := func(plain, old string, enc *string) {
		if plain == "" && old != "" {
			if _, err := m.cipher.Decrypt(old); err != nil {
				*enc = old
			}
		}
	}
	preserve(s.TMDB.APIKey, m.disk.TMDB.APIKeyEnc, &st.TMDB.APIKeyEnc)
	preserve(s.AI.APIKey, m.disk.AI.APIKeyEnc, &st.AI.APIKeyEnc)
	if s.Downloads.SABnzbd.URL == m.disk.Downloads.SABnzbd.URL {
		preserve(s.Downloads.SABnzbd.APIKey, m.disk.Downloads.SABnzbd.APIKeyEnc, &st.Downloads.SABnzbd.APIKeyEnc)
	}
	if s.Downloads.Prowlarr.URL == m.disk.Downloads.Prowlarr.URL {
		preserve(s.Downloads.Prowlarr.APIKey, m.disk.Downloads.Prowlarr.APIKeyEnc, &st.Downloads.Prowlarr.APIKeyEnc)
	}
	for i, src := range s.Sources {
		if src.ID == "virtual" {
			continue
		}
		enc, err := m.cipher.Encrypt(src.Jellyfin.APIKey)
		if err != nil {
			return err
		}
		for _, old := range m.disk.Sources {
			if old.ID == src.ID && old.Jellyfin.URL == src.Jellyfin.URL {
				preserve(src.Jellyfin.APIKey, old.Jellyfin.APIKeyEnc, &enc)
			}
		}
		st.Sources[i].Jellyfin.APIKeyEnc = enc
		_, decryptErr := m.cipher.Decrypt(enc)
		unreadable := decryptErr != nil
		old, exists := m.settings.Source(src.ID)
		// Ignore submitted generations: even a stale full Settings save can
		// only retain the current token or mint a fresh, unrelated generation.
		generation := old.CredentialGeneration
		if !exists || generation == "" || old.Jellyfin.APIKey != src.Jellyfin.APIKey ||
			old.KeyUnreadable != unreadable || slices.Contains(replacedCredentials, src.ID) {
			generation, err = newCredentialGeneration()
			if err != nil {
				return err
			}
		}
		st.Sources[i].CredentialGeneration = generation
		st.Sources[i].KeyUnreadable = unreadable
	}

	if err := m.persist(st); err != nil {
		return err
	}
	m.disk = st
	m.settings, m.keysUnreadable = m.decryptStored(st)
	return nil
}

// ExportStored returns the persisted representation as JSON. API keys remain in
// their encrypted form and can only be decrypted by an instance that has the
// same key file. This never leaks plaintext secrets.
func (m *Manager) ExportStored() ([]byte, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	st := m.disk
	st.SchemaVersion = SchemaVersion
	return json.MarshalIndent(st, "", "  ")
}

// decryptStored converts the persisted representation into in-memory settings,
// decrypting API keys when possible. Decryption failures are tolerated and
// leave the corresponding key empty so the app can still start; the second
// return value then reports that unreadable ciphertext was found.
func (m *Manager) decryptStored(st stored) (Settings, bool) {
	s := Settings{
		Locale:   NormalizeLocale(st.Locale),
		LogLevel: NormalizeLogLevel(st.LogLevel),
		Scan:     st.Scan,
		Cache:    st.Cache,
	}
	s.TMDB.Language = st.TMDB.Language
	s.TMDB.Region = st.TMDB.Region
	s.TMDB.RegionConfirmed = st.TMDB.RegionConfirmed
	s.AI.Enabled = st.AI.Enabled
	s.AI.Endpoint = st.AI.Endpoint
	s.AI.Model, s.AI.SuggestionsModel = st.AI.Model, st.AI.SuggestionsModel
	s.AI.Deployment, s.AI.SuggestionsDeployment = st.AI.Deployment, st.AI.SuggestionsDeployment
	s.AI.Backend, s.AI.Generation = st.AI.Backend, st.AI.Generation

	unreadable := false
	decrypt := func(enc string) string {
		v, err := m.cipher.Decrypt(enc)
		if err != nil {
			unreadable = true
			return ""
		}
		return v
	}
	s.TMDB.APIKey = decrypt(st.TMDB.APIKeyEnc)
	s.AI.APIKey = decrypt(st.AI.APIKeyEnc)
	s.Downloads = DownloadSettings{
		SABnzbd:  ServiceSettings{URL: st.Downloads.SABnzbd.URL, APIKey: decrypt(st.Downloads.SABnzbd.APIKeyEnc)},
		Prowlarr: ServiceSettings{URL: st.Downloads.Prowlarr.URL, APIKey: decrypt(st.Downloads.Prowlarr.APIKeyEnc)},
		Category: st.Downloads.Category, ReservePercent: st.Downloads.ReservePercent, Survey: st.Downloads.Survey, Gaps: st.Downloads.Gaps,
	}
	s.Safety = st.Safety
	for _, src := range st.Sources {
		key, err := m.cipher.Decrypt(src.Jellyfin.APIKeyEnc)
		if err != nil {
			unreadable = true
		}
		s.Sources = append(s.Sources, Source{ID: src.ID, Type: src.Type, Name: src.Name, Enabled: src.Enabled, ScanIntervalMinutes: cloneInt(src.ScanIntervalMinutes), Revision: src.Revision, CredentialGeneration: src.CredentialGeneration, Libraries: append([]Library(nil), src.Libraries...), Jellyfin: JellyfinSettings{URL: src.Jellyfin.URL, UserID: src.Jellyfin.UserID, APIKey: key}, KeyUnreadable: err != nil})
	}

	// Backfill defaults for zero values that should not be empty.
	def := Defaults()
	if s.Locale == "" {
		s.Locale = def.Locale
	}
	if s.TMDB.Language == "" {
		s.TMDB.Language = def.TMDB.Language
	}
	if s.Scan.TMDBRateLimitRPS == 0 {
		s.Scan.TMDBRateLimitRPS = def.Scan.TMDBRateLimitRPS
	}
	// A fully zero cache config means it predates this setting; restore defaults
	// (including RefreshEnabled, whose false zero value is otherwise ambiguous).
	if s.Cache.RefreshIntervalMinutes == 0 && s.Cache.RefreshPercent == 0 {
		s.Cache = def.Cache
	} else {
		if s.Cache.RefreshIntervalMinutes == 0 {
			s.Cache.RefreshIntervalMinutes = def.Cache.RefreshIntervalMinutes
		}
		if s.Cache.RefreshPercent == 0 {
			s.Cache.RefreshPercent = def.Cache.RefreshPercent
		}
		// Cleanup config added later; a zero max-age means it was never set, so
		// backfill its defaults (including the CleanupEnabled bool).
		if s.Cache.CleanupMaxAgeDays == 0 {
			s.Cache.CleanupEnabled = def.Cache.CleanupEnabled
			s.Cache.CleanupMaxAgeDays = def.Cache.CleanupMaxAgeDays
		}
	}
	return s, unreadable
}

func storedFromSettings(s Settings) stored {
	var st stored
	st.SchemaVersion = SchemaVersion
	st.Locale = s.Locale
	st.LogLevel = s.LogLevel
	st.TMDB.Language = s.TMDB.Language
	st.TMDB.Region = s.TMDB.Region
	st.TMDB.RegionConfirmed = s.TMDB.RegionConfirmed
	st.AI.Enabled = s.AI.Enabled
	st.AI.Endpoint = s.AI.Endpoint
	st.AI.Model, st.AI.SuggestionsModel = s.AI.Model, s.AI.SuggestionsModel
	st.AI.Deployment, st.AI.SuggestionsDeployment = s.AI.Deployment, s.AI.SuggestionsDeployment
	st.AI.Backend, st.AI.Generation = s.AI.Backend, s.AI.Generation
	st.Scan = s.Scan
	st.Cache = s.Cache
	st.Downloads.SABnzbd.URL, st.Downloads.Prowlarr.URL = s.Downloads.SABnzbd.URL, s.Downloads.Prowlarr.URL
	st.Downloads.Category, st.Downloads.ReservePercent, st.Downloads.Survey, st.Downloads.Gaps = s.Downloads.Category, s.Downloads.ReservePercent, s.Downloads.Survey, s.Downloads.Gaps
	st.Safety = s.Safety
	for _, src := range s.Sources {
		ss := storedSource{ID: src.ID, Type: src.Type, Name: src.Name, Enabled: src.Enabled, ScanIntervalMinutes: cloneInt(src.ScanIntervalMinutes), Revision: src.Revision, CredentialGeneration: src.CredentialGeneration, Libraries: append([]Library(nil), src.Libraries...)}
		ss.Jellyfin.URL, ss.Jellyfin.UserID = src.Jellyfin.URL, src.Jellyfin.UserID
		st.Sources = append(st.Sources, ss)
	}
	return st
}
