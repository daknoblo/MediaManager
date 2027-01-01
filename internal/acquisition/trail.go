package acquisition

import (
	"context"
	"encoding/json"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/quality"
	"github.com/daknoblo/MediaManager/internal/releases"
	"github.com/daknoblo/MediaManager/internal/store"
)

// Trail is what was done to get titles, as far as somebody may know about it.
type Trail struct {
	Searches  []Trace  // the newest first
	Downloads []Loaded // active ones and the newest others
	SABnzbd   Health
	Prowlarr  Health
	Preview   bool // loading would only be shown
}

// Trace is a search with what became of it.
type Trace struct {
	store.Search
	Fits   int // releases nothing speaks against, only for the newest search of a part
	Best   *Pick
	Usable bool // young enough to choose from
}

// Pick is the release that fits best, with the reasons.
type Pick struct {
	Name    string // without a password
	Indexer string
	Size    int64
	Reasons []quality.Note
	Hints   []quality.Note
}

// Loaded is a download with its place.
type Loaded struct {
	store.Download
	At     string // below the root of the media folders, empty if it is not there
	Paused bool
}

const (
	trailSearches  = 1000
	trailDownloads = 500
)

// fitting remembers how many releases of a search fit: names never change, but the profile
// and the files they are compared with do.
type fitting struct {
	profile string
	files   uint64
	n       int
	best    *Pick
}

// Trail returns the searches and downloads for one title, or the newest ones of all titles
// if kind is empty. Searches are part of it even for people who may not search: they only
// learn how far it is.
func (s *Service) Trail(ctx context.Context, actor domain.Actor, kind string, id int64) (Trail, error) {
	if !actor.Can(domain.LibraryView) {
		return Trail{}, domain.ErrForbidden
	}
	see, err := s.sight(ctx, actor)
	if err != nil {
		return Trail{}, err
	}
	out := Trail{Preview: s.onlyShown()}
	out.SABnzbd, out.Prowlarr = s.Services()
	searches, err := func() ([]store.Search, error) {
		if kind == "" {
			return s.store.Searches(ctx, trailSearches)
		}
		return s.store.SearchesOf(ctx, kind, id)
	}()
	if err != nil {
		return out, err
	}
	downloads, err := func() ([]store.Download, error) {
		if kind == "" {
			return s.store.Downloads(ctx, trailDownloads)
		}
		return s.store.DownloadsOf(ctx, kind, id)
	}()
	if err != nil {
		return out, err
	}
	paused := map[string]bool{}
	s.live.mu.Lock()
	for _, j := range s.live.queue.Jobs {
		paused[j.ID] = s.live.queue.Paused || j.Status == "paused"
	}
	s.live.mu.Unlock()
	for _, d := range see.visible(downloads) {
		if d.State.Submitted() {
			s.live.watch(s.now()) // somebody wants to know how far it is
		}
		v := Loaded{Download: d, Paused: d.Job != "" && paused[d.Job]}
		v.At, _ = target(s.files.Root(), d.Storage)
		out.Downloads = append(out.Downloads, v)
	}
	type part struct {
		title string
		scope domain.Scope
	}
	seen := map[part]bool{}
	for _, q := range searches {
		if !see.search(q) {
			continue
		}
		t := Trace{Search: q, Usable: s.usable(q)}
		at := part{q.Title.Key(), q.Scope}
		if t.Usable && q.Found > 0 && !seen[at] {
			if t.Fits, t.Best, err = s.fits(ctx, actor, q); err != nil {
				return out, err
			}
		}
		seen[at] = seen[at] || q.State != domain.SearchCancelled
		out.Searches = append(out.Searches, t)
	}
	return out, nil
}

// fits counts the releases of a finished search nothing speaks against, and returns the best.
func (s *Service) fits(ctx context.Context, actor domain.Actor, q store.Search) (int, *Pick, error) {
	profile, err := s.files.Profile(ctx, actor)
	if err != nil {
		return 0, nil, err
	}
	raw, err := json.Marshal(profile)
	if err != nil {
		return 0, nil, err
	}
	now := fitting{profile: string(raw)}
	var have []*domain.File
	if q.Purpose != domain.PurposeMissing {
		view := actor
		if q.Origin == domain.OriginWish || !actor.Administrator() {
			view = domain.AnyoneActor()
		} else {
			now.files++ // what administrators see is something else
		}
		now.files += 2 * s.store.FilesVersion()
		if have, err = s.present(ctx, view, q.Title.Kind, q.Title.TMDBID, q.Scope, q.FileID); err != nil {
			return 0, nil, err
		}
	}
	s.fitted.Lock()
	known, ok := s.fitted.by[q.ID]
	s.fitted.Unlock()
	if ok && known.profile == now.profile && known.files == now.files {
		return known.n, known.best, nil
	}
	hits, err := s.store.Hits(ctx, q.ID)
	if err != nil {
		return 0, nil, err
	}
	goal := s.goal(ctx, q, profile, have)
	var best weighedHit
	for _, h := range hits {
		v := judge(goal, h.Name, h.Size, h.ByID, h.ByTerm)
		if !v.Fits {
			continue
		}
		if now.n++; now.n == 1 || goal.Rank(v, best.Verdict, h.Size, best.Size) < 0 {
			best = weighedHit{h, v}
		}
	}
	if now.n > 0 {
		now.best = &Pick{Indexer: best.Indexer, Size: best.Size, Reasons: best.For, Hints: best.Hints}
		now.best.Name, _ = releases.Password(best.Name)
	}
	s.fitted.Lock()
	defer s.fitted.Unlock()
	if s.fitted.by == nil || len(s.fitted.by) > 4*trailSearches {
		s.fitted.by = map[int64]fitting{}
	}
	s.fitted.by[q.ID] = now
	return now.n, now.best, nil
}
