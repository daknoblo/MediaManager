// Package wishes lets people ask for titles and others decide about it. An approved
// wish starts a search, but never a download.
package wishes

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/maintenance"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/planning"
	"github.com/daknoblo/MediaManager/internal/store"
)

const (
	maxNote   = 500 // characters
	listLimit = 300

	settleLimit = 10_000
)

var (
	// ErrInvalid reports input no form of the interface produces.
	ErrInvalid = planning.ErrInvalid
	// ErrOwned reports a wish for something the library already has.
	ErrOwned = errors.New("the library already has it")
	// ErrListFull reports too many open wishes.
	ErrListFull = store.ErrListFull
	// ErrCollect reports a decision that was saved although the title could not be
	// added to the virtual collection.
	ErrCollect = errors.New("the title could not be added to the virtual collection")
)

// Service keeps the wishes of everybody.
type Service struct {
	store    *store.Store
	planning *planning.Service
	library  *library.Service
	log      *slog.Logger
	approved func(context.Context, store.Wish)
}

// New builds the service.
func New(st *store.Store, plan *planning.Service, lib *library.Service, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{store: st, planning: plan, library: lib, log: log}
}

// OnApproved registers what happens after a wish was approved.
func (s *Service) OnApproved(f func(context.Context, Stored)) { s.approved = f }

// Approved returns what was approved and is not complete yet, each wish once. It is
// meant for the application itself.
func (s *Service) Approved(ctx context.Context) ([]Wish, error) {
	list, err := s.store.AllWishes(ctx, domain.WishApproved, listLimit)
	if err != nil {
		return nil, err
	}
	all, err := s.complete(ctx, list)
	if err != nil {
		return nil, err
	}
	seen := map[[2]int64]bool{}
	return slices.DeleteFunc(all, func(w Wish) bool {
		k := [2]int64{w.Title.ID, int64(w.Season)}
		again := seen[k]
		seen[k] = true
		return again || w.Presence == Complete
	}), nil
}

// Wanted reports whether somebody's approved wish covers a part of a title.
func (s *Service) Wanted(ctx context.Context, kind string, id int64, scope domain.Scope) (bool, error) {
	list, err := s.store.AllWishes(ctx, domain.WishApproved, listLimit)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(list, func(w store.Wish) bool {
		return w.Title.Kind == kind && w.Title.TMDBID == id && (w.Season == 0 || scope.All() || w.Season == scope.Season)
	}), nil
}

// How much of what a wish asks for is in the library.
const (
	Missing  = "missing"
	Partial  = "partial"
	Complete = "complete"
)

// presence compares the released episodes of a season, or of all of them for 0,
// with the library.
func presence(t media.Title, p library.Presence, season int) string {
	if !p.Owned {
		return Missing
	}
	have, released := p.Part(t, domain.Scope{Season: season})
	switch {
	case have == 0:
		return Missing
	case have < released:
		return Partial
	default:
		return Complete
	}
}

// fulfilled reports whether nothing is left to wait for, so that nobody has to decide any
// more. A movie has to be there. Of a season or series, every episode has to be there that
// TMDB knows, each by its number, and no further one may be announced for it: otherwise the
// rest would need a second wish. Specials do not count.
func fulfilled(t media.Title, p library.Presence, season int) bool {
	if presence(t, p, season) != Complete {
		return false
	}
	if t.Kind == media.MediaMovie {
		return true
	}
	if next := t.NextEpisode; next != nil && next.Season > 0 && (season == 0 || next.Season <= season) {
		return false
	}
	for _, sn := range t.Seasons {
		if sn.Number == 0 || (season != 0 && sn.Number != season) {
			continue
		}
		if sn.EpisodeCount == 0 {
			return false // announced, but nobody knows yet what it will be
		}
		for _, n := range episodeNumbers(sn) {
			if !p.Numbers[[2]int{sn.Number, n}] {
				return false
			}
		}
	}
	return true
}

// episodeNumbers returns the numbers of the episodes of a season. Some seasons go on counting
// where the one before ended, which only the episodes tell.
func episodeNumbers(sn media.Season) []int {
	var out []int
	for _, e := range sn.Episodes {
		out = append(out, e.Number)
	}
	if len(out) < sn.EpisodeCount {
		out = out[:0]
		for n := range sn.EpisodeCount {
			out = append(out, n+1)
		}
	}
	return out
}

