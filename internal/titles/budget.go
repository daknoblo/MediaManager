package titles

import (
	"context"
	"errors"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// Everybody shares the requests to TMDB with scans. One person can cause a
// burst for browsing, then one request per second, and only a few at a time:
// waiting requests of one person would otherwise delay those of all others.
const (
	personalBurst    = 60
	personalParallel = 4
	personalTimeout  = 12 * time.Second
)

// ErrBusy reports that TMDB or the person's own budget needs a break.
var ErrBusy = errors.New("too many requests, try again shortly")

type budgets struct {
	mu     sync.Mutex
	people map[int64]*budget
}

type budget struct {
	rate  *rate.Limiter
	slots chan struct{}
}

func (b *budgets) of(userID int64) *budget {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.people == nil {
		b.people = map[int64]*budget{}
	}
	p := b.people[userID]
	if p == nil {
		p = &budget{rate: rate.NewLimiter(1, personalBurst), slots: make(chan struct{}, personalParallel)}
		b.people[userID] = p
	}
	return p
}

// Spend takes n requests from the budget of one person.
func (s *Service) Spend(userID int64, n int) error {
	if !s.budgets.of(userID).rate.AllowN(time.Now(), n) {
		return ErrBusy
	}
	return nil
}

// Personal takes n requests from the budget of one person and returns the
// context to make them with. The caller has to call done afterwards.
func (s *Service) Personal(ctx context.Context, userID int64, n int) (_ context.Context, done func(), _ error) {
	if err := s.Spend(userID, n); err != nil {
		return nil, nil, err
	}
	slots := s.budgets.of(userID).slots
	ctx, cancel := context.WithTimeout(ctx, personalTimeout)
	select {
	case slots <- struct{}{}:
		return ctx, func() { <-slots; cancel() }, nil
	case <-ctx.Done():
		cancel()
		return nil, nil, ErrBusy
	}
}
