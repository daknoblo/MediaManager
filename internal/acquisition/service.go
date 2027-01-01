// Package acquisition gets what is missing: it watches SABnzbd and Prowlarr, looks
// for releases, hands confirmed ones over and follows them until they are loaded.
// Nothing is loaded without somebody having confirmed exactly that release.
//
// Files can be in folders only administrators may see. What concerns them is marked
// as concealed, and every list names who asks.
package acquisition

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/connectors/prowlarr"
	"github.com/daknoblo/MediaManager/internal/connectors/sabnzbd"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/tasks"
	"github.com/daknoblo/MediaManager/internal/titles"
	"github.com/daknoblo/MediaManager/internal/wishes"
)

// Reasons a request is refused.
var (
	// ErrInvalid reports values that make no sense.
	ErrInvalid = errors.New("invalid value")
	// ErrNotConfigured reports that a service is not set up.
	ErrNotConfigured = errors.New("SABnzbd and Prowlarr are not set up")
	// ErrActive reports that the same part of the title is being loaded already.
	ErrActive = store.ErrActive
	// ErrLoaded reports that exactly this release was loaded before.
	ErrLoaded = errors.New("this release was loaded before")
	// ErrStale reports a search that is too old to choose from.
	ErrStale = errors.New("the search is too old")
	// ErrGrabs reports that the indexer allows no more downloads for now.
	ErrGrabs = errors.New("the indexer allows no more downloads for now")
	// ErrKeyNeeded reports a new address without a key: a stored key must never go to
	// another server.
	ErrKeyNeeded = errors.New("the API key has to be entered again for another address")
	// ErrState reports an action that does not fit the state of a download.
	ErrState = errors.New("not possible in this state")
	// ErrUnsure reports a release nobody has confirmed to be the title.
	ErrUnsure = errors.New("this release only came up because of the search term, and nothing proves that it is the title")
	// ErrPerson reports a decision that a program must not make.
	ErrPerson = errors.New("only a person can decide this")
	// ErrOffline reports that SABnzbd does not answer.
	ErrOffline = errors.New("SABnzbd does not answer")
	// ErrFiles reports media that cannot be read or deleted.
	ErrFiles = errors.New("the files cannot be reached")
	// ErrUnchanged reports that SABnzbd did not do what it was asked for.
	ErrUnchanged = errors.New("SABnzbd did not carry it out")
)

// Task types of this package. What concerns hidden files or a single person has a type
// of its own that neither lists nor logs mention.
const (
	TaskSearch       = "releases.search"
	TaskSearchHidden = "releases.search.hidden"
	TaskHandoff      = "downloads.handoff"
	TaskHandoffQuiet = "downloads.handoff.hidden"
	TaskWishes       = "wishes.search"
	TaskCleanup      = "releases.cleanup"
)

const (
	searchLane  = "releases"
	handoffLane = "handoff"
	hitsUsable  = 7 * 24 * time.Hour
	searchKept  = 14 * 24 * time.Hour
	gapUsable   = 30 * 24 * time.Hour // nobody has asked for it, so it waits longer
)

// Indexers is the part of Prowlarr this package uses.
type Indexers interface {
	Version(ctx context.Context) (string, error)
	Indexers(ctx context.Context) ([]prowlarr.Indexer, error)
	Usage(ctx context.Context, since, until time.Time) (map[int64]prowlarr.Usage, error)
	Blocks(ctx context.Context) (map[int64]time.Time, error)
	Warnings(ctx context.Context) (int, error)
	Search(ctx context.Context, q prowlarr.Query) ([]prowlarr.Release, error)
	File(ctx context.Context, link, trusted string) ([]byte, error)
}

