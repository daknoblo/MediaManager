// Package titles keeps the title model: movies, series, seasons and episodes
// with metadata from TMDB. Everything that talks about a title reads it here;
// TMDB is only asked when something is missing or outdated.
package titles

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/connectors/tmdb"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/tmdbcache"
)

// How long metadata stays fresh. Offers change more often than anything else
// and come with the title, so they set the pace for finished titles.
const (
	runningTTL        = 24 * time.Hour      // running series, unreleased movies
	settledTTL        = 7 * 24 * time.Hour  // everything else, because of the offers
	finishedSeasonTTL = 30 * 24 * time.Hour // seasons that no longer change
	recentMovie       = 60 * 24 * time.Hour // digital dates appear after the cinema release
)

var (
	// ErrNotFound reports a title TMDB does not know.
	ErrNotFound = tmdb.ErrNotFound
	// ErrRateLimited reports that TMDB asked for a longer pause.
	ErrRateLimited = tmdb.ErrRateLimited
	// ErrNotConfigured reports a missing TMDB key.
	ErrNotConfigured = errors.New("TMDB is not configured")
)

// ClientFor returns a TMDB client that answers in another language and keeps
// nothing.
func ClientFor(settings config.Settings, language string) *tmdb.Client {
	return tmdb.New(settings.TMDB.APIKey, language, settings.TMDB.Region, settings.Scan.TMDBRateLimitRPS)
}

// API is the part of the TMDB client the title model needs.
type API interface {
	Movie(ctx context.Context, id int64) (tmdb.Movie, error)
	TV(ctx context.Context, id int64) (tmdb.TVShow, error)
	Season(ctx context.Context, seriesID int64, number int) (tmdb.Season, error)
	Collection(ctx context.Context, id int64) (tmdb.Collection, error)
	SearchMovie(ctx context.Context, title string, year int) ([]tmdb.MovieSearchResult, error)
	SearchTV(ctx context.Context, name string, year int) ([]tmdb.TVSearchResult, error)
	OtherNames(ctx context.Context, series bool, id int64) ([]tmdb.OtherName, error)
}

// Service reads and refreshes the title model.
type Service struct {
	cfg   *config.Manager
	store *store.Store
	log   *slog.Logger
	api   func(config.Settings) API
	now   func() time.Time

	budgets budgets
	names   struct {
		sync.Mutex
		list map[string][]string
		at   time.Time
	}
}

// New builds the service.
func New(cfg *config.Manager, st *store.Store, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{cfg: cfg, store: st, log: log, now: time.Now, api: func(settings config.Settings) API { return Client(settings, st) }}
}

// Client returns a TMDB client that keeps lists and searches in the cache.
func Client(settings config.Settings, st *store.Store) *tmdb.Client {
	return tmdb.New(settings.TMDB.APIKey, settings.TMDB.Language, settings.TMDB.Region, settings.Scan.TMDBRateLimitRPS).WithCache(tmdbcache.New(st))
}

// WithAPI replaces TMDB, for tests of packages that build on this one.
func (s *Service) WithAPI(api func(config.Settings) API) *Service {
	s.api = api
	return s
}

func language(settings config.Settings) string {
	if settings.TMDB.Language == "" {
		return "en-US"
	}
	return settings.TMDB.Language
}

// usable reports whether stored details may be shown at all, fresh whether they
// need no request.
func usable(t *media.Title, settings config.Settings) bool {
	return t != nil && !t.FetchedAt.IsZero() && t.Language == language(settings)
}

func (s *Service) fresh(t *media.Title, settings config.Settings) bool {
	return usable(t, settings) && t.Region == settings.TMDB.Region && s.now().Before(t.ExpiresAt)
}

// Lookup returns what is stored about a title without asking TMDB, or nil.
func (s *Service) Lookup(ctx context.Context, kind string, id int64) (*media.Title, error) {
	if media.Own(id) {
		return s.store.OwnTitle(ctx, id)
	}
	return s.store.Title(ctx, kind, id, store.UsePersonal)
}

// Outlines returns what is stored about many titles by their keys, without their episodes,
// releases and offers.
func (s *Service) Outlines(ctx context.Context, wanted []media.Title) (map[string]media.Title, error) {
	return s.store.Outlines(ctx, wanted)
}

