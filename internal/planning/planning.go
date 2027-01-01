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
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/daknoblo/MediaManager/internal/ai"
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
	lane = "tmdb"
	// Followed titles have a lane of their own: they are few and small, and
	// neither wait for a long refresh nor delay it.
	followLane        = "follow"
	providersInterval = 7 * 24 * time.Hour
	// How long and for how many titles a person is remembered to have opened a
	// page. Beyond that, TMDB is asked again.
	openedFor  = 24 * time.Hour
	openedMost = 500
	// Titles that were only opened are kept up to this number.
	viewedMost = 1000
)

var (
	// ErrInvalid reports input no form of the interface produces.
	ErrInvalid = errors.New("invalid input")
	// ErrNotFound reports a title TMDB does not know.
	ErrNotFound = titles.ErrNotFound
	// ErrNotConfigured reports a missing TMDB key.
	ErrNotConfigured = titles.ErrNotConfigured
	// ErrBusy reports that TMDB or the person's own budget needs a break.
	ErrBusy = titles.ErrBusy
	// ErrServiceChanged reports consent to an AI service that is no longer used.
	ErrServiceChanged = errors.New("another AI service is used now")
	// ErrListFull reports a list that cannot take more titles.
	ErrListFull = store.ErrListFull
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
	ai      *ai.Service

	mu      sync.Mutex
	opened  map[int64]map[string]time.Time
	fetch   int
	askedAI map[int64]time.Time  // when somebody last caused a request to a model
	looked  map[int64][]lookedUp // what somebody has looked for a moment ago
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
		client: func(settings config.Settings) *tmdb.Client { return titles.Client(settings, st) }, opened: map[int64]map[string]time.Time{}}
	queue.Handle(TaskFollow, tasks.Handler{Lane: followLane, Private: true, MaxAttempts: 5, Run: func(ctx context.Context, t domain.Task) error {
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
	s.registerSuggestions()
	return s
}

func followRequest(kind string, id int64) tasks.Request {
	return tasks.Request{Type: TaskFollow, Key: TaskFollow + ":" + media.Key(kind, id), Payload: followPayload{kind, id}}
}

// RegionChanged loads offers and dates for the new region now. Without it they
// would follow over the next days, whenever a title is due anyway.
func (s *Service) RegionChanged(ctx context.Context) error {
	if !s.Configured() || s.Region() == "" {
		return nil
	}
	foreign, err := s.store.ForeignTitles(ctx, s.Region())
	if err != nil {
		return err
	}
	for _, t := range foreign {
		if _, err := s.queue.Enqueue(ctx, followRequest(t.Kind, t.TMDBID)); err != nil {
			return err
		}
	}
	return nil
}

// Configured reports whether TMDB can be asked at all.
func (s *Service) Configured() bool { return s.cfg.Get().TMDB.APIKey != "" }

// Region returns the region offers and release dates refer to.
func (s *Service) Region() string { return s.cfg.Get().TMDB.Region }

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
	own, err := s.store.UserStatuses(ctx, actor.UserID)
	if err != nil {
		return err
	}
	if own[media.Key(kind, id)] != "" {
		return s.store.SetUserTitle(ctx, actor.UserID, title, status, nil) // already followed
	}
	// Charged whether or not something is missing: a difference would tell what
	// others have looked at.
	cost := 1
	if kind == media.MediaSeries {
		cost = 2
	}
	shared, err := s.shared(ctx, &title)
	if err != nil {
		return err
	}
	if !shared {
		if err := s.loadCurrent(ctx, actor, &title, cost); err != nil {
			return err
		}
		return s.store.SetUserTitle(ctx, actor.UserID, title, status, nil)
	}
	if err := s.titles.Spend(actor.UserID, cost); err != nil {
		return err
	}
	// The details needed for the calendar follow in the background.
	var follow *domain.Task
	missing, err := s.titles.NeedsSync(ctx, kind, id)
	if err != nil {
		return err
	}
	if missing && s.Configured() {
		t, err := s.queue.Task(followRequest(kind, id))
		if err != nil {
			return err
		}
		follow = &t
	}
	if err := s.store.SetUserTitle(ctx, actor.UserID, title, status, follow); err != nil {
		return err
	}
	s.queue.Wake()
	return nil
}

// loadCurrent loads the seasons with coming episodes before a series goes on
// the own list, even if they are stored: the list gives access to them, and
// what appears there must not depend on others.
func (s *Service) loadCurrent(ctx context.Context, actor domain.Actor, t *media.Title, cost int) error {
	var numbers []int
	for _, sn := range t.Seasons {
		if sn.Number > 0 && sn.Number >= titles.CurrentSeason(t) && !s.hasOpened(actor, seasonKey(t, sn.Number)) {
			numbers = append(numbers, sn.Number)
		}
	}
	if len(numbers) == 0 {
		return s.titles.Spend(actor.UserID, cost)
	}
	if !s.Configured() {
		return ErrNotConfigured
	}
	asking, done, err := s.titles.Personal(ctx, actor.UserID, cost)
	if err != nil {
		return err
	}
	defer done()
	for _, number := range numbers {
		if _, err := s.titles.FetchSeason(asking, t.TMDBID, number); err != nil && !errors.Is(err, ErrNotFound) {
			return translate(err)
		}
		s.noteOpened(ctx, actor, seasonKey(t, number))
	}
	return nil
}

func seasonKey(t *media.Title, number int) string { return fmt.Sprintf("%s:%d", t.Key(), number) }

// known returns a title that exists, asking TMDB only if necessary.
func (s *Service) known(ctx context.Context, actor domain.Actor, kind string, id int64) (media.Title, error) {
	stored, err := s.stored(ctx, actor, kind, id)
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

// stored returns what is stored about a title if this person may know that it
// is stored: because everybody can see why, or because it was them. For all
// other titles it returns nil, as if nobody had ever looked at them.
func (s *Service) stored(ctx context.Context, actor domain.Actor, kind string, id int64) (*media.Title, error) {
	t, err := s.titles.Lookup(ctx, kind, id)
	if err != nil || t == nil {
		return nil, err
	}
	if s.hasOpened(actor, media.Key(kind, id)) {
		return t, nil
	}
	shared, err := s.shared(ctx, t)
	if err != nil || shared {
		return t, err
	}
	if own, err := s.store.HasTitle(ctx, actor.UserID, kind, id); err != nil || !own {
		return nil, err
	}
	return t, nil
}

// shared reports whether a title is in the inventory or on the shared virtual
// collection, which everybody can see.
func (s *Service) shared(ctx context.Context, t *media.Title) (bool, error) {
	if t.Monitored {
		return true, nil
	}
	owned, err := s.library.Owned(ctx)
	return owned[t.Key()], err
}

// Forget drops what is remembered about opened pages. After a reset it would
// tell which titles were kept because somebody follows them.
func (s *Service) Forget() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.opened)
}