// Service searches and loads.
type Service struct {
	cfg     *config.Manager
	store   *store.Store
	ops     *fileops.Service
	titles  *titles.Service
	library *library.Service
	files   *inventory.Service
	wishes  *wishes.Service
	queue   *tasks.Queue
	log     *slog.Logger
	now     func() time.Time

	language Language // can be nil
	indexers func(config.ServiceSettings) Indexers
	english  func(ctx context.Context, settings config.Settings, kind string, id int64) (string, error)

	live   live
	budget budget
	// arrived is called when the history of SABnzbd is different.
	arrived       func()
	safetyChanged func(context.Context)
	media         *fileops.Files // deletes the files of complete downloads, can be nil
	fitted        struct {
		sync.Mutex
		by map[int64]fitting // by search
	}
	surveyMu  sync.Mutex
	surveying surveying
	gapping   pausing   // of the search for gaps, guarded by surveyMu
	begun     time.Time // when this process first asked by itself, guarded by surveyMu
	// What concealedFiles has worked out, and from which state.
	secretMu   sync.Mutex
	secret     func(at string, since time.Time) bool
	secretKey  string
	secretMark string
	// changing serializes changes of jobs, so that every answer shows its own result.
	changing sync.Mutex
}

// New builds the service and registers its tasks.
func New(cfg *config.Manager, st *store.Store, ops *fileops.Service, model *titles.Service, lib *library.Service, files *inventory.Service, wish *wishes.Service, queue *tasks.Queue, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	s := &Service{cfg: cfg, store: st, ops: ops, titles: model, library: lib, files: files, wishes: wish, queue: queue, log: log, now: time.Now,
		indexers: func(c config.ServiceSettings) Indexers { return prowlarr.New(c.URL, c.APIKey) }, english: englishName}
	files.Conceal(s.concealedFiles)
	s.live.wake = make(chan struct{}, 1)
	s.budget.wake = make(chan struct{}, 1)
	queue.Workers(searchLane, 2)
	for _, typ := range []string{TaskSearch, TaskSearchHidden} {
		queue.Handle(typ, tasks.Handler{Lane: searchLane, MaxAttempts: 3, Private: typ == TaskSearchHidden, Run: s.searchTask})
	}
	// Repeating is safe because the stored state of the download decides what is left
	// to do. One worker, so that no two attempts of the same download overlap. The page
	// about downloads shows their state to those who may know it; the list of tasks would
	// tell everybody why one waits.
	for _, typ := range []string{TaskHandoff, TaskHandoffQuiet} {
		queue.Handle(typ, tasks.Handler{Lane: handoffLane, MaxAttempts: 5, Private: true, Run: s.handoffTask})
	}
	queue.Handle(TaskWishes, tasks.Handler{Lane: "maintenance", MaxAttempts: 2, Private: true, Run: func(ctx context.Context, _ domain.Task) error { return s.searchWishes(ctx) }})
	// Its own lane: whoever searches does not wait for it. What it does is on its own page.
	queue.Handle(TaskSurvey, tasks.Handler{Lane: surveyLane, MaxAttempts: 1, Private: true, Run: func(ctx context.Context, _ domain.Task) error { return errors.Join(s.searchGaps(ctx), s.survey(ctx)) }})
	queue.Plan(TaskSurvey, tasks.Timetable{Type: TaskSurvey, Every: func() time.Duration {
		if d := cfg.Get().Downloads; (!d.Survey.Enabled && !d.Gaps.Enabled) || !d.Prowlarr.Ready() {
			return 0
		}
		return surveyEvery
	}})
	queue.Handle(TaskCleanup, tasks.Handler{Lane: "maintenance", MaxAttempts: 2, Run: func(ctx context.Context, _ domain.Task) error {
		return st.PurgeSearches(ctx, s.now().Add(-searchKept), s.now().Add(-2*gapUsable))
	}})
	daily := func() time.Duration { return 24 * time.Hour }
	queue.Plan(TaskWishes, tasks.Timetable{Type: TaskWishes, Every: func() time.Duration {
		if !cfg.Get().Downloads.Prowlarr.Ready() {
			return 0
		}
		return 24 * time.Hour
	}})
	queue.Plan(TaskCleanup, tasks.Timetable{Type: TaskCleanup, Every: daily})
	if wish != nil {
		wish.OnApproved(s.wishApproved)
	}
	return s
}

// Run watches both services until ctx is cancelled.
func (s *Service) Run(ctx context.Context) {
	if err := s.resume(ctx); err != nil && ctx.Err() == nil {
		s.log.Error("open downloads could not be resumed", "err", err)
	}
	var both sync.WaitGroup
	both.Go(func() { s.watchQueue(ctx) })
	both.Go(func() { s.watchIndexers(ctx) })
	both.Wait()
}

