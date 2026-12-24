package planning

import (
	"context"
	"slices"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
)

// Parts of the calendar.
const (
	ScopeAll     = ""
	ScopeMine    = "mine"
	ScopeLibrary = "library"
)

// CalendarQuery selects what the calendar shows.
type CalendarQuery struct {
	Days  int
	Kind  string // MediaMovie, MediaSeries or empty for both
	Scope string
}

// CalendarDays lists the periods that can be chosen.
var CalendarDays = []int{30, 90, 365}

// Normalize replaces unknown values by defaults.
func (q CalendarQuery) Normalize() CalendarQuery {
	if !slices.Contains(CalendarDays, q.Days) {
		q.Days = 30
	}
	if q.Kind != media.MediaMovie && q.Kind != media.MediaSeries {
		q.Kind = ""
	}
	if q.Scope != ScopeMine && q.Scope != ScopeLibrary {
		q.Scope = ScopeAll
	}
	return q
}

// Event is one entry of the calendar. Episodes of a season that appear on the
// same day form one entry.
type Event struct {
	Date        string
	Kind        string
	TMDBID      int64
	Name        string
	Poster      string
	Season      int
	FirstNumber int
	LastNumber  int
	EpisodeName string // only for a single episode
	Release     string // kind of movie release, may be empty
	Collection  string // connects an unknown movie to the inventory
	Owned       bool
	Status      domain.WatchStatus
}

// Calendar returns coming episodes and movies for the own list and the shared
// inventory, in order of their dates.
func (s *Service) Calendar(ctx context.Context, actor domain.Actor, q CalendarQuery) ([]Event, error) {
	q = q.Normalize()
	if !actor.Member() && (q.Scope != ScopeLibrary || !actor.Approved()) {
		return nil, domain.ErrForbidden
	}
	owned, err := s.library.Owned(ctx)
	if err != nil {
		return nil, err
	}
	person := actor.UserID
	if !actor.Member() {
		person = 0 // the own list must not even show in what is missing
	}
	statuses, err := s.store.UserStatuses(ctx, person)
	if err != nil {
		return nil, err
	}
	var keys []string
	for key := range owned {
		keys = append(keys, key)
	}
	today := s.now()
	rows, err := s.store.Releases(ctx, person, keys, today.Format(time.DateOnly), today.AddDate(0, 0, q.Days).Format(time.DateOnly))
	if err != nil {
		return nil, err
	}
	var out []Event
	for _, r := range rows {
		if (q.Kind != "" && r.Kind != q.Kind) || (q.Scope == ScopeMine && !r.Followed) || (q.Scope == ScopeLibrary && !r.Shared) {
			continue
		}
		if n := len(out); n > 0 && joins(out[n-1], r) {
			last := &out[n-1]
			last.LastNumber = r.Episode
			last.EpisodeName = ""
			continue
		}
		key := media.Key(r.Kind, r.TMDBID)
		out = append(out, Event{Date: r.Date, Kind: r.Kind, TMDBID: r.TMDBID, Name: r.Name, Poster: r.Poster, Season: r.Season,
			FirstNumber: r.Episode, LastNumber: r.Episode, EpisodeName: r.Episodic, Release: r.Release, Collection: r.Collection,
			Owned: owned[key], Status: statuses[key]})
	}
	return out, nil
}

func joins(e Event, r store.Release) bool {
	return e.Season > 0 && e.Kind == r.Kind && e.TMDBID == r.TMDBID && e.Date == r.Date && e.Season == r.Season && r.Episode == e.LastNumber+1
}