// Settle closes open wishes for what the library has completely by now. What only
// administrators know about does not count: a wish that ends would give it away.
func (s *Service) Settle(ctx context.Context) error {
	list, err := s.store.AllWishes(ctx, domain.WishOpen, settleLimit)
	if err != nil || len(list) == 0 {
		return err
	}
	var ids []int64
	var failed error
	err = s.each(ctx, list, func(w store.Wish, p library.Presence) {
		if w.Title.Kind == media.MediaSeries && presence(w.Title, p, w.Season) == Complete {
			for i, sn := range w.Title.Seasons {
				known, err := s.store.Season(ctx, w.Title.TMDBID, sn.Number)
				if failed = errors.Join(failed, err); known != nil {
					w.Title.Seasons[i].Episodes = known.Episodes
				}
			}
		}
		if fulfilled(w.Title, p, w.Season) {
			ids = append(ids, w.ID)
		}
	})
	err = errors.Join(err, failed)
	if err != nil || len(ids) == 0 {
		return err
	}
	n, err := s.store.FulfilWishes(ctx, ids)
	if n > 0 {
		s.log.Info("open wishes have come true", "wishes", n)
	}
	return err
}

// settleEvery is how often it is looked whether wishes have come true. Without open ones,
// that is a single query.
const settleEvery = time.Minute

// Run closes wishes that have come true, at once and then regularly until ctx is cancelled.
func (s *Service) Run(ctx context.Context, gate *maintenance.Gate) {
	timer := time.NewTicker(settleEvery)
	defer timer.Stop()
	for {
		if release, err := gate.Enter(); err == nil {
			if err := s.Settle(ctx); err != nil && ctx.Err() == nil {
				s.log.Error("open wishes could not be checked", "err", err)
			}
			release()
		}
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
	}
}

// Stored is a wish as it is kept, without what the library knows.
type Stored = store.Wish

// Wish is a wish as its owner sees it.
type Wish struct {
	store.Wish
	Presence string
}

// Create records a wish for a title or one of its seasons.
func (s *Service) Create(ctx context.Context, actor domain.Actor, kind string, id int64, season int, note string) error {
	if !actor.Approved() || !actor.Can(domain.Wish) {
		return domain.ErrForbidden
	}
	note = strings.TrimSpace(note)
	if season < 0 || len([]rune(note)) > maxNote || (kind == media.MediaMovie && season != 0) {
		return ErrInvalid
	}
	t, err := s.planning.Confirm(ctx, actor, kind, id)
	if err != nil {
		return err
	}
	if season > 0 && !slices.ContainsFunc(t.Seasons, func(sn media.Season) bool { return sn.Number == season }) {
		return ErrInvalid
	}
	p, err := s.library.Presence(ctx, kind, id)
	if err != nil {
		return err
	}
	if presence(t, p, season) == Complete {
		return ErrOwned
	}
	return s.store.AddWish(ctx, actor.UserID, t, season, note)
}

func (s *Service) complete(ctx context.Context, list []store.Wish) ([]Wish, error) {
	out := make([]Wish, 0, len(list))
	err := s.each(ctx, list, func(w store.Wish, p library.Presence) { out = append(out, Wish{w, presence(w.Title, p, w.Season)}) })
	return out, err
}

// each tells what everybody may know is there for every wish. Series come with their seasons.
func (s *Service) each(ctx context.Context, list []store.Wish, f func(store.Wish, library.Presence)) error {
	for _, w := range list {
		p, err := s.library.Presence(ctx, w.Title.Kind, w.Title.TMDBID)
		if err != nil {
			return err
		}
		if p.Owned && w.Title.Kind == media.MediaSeries {
			full, err := s.store.Title(ctx, w.Title.Kind, w.Title.TMDBID, store.UseNone)
			if err != nil {
				return err
			}
			if full != nil {
				w.Title = *full
			}
		}
		f(w, p)
	}
	return nil
}

// Mine returns the own wishes, open ones first.
func (s *Service) Mine(ctx context.Context, actor domain.Actor) ([]Wish, error) {
	if !actor.Approved() {
		return nil, domain.ErrForbidden
	}
	list, err := s.store.WishesOf(ctx, actor.UserID, listLimit)
	if err != nil {
		return nil, err
	}
	all, err := s.complete(ctx, list)
	if err != nil || !slices.ContainsFunc(all, func(w Wish) bool { return w.State == domain.WishOpen && w.Presence == Complete }) {
		return all, err
	}
	// It has just arrived. Nobody should read that it is there and still open.
	if err := s.Settle(ctx); err != nil {
		s.log.Error("open wishes could not be checked", "err", err)
		return all, nil
	}
	if list, err = s.store.WishesOf(ctx, actor.UserID, listLimit); err != nil {
		return nil, err
	}
	return s.complete(ctx, list)
}

// MarkSeen notes that the person has seen the decisions about the own wishes, as they were
// shown. What has ended since then stays news.
func (s *Service) MarkSeen(ctx context.Context, actor domain.Actor, shown []Wish) error {
	if !actor.Approved() {
		return domain.ErrForbidden
	}
	var open []int64
	for _, w := range shown {
		if w.State == domain.WishOpen {
			open = append(open, w.ID)
		}
	}
	return s.store.MarkWishesSeen(ctx, actor.UserID, open)
}

