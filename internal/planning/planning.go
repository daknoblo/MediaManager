// Package planning holds what people plan to watch: personal lists, the calendar
// of coming releases, streaming services and discovering their offer.
//
// Personal data always belongs to the acting account. No method takes a user
// ID from outside, so nobody can ask for the list of somebody else, not even an
// administrator.
package planning

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/connectors/tmdb"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/tasks"
	"github.com/daknoblo/MediaManager/internal/titles"
)

// Task types of this package.
const (
	TaskFollow    = "titles.sync"
	TaskProviders = "providers.refresh"
)

const (
	lane              = "tmdb"
	providersInterval = 7 * 24 * time.Hour
	// Requests to TMDB one person can cause: a burst for browsing, then one per
	// second. Everybody shares the budget with scans.
	personalBurst = 60
	pageTimeout   = 12 * time.Second
)

var (
	// ErrInvalid reports input no form of the interface produces.
	ErrInvalid = errors.New("invalid input")
	// ErrNotFound reports a title TMDB does not know.
	ErrNotFound = titles.ErrNotFound
	// ErrNotConfigured reports a missing TMDB key.
	ErrNotConfigured = titles.ErrNotConfigured
	// ErrBusy reports that TMDB or the person's own budget needs a break.
	ErrBusy = errors.New("too many requests, try again shortly")
)

// Service offers the personal planning features.
type Service struct {
	cfg     *config.Manager
	store   *store.Store
	titles  *titles.Service
	library *library.Service
	queue   *tasks.Queue
	log     *slog.Logger
	now     func() time.Time
	client  func(config.Settings) *tmdb.Client

	mu      sync.Mutex
	budgets map[int64]*rate.Limiter
}

type followPayload struct {
	Kind string `json:"kind"`
	ID   int64  `json:"id"`
}

// New builds the service and registers its tasks.
func New(cfg *config.Manager, st *store.Store, model *titles.Service, lib *library.Service, queue *tasks.Queue, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	s := &Service{cfg: cfg, store: st, titles: model, library: lib, queue: queue, log: log, now: time.Now,
		client: func(settings config.Settings) *tmdb.Client { return titles.Client(settings, st) }, budgets: map[int64]*rate.Limiter{}}
	queue.Handle(TaskFollow, tasks.Handler{Lane: lane, MaxAttempts: 5, Run: func(ctx context.Context, t domain.Task) error {
		var p followPayload
		if err := json.Unmarshal(t.Payload, &p); err != nil {
			return tasks.Permanent(err)
		}
		err := s.titles.Sync(ctx, p.Kind, p.ID)
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrNotConfigured) {
			return tasks.Permanent(err)
		}
		return err
	}})
	queue.Handle(TaskProviders, tasks.Handler{Lane: lane, MaxAttempts: 5, Run: func(ctx context.Context, _ domain.Task) error {
		return s.refreshProviders(ctx)
	}})
	queue.Plan(TaskProviders, tasks.Timetable{Type: TaskProviders, Every: func() time.Duration {
		if settings := cfg.Get(); settings.TMDB.APIKey == "" || settings.TMDB.Region == "" {
			return 0
		}
		return providersInterval
	}})
	return s
}

// Configured reports whether TMDB can be asked at all.
func (s *Service) Configured() bool { return s.cfg.Get().TMDB.APIKey != "" }

// Region returns the region offers and release dates refer to.
func (s *Service) Region() string { return s.cfg.Get().TMDB.Region }

// spend takes n requests from the budget of one person.
func (s *Service) spend(actor domain.Actor, n int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.budgets[actor.UserID]
	if b == nil {
		b = rate.NewLimiter(1, personalBurst)
		s.budgets[actor.UserID] = b
	}
	if !b.AllowN(time.Now(), n) {
		return ErrBusy
	}
	return nil
}

func translate(err error) error {
	if errors.Is(err, titles.ErrRateLimited) || errors.Is(err, context.DeadlineExceeded) {
		return errors.Join(ErrBusy, err)
	}
	return err
}

func validTitle(kind string, id int64) bool {
	return id > 0 && (kind == media.MediaMovie || kind == media.MediaSeries)
}

// Entry is a title on the list of the acting person.
type Entry struct {
	Title   media.Title
	Status  domain.WatchStatus
	Owned   bool
	Changed time.Time
}

// Watchlist returns the own list, last changed first.
func (s *Service) Watchlist(ctx context.Context, actor domain.Actor) ([]Entry, error) {
	if !actor.Member() {
		return nil, domain.ErrForbidden
	}
	rows, err := s.store.UserTitles(ctx, actor.UserID)
	if err != nil {
		return nil, err
	}
	owned, err := s.library.Owned(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(rows))
	for _, r := range rows {
		out = append(out, Entry{Title: r.Title, Status: r.Status, Owned: owned[r.Title.Key()], Changed: r.UpdatedAt})
	}
	return out, nil
}

// Statuses returns the own status of every title on the own list.
func (s *Service) Statuses(ctx context.Context, actor domain.Actor) (map[string]domain.WatchStatus, error) {
	if !actor.Member() {
		return nil, domain.ErrForbidden
	}
	return s.store.UserStatuses(ctx, actor.UserID)
}

