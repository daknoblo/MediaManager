package acquisition

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/connectors/prowlarr"
	"github.com/daknoblo/MediaManager/internal/domain"
)

const (
	budgetAge     = time.Minute // Prowlarr is not asked more often
	indexersIdle  = 5 * time.Minute
	indexersShown = time.Minute

	countedLate = 30 * time.Second // Prowlarr counts a search shortly after it has answered
	countedLost = 5 * time.Minute  // or without an answer, once it has given up itself
)

// IndexerState is an indexer with what it still allows. The numbers come from
// Prowlarr and include the requests of every other program that uses it.
type IndexerState struct {
	prowlarr.Indexer
	Used    prowlarr.Usage
	Blocked time.Time // Prowlarr does not ask it until then
	// open are own searches the numbers do not contain yet, recent those they may not contain.
	open, recent int
}

// Usable reports whether Prowlarr asks the indexer at all.
func (i IndexerState) Usable(now time.Time) bool {
	return i.Enabled && i.Search && !i.Blocked.After(now)
}

// Queries reports whether another search is allowed. A background search leaves
// the reserve alone, and gives way if it is not certain what was counted.
func (i IndexerState) Queries(background bool, reserve int) bool {
	most, used := i.QueryLimit, i.Used.Queries+i.open
	if most == 0 {
		return true
	}
	if background {
		most, used = most*(100-reserve)/100, used+i.recent
	}
	return used+1 <= most
}

// Grabs reports whether another download is allowed.
func (i IndexerState) Grabs() bool { return i.GrabLimit == 0 || i.Used.Grabs+1 <= i.GrabLimit }

// budget is the last known state of Prowlarr.
type budget struct {
	mu      sync.Mutex
	reading sync.Mutex // one reader at a time, others wait for its result
	wake    chan struct{}

	from     config.ServiceSettings
	health   Health
	failures int
	watched  time.Time
	version  string
	warnings int
	list     []IndexerState
	claims   []*claim
}

// claim is a search that was sent to an indexer. Until Prowlarr has certainly counted it,
// its numbers are not the whole truth.
type claim struct {
	indexer  int64
	answered bool
	until    time.Time // zero while there is no answer
}

// claim reserves one search for each of the indexers that still allow it, all in one step,
// so that searches at the same time cannot use the last one twice. settle has to be called
// once it is known whether there was an answer.
func (b *budget) claim(ixs []*IndexerState, background bool, reserve int, now func() time.Time) (allowed []*IndexerState, settle func(answered bool)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var made []*claim
	for _, ix := range ixs {
		for i := range b.list {
			if v := &b.list[i]; v.ID == ix.ID {
				*ix = *v // others can have been faster
				if skip(*ix, background, reserve, now()) == "" {
					v.Used.Queries++
				}
			}
		}
		if skip(*ix, background, reserve, now()) != "" {
			continue
		}
		ix.Used.Queries++
		c := &claim{indexer: ix.ID}
		made, allowed = append(made, c), append(allowed, ix)
	}
	b.claims = append(b.claims, made...)
	return allowed, func(answered bool) {
		b.mu.Lock()
		defer b.mu.Unlock()
		for _, c := range made {
			c.answered, c.until = answered, now().Add(countedLost)
			if answered {
				c.until = now().Add(countedLate)
			}
		}
	}
}

// uncounted adds to fresh numbers what they may lack. since is when they were asked for.
func (b *budget) uncounted(list []IndexerState, since time.Time) {
	b.claims = slices.DeleteFunc(b.claims, func(c *claim) bool { return !c.until.IsZero() && c.until.Before(since) })
	for i := range list {
		for _, c := range b.claims {
			switch {
			case c.indexer != list[i].ID:
			case c.answered:
				list[i].recent++
			default:
				list[i].open++
			}
		}
	}
}