// Of returns the own active wishes for a title.
func (s *Service) Of(ctx context.Context, actor domain.Actor, kind string, id int64) ([]store.Wish, error) {
	if !actor.Approved() {
		return nil, domain.ErrForbidden
	}
	list, err := s.store.WishesOf(ctx, actor.UserID, listLimit)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(list, func(w store.Wish) bool {
		return w.Title.Kind != kind || w.Title.TMDBID != id || (w.State != domain.WishOpen && w.State != domain.WishApproved)
	}), nil
}

// Active returns the keys of the titles the person has an open or approved wish for.
func (s *Service) Active(ctx context.Context, actor domain.Actor) (map[string]bool, error) {
	if !actor.Approved() {
		return nil, domain.ErrForbidden
	}
	list, err := s.store.WishesOf(ctx, actor.UserID, listLimit)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, w := range list {
		if w.State == domain.WishOpen || w.State == domain.WishApproved {
			out[w.Title.Key()] = true
		}
	}
	return out, nil
}

// Withdraw takes back an own wish nobody has decided about.
func (s *Service) Withdraw(ctx context.Context, actor domain.Actor, id int64) error {
	if !actor.Approved() {
		return domain.ErrForbidden
	}
	return s.store.WithdrawWish(ctx, actor.UserID, id)
}

// Request is what one or several people wish for.
type Request struct {
	Wishes   []store.Wish // for the same thing, oldest first
	Presence string
	Tracked  bool // on the virtual collection
}

// First is the wish a decision refers to.
func (r Request) First() store.Wish { return r.Wishes[0] }

// Requests returns the wishes of everybody in one state. Wishes for the same
// thing form one request while they are open.
func (s *Service) Requests(ctx context.Context, actor domain.Actor, state domain.WishState) ([]Request, error) {
	if !actor.Can(domain.WishApprove) {
		return nil, domain.ErrForbidden
	}
	switch state {
	case domain.WishOpen, domain.WishApproved, domain.WishRejected, domain.WishFulfilled:
	default:
		return nil, ErrInvalid
	}
	list, err := s.store.AllWishes(ctx, state, listLimit)
	if err != nil {
		return nil, err
	}
	wishes, err := s.complete(ctx, list)
	if err != nil {
		return nil, err
	}
	var out []Request
	for _, w := range wishes {
		i := slices.IndexFunc(out, func(r Request) bool {
			return state == domain.WishOpen && r.First().Title.ID == w.Title.ID && r.First().Season == w.Season
		})
		if i >= 0 {
			out[i].Wishes = append(out[i].Wishes, w.Wish)
			continue
		}
		out = append(out, Request{Wishes: []store.Wish{w.Wish}, Presence: w.Presence, Tracked: w.Title.Monitored})
	}
	return out, nil
}

// Decide approves or rejects a wish and all open ones for the same thing. With
// collect set, the title is also added to the virtual collection.
func (s *Service) Decide(ctx context.Context, actor domain.Actor, id int64, approve bool, answer string, collect bool) error {
	if !actor.Approved() || !actor.Can(domain.WishApprove) {
		return domain.ErrForbidden
	}
	answer = strings.TrimSpace(answer)
	if len([]rune(answer)) > maxNote {
		return ErrInvalid
	}
	w, err := s.store.WishByID(ctx, id)
	if err != nil {
		return err
	}
	state := domain.WishRejected
	if approve {
		state = domain.WishApproved
	}
	if err := s.store.DecideWish(ctx, id, actor.UserID, state, answer); err != nil {
		return err
	}
	if approve && s.approved != nil {
		s.approved(ctx, w)
	}
	if !approve || !collect || !actor.Can(domain.Download) || w.Title.Monitored {
		return nil
	}
	kind := media.Movie
	if w.Title.Kind == media.MediaSeries {
		kind = media.Series
	}
	if _, err := s.library.Track(ctx, actor, kind, w.Title.TMDBID); err != nil {
		s.log.Warn("approved title could not be added to the virtual collection", "wish", id, "err", err)
		return ErrCollect
	}
	return nil
}

// Counts are numbers for the menu and the start page.
type Counts struct {
	Open   int // wishes waiting for the acting person to decide
	Unseen int // decisions about own wishes
}

// Counts returns what is new for the acting person.
func (s *Service) Counts(ctx context.Context, actor domain.Actor) (Counts, error) {
	var c Counts
	var err error
	if actor.Can(domain.WishApprove) {
		if c.Open, err = s.store.CountOpenWishes(ctx); err != nil {
			return c, err
		}
	}
	if actor.Approved() {
		c.Unseen, err = s.store.CountUnseenWishes(ctx, actor.UserID)
	}
	return c, err
}