// Names returns the name and the original name of stored titles by their keys, see
// store.OtherNames. They hardly ever change, so they are only read now and then.
func (s *Service) Names(ctx context.Context) (map[string][]string, error) {
	s.names.Lock()
	defer s.names.Unlock()
	if s.names.list != nil && s.now().Sub(s.names.at) < time.Minute {
		return s.names.list, nil
	}
	list, err := s.store.OtherNames(ctx)
	if err == nil {
		s.names.list, s.names.at = list, s.now()
	}
	return list, err
}

// OtherNames returns the names a title has in other countries, those of German and English
// speaking ones and of where it comes from first.
func (s *Service) OtherNames(ctx context.Context, userID int64, t media.Title) ([]string, error) {
	settings := s.cfg.Get()
	if settings.TMDB.APIKey == "" || media.Own(t.TMDBID) {
		return nil, nil
	}
	ctx, done, err := s.Personal(ctx, userID, 1)
	if err != nil {
		return nil, err
	}
	defer done()
	list, err := s.api(settings).OtherNames(ctx, t.Kind == media.MediaSeries, t.TMDBID)
	if err != nil {
		return nil, err
	}
	places := []string{settings.TMDB.Region, "DE", "US", "GB", "AT", "CH", t.Country}
	rank := func(n tmdb.OtherName) int {
		if i := slices.Index(places, n.Country); i >= 0 {
			return i
		}
		return len(places)
	}
	slices.SortStableFunc(list, func(a, b tmdb.OtherName) int { return cmp.Compare(rank(a), rank(b)) })
	out := make([]string, 0, len(list))
	for _, n := range list {
		out = append(out, n.Title)
	}
	return out, nil
}

// NeedsRequest reports whether Details would have to ask TMDB.
func (s *Service) NeedsRequest(t *media.Title) bool { return !s.fresh(t, s.cfg.Get()) }

// Details returns a title for display. Outdated details are requested again; if
// that fails, the stored ones are returned.
func (s *Service) Details(ctx context.Context, kind string, id int64) (*media.Title, error) {
	settings := s.cfg.Get()
	stored, err := s.store.Title(ctx, kind, id, store.UsePersonal)
	if err != nil {
		return nil, err
	}
	if s.fresh(stored, settings) {
		return stored, nil
	}
	if err := s.fetchTitle(ctx, settings, kind, id); err != nil {
		if stored != nil && !stored.FetchedAt.IsZero() && ctx.Err() == nil {
			return stored, nil
		}
		return nil, err
	}
	return s.store.Title(ctx, kind, id, store.UsePersonal)
}

// Load makes sure that current details of a title are stored. It is meant for
// background work and does not note who needs them.
func (s *Service) Load(ctx context.Context, kind string, id int64) error {
	if media.Own(id) {
		return nil // there is nothing to ask for
	}
	settings := s.cfg.Get()
	stored, err := s.store.Title(ctx, kind, id, store.UseNone)
	if err != nil || s.fresh(stored, settings) {
		return err
	}
	return s.fetchTitle(ctx, settings, kind, id)
}

// Fetch asks TMDB about a title, whatever is stored about it.
func (s *Service) Fetch(ctx context.Context, kind string, id int64) (*media.Title, error) {
	if err := s.fetchTitle(ctx, s.cfg.Get(), kind, id); err != nil {
		return nil, err
	}
	return s.store.Title(ctx, kind, id, store.UsePersonal)
}

// FetchSeason asks TMDB about a season, whatever is stored about it.
func (s *Service) FetchSeason(ctx context.Context, seriesID int64, number int) (*media.Season, error) {
	if err := s.fetchSeason(ctx, s.cfg.Get(), seriesID, number); err != nil {
		return nil, err
	}
	return s.store.Season(ctx, seriesID, number)
}