func (b *budget) reset() {
	b.mu.Lock()
	b.from, b.health, b.failures, b.version, b.warnings, b.list = config.ServiceSettings{}, Health{}, 0, "", 0, nil
	b.mu.Unlock()
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

// grabbed notes an own download until Prowlarr is asked again.
func (b *budget) grabbed(id int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.list {
		if b.list[i].ID == id {
			b.list[i].Used.Grabs++
		}
	}
}

func (s *Service) watchIndexers(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-s.budget.wake:
		}
		_, _ = s.budgets(ctx, 0)
		wait := indexersIdle
		s.budget.mu.Lock()
		h := s.budget.health
		if s.now().Sub(s.budget.watched) < 2*indexersShown {
			wait = indexersShown
		}
		s.budget.mu.Unlock()
		if h.Problem != "" {
			wait = max(time.Second, h.Next.Sub(s.now()))
		}
		timer.Stop()
		timer.Reset(wait)
	}
}

// budgets returns all usenet indexers. What is younger than age is good enough.
func (s *Service) budgets(ctx context.Context, age time.Duration) ([]IndexerState, error) {
	b := &s.budget
	b.reading.Lock()
	defer b.reading.Unlock()
	from, now := s.cfg.Get().Downloads.Prowlarr, s.now()
	b.mu.Lock()
	if b.from != from {
		b.from, b.health, b.failures, b.version, b.warnings, b.list = from, Health{}, 0, "", 0, nil
	}
	b.health.Configured = from.Ready()
	if b.health.OK() && now.Sub(b.health.At) < age {
		list := slices.Clone(b.list)
		b.mu.Unlock()
		return list, nil
	}
	b.mu.Unlock()
	if !from.Ready() {
		return nil, errors.Join(ErrNotConfigured, prowlarr.ErrNotConfigured)
	}
	list, version, warnings, err := readBudgets(ctx, s.indexers(from), now)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.from != from {
		return list, err
	}
	if err != nil {
		if ctx.Err() == nil {
			b.failures++
			problem := problemOf(err)
			if b.health.Problem != problem {
				s.log.Warn("Prowlarr is not available", "problem", problem)
			}
			b.health.fail(problem, now, backoff(problem, b.failures))
		}
		return nil, err
	}
	if b.health.Problem != "" {
		s.log.Info("Prowlarr is available again")
	}
	if b.health.Problem != "" || b.health.At.IsZero() {
		defer s.carryOn(ctx)
	}
	b.health.good(now)
	b.uncounted(list, now)
	b.failures, b.list, b.version, b.warnings = 0, list, version, warnings
	return slices.Clone(list), nil
}

func readBudgets(ctx context.Context, p Indexers, now time.Time) (list []IndexerState, version string, warnings int, err error) {
	if version, err = p.Version(ctx); err != nil {
		return nil, "", 0, err
	}
	indexers, err := p.Indexers(ctx)
	if err != nil {
		return nil, "", 0, err
	}
	blocks, err := p.Blocks(ctx)
	if err != nil {
		return nil, "", 0, err
	}
	if warnings, err = p.Warnings(ctx); err != nil {
		return nil, "", 0, err
	}
	usage := map[time.Duration]map[int64]prowlarr.Usage{}
	for _, ix := range indexers {
		if usage[ix.Window] == nil {
			if usage[ix.Window], err = p.Usage(ctx, now.Add(-ix.Window), now.Add(time.Minute)); err != nil {
				return nil, "", 0, err
			}
		}
		list = append(list, IndexerState{Indexer: ix, Used: usage[ix.Window][ix.ID], Blocked: blocks[ix.ID]})
	}
	return list, version, warnings, nil
}

// skip says why an indexer is not asked, or returns an empty string.
func skip(ix IndexerState, background bool, reserve int, now time.Time) string {
	switch {
	case !ix.Usable(now):
		return domain.ProblemNoIndexer
	case !ix.Queries(false, reserve):
		return domain.ProblemQuota
	case !ix.Queries(background, reserve):
		return domain.ProblemReserve
	}
	return ""
}
