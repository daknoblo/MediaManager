package library

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/connectors/tmdb"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/source"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/tmdbcache"
)

var (
	// ErrForbidden reports an actor without the permission for an operation.
	ErrForbidden = errors.New("permission denied")
	// ErrLookup reports that TMDB could not confirm a title.
	ErrLookup = errors.New("title lookup failed")
)

// Service reads the inventory and changes the shared virtual collection.
type Service struct {
	cfg   *config.Manager
	store *store.Store
	log   *slog.Logger
}

// New builds the service.
func New(cfg *config.Manager, st *store.Store, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{cfg: cfg, store: st, log: log}
}

func (s *Service) tmdb() *tmdb.Client {
	cfg := s.cfg.Get()
	return tmdb.New(cfg.TMDB.APIKey, cfg.TMDB.Language, cfg.TMDB.Region, cfg.Scan.TMDBRateLimitRPS).WithCache(tmdbcache.New(s.store))
}

// LatestRun returns the most recent comparison regardless of its status.
func (s *Service) LatestRun(ctx context.Context) (*media.ScanRun, error) {
	return s.store.LatestRun(ctx)
}

// Catalog returns the current combined inventory.
func (s *Service) Catalog(ctx context.Context) (media.Catalog, error) {
	return source.Catalog(ctx, s.store, s.cfg.Get(), false, nil)
}

// Presentation returns the inventory and the published comparison that links
// and badges of a page are derived from.
func (s *Service) Presentation(ctx context.Context) (media.Catalog, *media.ScanRun, error) {
	catalog, err := s.Catalog(ctx)
	if err != nil {
		return catalog, nil, fmt.Errorf("catalog: %w", err)
	}
	run, err := s.store.LatestSuccessfulRun(ctx)
	if err != nil {
		return catalog, nil, fmt.Errorf("latest comparison: %w", err)
	}
	return catalog, run, nil
}

// History returns daily totals for up to limit days, oldest first.
func (s *Service) History(ctx context.Context, limit int) ([]media.RunTotals, error) {
	return s.store.SuccessfulRunTotals(ctx, limit)
}

// Tracked returns the shared virtual collection and its revision.
func (s *Service) Tracked(ctx context.Context) ([]media.VirtualEntry, int64, error) {
	return s.store.VirtualEntries(ctx)
}

// Track adds a title to the shared virtual collection after TMDB confirmed it.
func (s *Service) Track(ctx context.Context, actor domain.Actor, kind string, id int64) (media.VirtualEntry, error) {
	entry := media.VirtualEntry{Type: kind, TMDBID: id}
	if !actor.Can(domain.Download) {
		return entry, ErrForbidden
	}
	td := s.tmdb()
	var found int64
	var err error
	if kind == media.Movie {
		var m tmdb.Movie
		m, err = td.Movie(ctx, id)
		found, entry.Title, entry.Year, entry.Poster = m.ID, m.Title, yearNumber(m.ReleaseDate), m.PosterPath
	} else {
		var tv tmdb.TVShow
		tv, err = td.TV(ctx, id)
		found, entry.Title, entry.Year, entry.Poster = tv.ID, tv.Name, yearNumber(tv.FirstAirDate), tv.PosterPath
	}
	if err != nil {
		return entry, errors.Join(ErrLookup, err)
	}
	if found != id {
		return entry, ErrLookup
	}
	return entry, s.store.MutateVirtual(ctx, entry, false)
}

// Untrack removes a title from the shared virtual collection.
func (s *Service) Untrack(ctx context.Context, actor domain.Actor, kind string, id int64) error {
	if !actor.Can(domain.Download) {
		return ErrForbidden
	}
	return s.store.MutateVirtual(ctx, media.VirtualEntry{Type: kind, TMDBID: id}, true)
}

// Search looks up titles that can be added to the virtual collection.
func (s *Service) Search(ctx context.Context, actor domain.Actor, kind, query string) ([]media.VirtualEntry, error) {
	if !actor.Can(domain.Download) {
		return nil, ErrForbidden
	}
	results, err := s.tmdb().SearchTitles(ctx, kind, query)
	if err != nil {
		return nil, errors.Join(ErrLookup, err)
	}
	out := make([]media.VirtualEntry, 0, len(results))
	for _, item := range results {
		out = append(out, media.VirtualEntry{Type: kind, TMDBID: item.ID, Title: item.DisplayTitle(), Year: yearNumber(item.Year()), Poster: item.PosterPath})
	}
	return out, nil
}

// Ownership evaluates how completely the tracked titles are owned.
func (s *Service) Ownership(entries []media.VirtualEntry, run, latest *media.ScanRun, updating bool) map[string]string {
	return collectionOwnership(entries, run, latest, s.cfg.Get().Scan.IncludeSpecials, updating, time.Now())
}

func yearNumber(s string) int {
	if len(s) >= 4 {
		n, _ := strconv.Atoi(s[:4])
		return n
	}
	return 0
}

// Export builds the downloadable state of inventory and comparison.
func (s *Service) Export(ctx context.Context) (media.SyncState, error) {
	state, err := s.store.ExportSyncState(ctx)
	if err != nil {
		return state, err
	}
	catalog, err := s.Catalog(ctx)
	if err != nil {
		return state, err
	}
	state.Catalog = &catalog
	if state.Run, err = s.CurrentRun(ctx); err != nil || state.Run == nil {
		return state, err
	}
	state.Findings, err = s.Findings(ctx, state.Run)
	return state, err
}

// CachedResponses counts the locally stored TMDB responses.
func (s *Service) CachedResponses(ctx context.Context) (int, error) {
	return s.store.TMDBCacheCount(ctx)
}

// CheckTMDB verifies the TMDB credentials in settings.
func (s *Service) CheckTMDB(ctx context.Context, settings config.Settings) error {
	return tmdb.New(settings.TMDB.APIKey, settings.TMDB.Language, settings.TMDB.Region, settings.Scan.TMDBRateLimitRPS).Ping(ctx)
}

// CheckSource verifies the connection to a media server.
func (s *Service) CheckSource(ctx context.Context, src config.Source) error {
	adapter, err := source.New(src)
	if err != nil {
		return err
	}
	return adapter.(source.Tester).Test(ctx)
}

// SourceLibraries lists the libraries a media server offers.
func (s *Service) SourceLibraries(ctx context.Context, src config.Source) ([]media.Library, error) {
	adapter, err := source.New(src)
	if err != nil {
		return nil, err
	}
	return adapter.Libraries(ctx)
}

// Reduced readings that decide whether diagnostics have to be rebuilt.
type (
	DiagnosticBasis  = store.DiagnosticBasis
	DiagnosticRun    = store.DiagnosticRun
	DiagnosticSource = store.DiagnosticSource
)

// DiagnosticBasis returns what the diagnostics depend on.
func (s *Service) DiagnosticBasis(ctx context.Context) (DiagnosticBasis, error) {
	return s.store.DiagnosticBasis(ctx)
}

// DiagnosticRunMetadata returns the metadata of one comparison.
func (s *Service) DiagnosticRunMetadata(ctx context.Context, id int64) (media.RunMetadata, error) {
	return s.store.DiagnosticRunMetadata(ctx, id)
}

// DiagnosticSourceWarnings returns the warnings of a saved inventory.
func (s *Service) DiagnosticSourceWarnings(ctx context.Context, id, fingerprint string) ([]string, error) {
	return s.store.DiagnosticSourceWarnings(ctx, id, fingerprint)
}