// Season returns one season with its episodes for display.
func (s *Service) Season(ctx context.Context, seriesID int64, number int) (*media.Season, error) {
	settings := s.cfg.Get()
	sn, err := s.store.Season(ctx, seriesID, number)
	if err != nil {
		return nil, err
	}
	if sn == nil {
		return nil, ErrNotFound
	}
	known := !sn.FetchedAt.IsZero() && sn.Language == language(settings)
	if known && s.now().Before(sn.ExpiresAt) {
		return sn, nil
	}
	if err := s.fetchSeason(ctx, settings, seriesID, number); err != nil {
		if known && ctx.Err() == nil {
			return sn, nil
		}
		return nil, err
	}
	return s.store.Season(ctx, seriesID, number)
}

// Sync loads what the calendar needs to know about a followed title: details
// and, for series, the seasons with coming episodes.
func (s *Service) Sync(ctx context.Context, kind string, id int64) error {
	settings := s.cfg.Get()
	t, err := s.store.Title(ctx, kind, id, store.UseNone)
	if err != nil {
		return err
	}
	if !s.fresh(t, settings) {
		if err := s.fetchTitle(ctx, settings, kind, id); err != nil {
			return err
		}
	}
	return s.syncSeasons(ctx, settings, kind, id)
}

// CurrentSeason is the first season that can still get new episodes.
func CurrentSeason(t *media.Title) int {
	last := 0
	for _, sn := range t.Seasons {
		last = max(last, sn.Number)
	}
	if t.NextEpisode != nil && t.NextEpisode.Season > 0 {
		return min(last, t.NextEpisode.Season)
	}
	return last
}

// outdatedSeasons returns the seasons with coming episodes that need a request.
func (s *Service) outdatedSeasons(t *media.Title, settings config.Settings) []media.Season {
	var out []media.Season
	from := CurrentSeason(t)
	for _, sn := range t.Seasons {
		if sn.Number > 0 && sn.Number >= from && !s.freshSeason(sn, settings) {
			out = append(out, sn)
		}
	}
	return out
}

func (s *Service) freshSeason(sn media.Season, settings config.Settings) bool {
	return !sn.FetchedAt.IsZero() && sn.Language == language(settings) && s.now().Before(sn.ExpiresAt)
}

// SeasonNeedsRequest reports whether Season would have to ask TMDB.
func (s *Service) SeasonNeedsRequest(sn media.Season) bool { return !s.freshSeason(sn, s.cfg.Get()) }

// NeedsSync reports whether Sync would have to ask TMDB.
func (s *Service) NeedsSync(ctx context.Context, kind string, id int64) (bool, error) {
	settings := s.cfg.Get()
	t, err := s.store.Title(ctx, kind, id, store.UseNone)
	if err != nil || !s.fresh(t, settings) {
		return true, err
	}
	return kind == media.MediaSeries && len(s.outdatedSeasons(t, settings)) > 0, nil
}