// SetStatus puts a title on the own list or changes its status; an empty status
// removes it.
func (s *Service) SetStatus(ctx context.Context, actor domain.Actor, kind string, id int64, status domain.WatchStatus) error {
	if !actor.Member() {
		return domain.ErrForbidden
	}
	if !validTitle(kind, id) || (status != "" && !status.Valid()) {
		return ErrInvalid
	}
	if status == "" {
		return s.store.SetUserTitle(ctx, actor.UserID, media.Title{Kind: kind, TMDBID: id}, "", nil)
	}
	title, err := s.known(ctx, actor, kind, id)
	if err != nil {
		return err
	}
	// The details needed for the calendar follow in the background. The task does
	// not say whose list it was.
	follow, err := s.queue.Task(tasks.Request{Type: TaskFollow, Key: TaskFollow + ":" + media.Key(kind, id), Payload: followPayload{kind, id}, Priority: 1})
	if err != nil {
		return err
	}
	if err := s.store.SetUserTitle(ctx, actor.UserID, title, status, &follow); err != nil {
		return err
	}
	s.queue.Wake()
	return nil
}

// known returns a title that exists, asking TMDB only about unknown ones.
func (s *Service) known(ctx context.Context, actor domain.Actor, kind string, id int64) (media.Title, error) {
	stored, err := s.titles.Lookup(ctx, kind, id)
	if err != nil {
		return media.Title{}, err
	}
	if stored != nil && stored.Name != "" {
		return *stored, nil
	}
	t, err := s.details(ctx, actor, kind, id)
	if err != nil {
		return media.Title{}, err
	}
	return *t, nil
}

func (s *Service) details(ctx context.Context, actor domain.Actor, kind string, id int64) (*media.Title, error) {
	stored, err := s.titles.Lookup(ctx, kind, id)
	if err != nil {
		return nil, err
	}
	if s.titles.NeedsRequest(stored) {
		if !s.Configured() {
			if stored != nil {
				return stored, nil
			}
			return nil, ErrNotConfigured
		}
		if err := s.spend(actor, 1); err != nil {
			if stored != nil && !stored.FetchedAt.IsZero() {
				return stored, nil
			}
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, pageTimeout)
	defer cancel()
	t, err := s.titles.Details(ctx, kind, id)
	if err != nil {
		// A placeholder is better than an error page.
		if stored != nil && stored.Name != "" && !errors.Is(err, ErrNotFound) {
			return stored, nil
		}
		return nil, translate(err)
	}
	return t, nil
}

// Detail is everything a title page shows to every account.
type Detail struct {
	Title     media.Title
	Season    *media.Season // the season asked for, with episodes
	Status    domain.WatchStatus
	Owned     bool
	Offers    []Offer
	SeasonErr error
	// OffersPending is set while the names of the providers are being loaded.
	OffersPending bool
	// Parts are the movies of the same collection.
	Parts []Part
}

// Part is a movie of a collection.
type Part struct {
	Title  media.Title
	Status domain.WatchStatus
	Owned  bool
}

// Offer names a provider that has a title.
type Offer struct {
	Kind       string
	Provider   domain.Provider
	Subscribed bool // by the acting person
}

// Title returns the page of one title. season selects the episodes to show; a
// negative number shows none.
func (s *Service) Title(ctx context.Context, actor domain.Actor, kind string, id int64, season int) (Detail, error) {
	if !actor.Member() {
		return Detail{}, domain.ErrForbidden
	}
	if !validTitle(kind, id) {
		return Detail{}, ErrNotFound
	}
	t, err := s.details(ctx, actor, kind, id)
	if err != nil {
		return Detail{}, err
	}
	d := Detail{Title: *t}
	statuses, err := s.store.UserStatuses(ctx, actor.UserID)
	if err != nil {
		return d, err
	}
	owned, err := s.library.Owned(ctx)
	if err != nil {
		return d, err
	}
	d.Status, d.Owned = statuses[t.Key()], owned[t.Key()]
	if d.Offers, d.OffersPending, err = s.offers(ctx, actor, t); err != nil {
		return d, err
	}
	if t.CollectionID > 0 {
		c, err := s.store.Collection(ctx, t.CollectionID)
		if err != nil {
			return d, err
		}
		if c != nil {
			for _, p := range c.Parts {
				d.Parts = append(d.Parts, Part{Title: p, Status: statuses[p.Key()], Owned: owned[p.Key()]})
			}
		}
	}
	if season >= 0 && kind == media.MediaSeries {
		d.Season, d.SeasonErr = s.season(ctx, actor, t, season)
		if errors.Is(d.SeasonErr, ErrNotFound) {
			return d, ErrNotFound
		}
	}
	return d, nil
}

func (s *Service) season(ctx context.Context, actor domain.Actor, t *media.Title, number int) (*media.Season, error) {
	listed := false
	for _, sn := range t.Seasons {
		if sn.Number == number {
			listed = true
			if sn.FetchedAt.IsZero() || s.now().After(sn.ExpiresAt) {
				if !s.Configured() {
					return nil, ErrNotConfigured
				}
				if err := s.spend(actor, 1); err != nil {
					return nil, err
				}
			}
		}
	}
	if !listed {
		return nil, ErrNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, pageTimeout)
	defer cancel()
	sn, err := s.titles.Season(ctx, t.TMDBID, number)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, translate(err)
	}
	return sn, err
}