func (s *Service) hasOpened(actor domain.Actor, key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.opened[actor.UserID][key]
	return ok && s.now().Sub(at) < openedFor
}

// noteOpened remembers what a person loaded and, now and then, removes titles
// nobody came back to.
func (s *Service) noteOpened(ctx context.Context, actor domain.Actor, key string) {
	s.mu.Lock()
	mine := s.opened[actor.UserID]
	if mine == nil || len(mine) >= openedMost {
		mine = map[string]time.Time{}
		s.opened[actor.UserID] = mine
	}
	mine[key] = s.now()
	s.fetch++
	trim := s.fetch%100 == 0
	s.mu.Unlock()
	if trim {
		if err := s.store.TrimViewed(ctx, viewedMost); err != nil {
			s.log.Warn("opened titles could not be trimmed", "error", err)
		}
	}
}

func (s *Service) details(ctx context.Context, actor domain.Actor, kind string, id int64) (*media.Title, error) {
	stored, err := s.stored(ctx, actor, kind, id)
	if err != nil {
		return nil, err
	}
	if stored != nil && !s.titles.NeedsRequest(stored) {
		return stored, nil
	}
	if !s.Configured() {
		if stored != nil {
			return stored, nil
		}
		return nil, ErrNotConfigured
	}
	asking, done, err := s.titles.Personal(ctx, actor.UserID, 1)
	if err != nil {
		if stored != nil && !stored.FetchedAt.IsZero() {
			return stored, nil
		}
		return nil, err
	}
	defer done()
	t, err := s.titles.Fetch(asking, kind, id)
	if err != nil {
		// Something older or a placeholder is better than an error page.
		if stored != nil && stored.Name != "" && (!stored.FetchedAt.IsZero() || !errors.Is(err, ErrNotFound)) {
			return stored, nil
		}
		return nil, translate(err)
	}
	s.noteOpened(ctx, actor, media.Key(kind, id))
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
	// Rating is what the person thinks of the title.
	Rating domain.Rating
	// Seen holds the day each episode was last watched, by season and number. A
	// movie has the entry 0, 0.
	Seen map[[2]int]string
	// LastSeen is the last day anything of it was watched. Unknown days are
	// empty, so SeenAny tells whether there is any.
	LastSeen string
	SeenAny  bool
}