// usable reports whether somebody can still choose from what a search has found.
func (s *Service) usable(q store.Search) bool {
	age := hitsUsable
	if q.Origin == domain.OriginGap {
		age = gapUsable
	}
	return q.State == domain.SearchDone && s.now().Sub(q.FinishedAt) <= age
}

// Configured says which services are set up.
func (s *Service) Configured() (sab, indexers bool) {
	d := s.cfg.Get().Downloads
	return d.SABnzbd.Ready(), d.Prowlarr.Ready()
}

// resume makes sure that everything unfinished has a task. A reset deletes all tasks,
// and a download without one would wait forever.
func (s *Service) resume(ctx context.Context) error {
	downloads, err := s.store.ActiveDownloads(ctx)
	if err != nil {
		return err
	}
	for _, d := range downloads {
		if d.State.Submitted() || (d.State == domain.DownloadUnclear && d.Problem == domain.ProblemNotFound) {
			continue
		}
		t, err := s.task(TaskHandoff, TaskHandoffQuiet, d.Concealed, 2, domain.SystemActor())(d.ID)
		if err != nil {
			return err
		}
		if _, err := s.store.EnqueueTask(ctx, t); err != nil {
			return err
		}
	}
	searches, err := s.store.OpenSearches(ctx)
	if err != nil {
		return err
	}
	for _, q := range searches {
		t, err := s.task(TaskSearch, TaskSearchHidden, q.Concealed, 0, domain.SystemActor())(q.ID)
		if err != nil {
			return err
		}
		if _, err := s.store.EnqueueTask(ctx, t); err != nil {
			return err
		}
	}
	s.queue.Wake()
	return nil
}

// carryOn lets everything that waits for a service look again now that one answers.
func (s *Service) carryOn(ctx context.Context) {
	outage := func(problem string) bool {
		switch problem {
		case domain.ProblemOffline, domain.ProblemAnswer, domain.ProblemKey, domain.ProblemHost, domain.ProblemSetup:
			return true
		}
		return false
	}
	var keys []string
	downloads, err := s.store.ActiveDownloads(ctx)
	for _, d := range downloads {
		if (d.State == domain.DownloadWaiting && outage(d.Problem)) || (d.State == domain.DownloadUnclear && d.Problem == "") {
			keys = append(keys, key(TaskHandoff, d.ID))
		}
	}
	searches, searchErr := s.store.OpenSearches(ctx)
	for _, q := range searches {
		if q.State == domain.SearchWaiting && outage(q.Problem) {
			keys = append(keys, key(TaskSearch, q.ID))
		}
	}
	err = errors.Join(err, searchErr)
	for _, k := range keys {
		err = errors.Join(err, s.queue.Hurry(ctx, k))
	}
	if err != nil && ctx.Err() == nil {
		s.log.Error("waiting downloads and searches could not be continued", "err", err)
	}
}

// AfterReset forgets everything that is only remembered and resumes what is left.
func (s *Service) AfterReset(ctx context.Context) {
	s.live.reset()
	s.budget.reset()
	if err := s.resume(ctx); err != nil {
		s.log.Error("open downloads could not be resumed", "err", err)
	}
}

type payload struct {
	ID int64 `json:"id"`
}

func taskID(t domain.Task) (int64, error) {
	var p payload
	if err := json.Unmarshal(t.Payload, &p); err != nil {
		return 0, tasks.Permanent(err)
	}
	return p.ID, nil
}

func key(typ string, id int64) string { return typ + ":" + strconv.FormatInt(id, 10) }

// task describes the background work for one search or download.
func (s *Service) task(typ, hidden string, concealed bool, priority int, by domain.Actor) func(int64) (domain.Task, error) {
	return func(id int64) (domain.Task, error) {
		kind := typ
		if concealed {
			kind = hidden
		}
		return s.queue.Task(tasks.Request{Type: kind, Key: key(typ, id), Payload: payload{id}, Priority: priority, CreatedBy: by.Key()})
	}
}