func (s *Service) syncSeasons(ctx context.Context, settings config.Settings, kind string, id int64) error {
	if kind != media.MediaSeries {
		return nil
	}
	t, err := s.store.Title(ctx, kind, id, store.UseNone)
	if err != nil || t == nil {
		return err
	}
	for _, sn := range s.outdatedSeasons(t, settings) {
		if err := s.fetchSeason(ctx, settings, id, sn.Number); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return nil
}

// Due returns up to limit entries that should be requested again.
func (s *Service) Due(ctx context.Context, usedSince time.Time, limit int, all bool) ([]store.Due, error) {
	now := s.now()
	return s.store.DueEntries(ctx, usedSince, now, now.Add(-time.Hour), limit, all)
}

// Refresh requests one entry again. A failure keeps what is stored.
func (s *Service) Refresh(ctx context.Context, d store.Due) error {
	settings := s.cfg.Get()
	var err error
	switch d.Kind {
	case store.DueCollection:
		err = s.fetchCollection(ctx, settings, d.TMDBID)
	case store.DueSeason:
		err = s.fetchSeason(ctx, settings, d.TMDBID, d.Season)
	default:
		if err = s.fetchTitle(ctx, settings, d.Media, d.TMDBID); err == nil {
			err = s.syncSeasons(ctx, settings, d.Media, d.TMDBID)
		}
	}
	return err
}

func (s *Service) fetchTitle(ctx context.Context, settings config.Settings, kind string, id int64) error {
	if id <= 0 {
		return ErrNotFound
	}
	if settings.TMDB.APIKey == "" {
		return ErrNotConfigured
	}
	var t media.Title
	if kind == media.MediaMovie {
		m, err := s.api(settings).Movie(ctx, id)
		if err != nil {
			return err
		}
		if m.ID != id {
			return fmt.Errorf("unexpected answer for a movie: %w", ErrNotFound)
		}
		t = fromMovie(m, settings.TMDB.Region)
	} else {
		tv, err := s.api(settings).TV(ctx, id)
		if err != nil {
			return err
		}
		if tv.ID != id {
			return fmt.Errorf("unexpected answer for a series: %w", ErrNotFound)
		}
		t = fromSeries(tv, settings.TMDB.Region)
	}
	s.date(&t, settings, s.now())
	return s.store.SaveTitle(ctx, t)
}

// date stamps details that were current at the given time.
func (s *Service) date(t *media.Title, settings config.Settings, at time.Time) {
	t.Language, t.Region, t.FetchedAt = language(settings), settings.TMDB.Region, at
	t.ExpiresAt = at.Add(titleTTL(*t, at))
}

func (s *Service) fetchSeason(ctx context.Context, settings config.Settings, seriesID int64, number int) error {
	if seriesID <= 0 {
		return ErrNotFound
	}
	if settings.TMDB.APIKey == "" {
		return ErrNotConfigured
	}
	data, err := s.api(settings).Season(ctx, seriesID, number)
	if err != nil {
		return err
	}
	return s.saveSeason(ctx, settings, seriesID, number, data, s.now())
}

func (s *Service) saveSeason(ctx context.Context, settings config.Settings, seriesID int64, number int, data tmdb.Season, at time.Time) error {
	t, err := s.store.Title(ctx, media.MediaSeries, seriesID, store.UseNone)
	if err != nil {
		return err
	}
	if t == nil {
		return errors.New("season of an unknown series")
	}
	sn := fromSeason(data, number)
	sn.Language, sn.FetchedAt = language(settings), at
	sn.ExpiresAt = at.Add(seasonTTL(*t, sn, at))
	return s.store.SaveSeason(ctx, seriesID, sn)
}

func (s *Service) fetchCollection(ctx context.Context, settings config.Settings, id int64) error {
	if settings.TMDB.APIKey == "" {
		return ErrNotConfigured
	}
	data, err := s.api(settings).Collection(ctx, id)
	if err != nil {
		return err
	}
	return s.saveCollection(ctx, settings, id, data, s.now())
}

func (s *Service) saveCollection(ctx context.Context, settings config.Settings, id int64, data tmdb.Collection, at time.Time) error {
	c := fromCollection(data)
	c.TMDBID, c.Language, c.FetchedAt, c.ExpiresAt = id, language(settings), at, at.Add(settledTTL)
	return s.store.SaveCollection(ctx, c)
}

func titleTTL(t media.Title, now time.Time) time.Duration {
	if t.Kind == media.MediaSeries {
		if running(t) {
			return runningTTL
		}
		return settledTTL
	}
	released, err := time.Parse(time.DateOnly, t.ReleaseDate)
	if err != nil || now.Sub(released) < recentMovie {
		return runningTTL
	}
	return settledTTL
}

func running(t media.Title) bool {
	switch t.Status {
	case "Ended", "Canceled":
		return t.NextEpisode != nil
	default:
		return true
	}
}

func seasonTTL(t media.Title, sn media.Season, now time.Time) time.Duration {
	if running(t) && sn.Number >= CurrentSeason(&t) {
		return runningTTL
	}
	for _, ep := range sn.Episodes {
		if aired, err := time.Parse(time.DateOnly, ep.AirDate); err != nil || aired.After(now) {
			return runningTTL
		}
	}
	return finishedSeasonTTL
}

// legacy reads a response cached by an earlier version, so that an update does
// not have to request the whole library again.
func (s *Service) legacy(ctx context.Context, settings config.Settings, path string, out any) (time.Time, bool) {
	payload, at, err := s.store.TMDBCacheEntry(ctx, path+"?"+url.Values{"language": {language(settings)}}.Encode())
	if err != nil || len(payload) == 0 || json.Unmarshal(payload, out) != nil {
		return time.Time{}, false
	}
	return at, true
}

func trimDate(v string) string { return strings.TrimSpace(v) }