// SeenIn counts the watched episodes of a season.
func (d Detail) SeenIn(season int) int {
	n := 0
	for key := range d.Seen {
		if key[0] == season && key[1] > 0 {
			n++
		}
	}
	return n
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
	Wanted     bool // chosen by the acting person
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
	ratings, err := s.store.Ratings(ctx, actor.UserID)
	if err != nil {
		return d, err
	}
	d.Rating = ratings[t.Key()]
	events, err := s.store.WatchEvents(ctx, actor.UserID, kind, id)
	if err != nil {
		return d, err
	}
	d.Seen, d.SeenAny = map[[2]int]string{}, len(events) > 0
	for _, e := range events { // newest first
		d.LastSeen = max(d.LastSeen, e.Date)
		if key := [2]int{e.Season, e.Number}; e.Known {
			d.Seen[key] = max(d.Seen[key], e.Date)
		}
	}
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
	i := slices.IndexFunc(t.Seasons, func(sn media.Season) bool { return sn.Number == number })
	if i < 0 {
		return nil, ErrNotFound
	}
	listed := t.Seasons[i]
	key := seasonKey(t, number)
	mine := s.hasOpened(actor, key)
	if !mine {
		var err error
		if mine, err = s.shared(ctx, t); err != nil {
			return nil, err
		}
	}
	if !mine && number >= titles.CurrentSeason(t) {
		// These are loaded for everybody who follows the series.
		own, err := s.store.UserStatuses(ctx, actor.UserID)
		if err != nil {
			return nil, err
		}
		mine = own[t.Key()] != ""
	}
	mine = mine && !listed.FetchedAt.IsZero()
	if mine && !s.titles.SeasonNeedsRequest(listed) {
		return s.titles.Season(ctx, t.TMDBID, number)
	}
	var asking context.Context
	var done func()
	err := ErrNotConfigured
	if s.Configured() {
		asking, done, err = s.titles.Personal(ctx, actor.UserID, 1)
	}
	if err != nil {
		if mine {
			return s.store.Season(ctx, t.TMDBID, number) // outdated is better than nothing
		}
		return nil, err
	}
	defer done()
	var sn *media.Season
	if mine {
		sn, err = s.titles.Season(asking, t.TMDBID, number) // keeps what is stored if TMDB fails
	} else {
		sn, err = s.titles.FetchSeason(asking, t.TMDBID, number)
	}
	if err != nil {
		return nil, translate(err)
	}
	s.noteOpened(ctx, actor, key)
	return sn, nil
}