// problemOf translates an error of one of the services to a code.
func problemOf(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, sabnzbd.ErrNotConfigured), errors.Is(err, prowlarr.ErrNotConfigured):
		return domain.ProblemSetup
	case errors.Is(err, sabnzbd.ErrNotSent), errors.Is(err, sabnzbd.ErrNoAnswer), errors.Is(err, prowlarr.ErrUnreachable):
		return domain.ProblemOffline
	case errors.Is(err, sabnzbd.ErrDenied), errors.Is(err, prowlarr.ErrDenied):
		return domain.ProblemKey
	case errors.Is(err, sabnzbd.ErrHost):
		return domain.ProblemHost
	case errors.Is(err, prowlarr.ErrSearch):
		return domain.ProblemNoIndexer
	default:
		return domain.ProblemAnswer
	}
}

// backoff is the pause after n failures in a row.
func backoff(problem string, n int) time.Duration {
	switch problem {
	case domain.ProblemKey, domain.ProblemHost, domain.ProblemSetup:
		return 5 * time.Minute // nothing changes until somebody enters something else
	}
	return min(5*time.Second<<min(max(n, 1)-1, 6), 5*time.Minute)
}

// Connection is what somebody entered about one of the services.
type Connection struct {
	URL    string
	APIKey string // empty keeps the stored one
}

func apply(to *config.ServiceSettings, c Connection) error {
	address := strings.TrimRight(strings.TrimSpace(c.URL), "/")
	k := strings.TrimSpace(c.APIKey)
	if address == "" {
		*to = config.ServiceSettings{}
		return nil
	}
	u, err := url.Parse(address)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return ErrInvalid
	}
	if k == "" {
		if address != to.URL && to.APIKey != "" {
			return ErrKeyNeeded
		}
		k = to.APIKey
	}
	*to = config.ServiceSettings{URL: address, APIKey: k}
	return nil
}

// Setup is what somebody entered about downloads. Nil parts stay as they are.
type Setup struct {
	SABnzbd  *Connection
	Prowlarr *Connection
	Category string
	Reserve  int
}

// Configure changes the connections.
func (s *Service) Configure(_ context.Context, actor domain.Actor, in Setup) error {
	if !actor.Can(domain.Settings) {
		return domain.ErrForbidden
	}
	in.Category = strings.TrimSpace(in.Category)
	if (in.SABnzbd != nil && !config.ValidCategory(in.Category)) || (in.Prowlarr != nil && (in.Reserve < 0 || in.Reserve > 90)) {
		return ErrInvalid
	}
	_, err := s.cfg.UpdateGlobals(func(c *config.Settings) error {
		if in.SABnzbd != nil {
			if err := apply(&c.Downloads.SABnzbd, *in.SABnzbd); err != nil {
				return err
			}
			c.Downloads.Category = in.Category
		}
		if in.Prowlarr != nil {
			if err := apply(&c.Downloads.Prowlarr, *in.Prowlarr); err != nil {
				return err
			}
			c.Downloads.ReservePercent = in.Reserve
		}
		return nil
	})
	if err != nil {
		return err
	}
	if in.SABnzbd != nil {
		s.live.reset()
	}
	if in.Prowlarr != nil {
		s.budget.reset()
	}
	s.queue.Wake()
	return nil
}

// SetSafety changes what may have an effect outside. Only people can do that, and only
// administrators can allow more than before.
func (s *Service) SetSafety(ctx context.Context, actor domain.Actor, v config.SafetySettings) error {
	if actor.Type != domain.ActorUser || !actor.Can(domain.Settings) {
		return domain.ErrForbidden
	}
	changed := false
	_, err := s.cfg.UpdateGlobals(func(c *config.Settings) error {
		if c.Safety.Loosens(v) && !actor.Administrator() {
			return domain.ErrForbidden
		}
		changed = c.Safety != v
		c.Safety = v
		return nil
	})
	if err == nil && changed && s.safetyChanged != nil {
		s.safetyChanged(ctx)
	}
	return err
}

// OnSafety registers what follows a change of the limits. Configure before Run.
func (s *Service) OnSafety(fn func(context.Context)) { s.safetyChanged = fn }

// Safety returns the current limits.
func (s *Service) Safety() config.SafetySettings { return s.cfg.Get().Safety }

// WithMedia lets complete downloads be deleted with their files. SABnzbd itself only
// forgets them.
func (s *Service) WithMedia(f *fileops.Files) *Service {
	s.media = f
	f.OnEnd(s.mediaDeleted)
	return s
}
