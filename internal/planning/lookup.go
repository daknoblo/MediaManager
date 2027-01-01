package planning

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

const (
	maxQuery = 200
	// Answers are kept for a moment, because somebody types, goes back and reads on. Each person
	// has their own: a fast answer would tell others what somebody has looked for.
	lookupKept = 10 * time.Minute
	lookupMost = 30
)

type lookedUp struct {
	query string
	at    time.Time
	found []Found
}

// Lookup finds movies and series at TMDB by any of their names, the most relevant first. It
// costs one request.
func (s *Service) Lookup(ctx context.Context, actor domain.Actor, query string) ([]Found, error) {
	if !actor.Member() {
		return nil, domain.ErrForbidden
	}
	query = strings.Join(strings.Fields(query), " ")
	if query == "" || len([]rune(query)) > maxQuery {
		return nil, ErrInvalid
	}
	if !s.Configured() {
		return nil, ErrNotConfigured
	}
	settings := s.cfg.Get()
	key := settings.TMDB.Language + "\x00" + strings.ToLower(query)
	list, ok := s.recall(actor.UserID, key)
	if !ok {
		ctx, done, err := s.titles.Personal(ctx, actor.UserID, 1)
		if err != nil {
			return nil, err
		}
		defer done()
		results, err := s.clientFor().SearchAny(ctx, query)
		if err != nil {
			return nil, translate(err)
		}
		for _, m := range results {
			kind := media.MediaMovie
			if m.MediaType == "tv" {
				kind = media.MediaSeries
			}
			f := found(m, kind, SortPopular)
			f.Original = m.OriginalTitle + m.OriginalName
			list = append(list, f)
		}
		s.keep(actor.UserID, key, list)
	}
	r, err := s.personalize(ctx, actor, Result{Titles: slices.Clone(list)})
	return r.Titles, err
}

func (s *Service) recall(user int64, query string) ([]Found, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, v := range s.looked[user] {
		if v.query == query && s.now().Sub(v.at) < lookupKept {
			return v.found, true
		}
	}
	return nil, false
}

func (s *Service) keep(user int64, query string, list []Found) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.looked == nil {
		s.looked = map[int64][]lookedUp{}
	}
	old := slices.DeleteFunc(s.looked[user], func(v lookedUp) bool { return v.query == query })
	if len(old) >= lookupMost {
		old = old[1:]
	}
	s.looked[user] = append(old, lookedUp{query, s.now(), list})
	time.AfterFunc(lookupKept, s.forgetLookups)
}

// forgetLookups drops what was looked for a while ago, also of people who do not come back.
func (s *Service) forgetLookups() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for user, list := range s.looked {
		if list = slices.DeleteFunc(list, func(v lookedUp) bool { return s.now().Sub(v.at) >= lookupKept }); len(list) == 0 {
			delete(s.looked, user)
		} else {
			s.looked[user] = list
		}
	}
}
