package acquisition

import (
	"context"
	"slices"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/wishes"
)

// stage is how far a wish is, as far as it decides whether the search for it is repeated.
// What people see comes from internal/chain.
type stage struct {
	Code    string
	Percent int
	Search  int64 // that found something
}

// Stages of an approved wish.
const (
	StageSearching  = "searching"
	StageFound      = "found" // somebody has to choose
	StageNotFound   = "notFound"
	StageLoading    = "loading"
	StageProcessing = "processing"
	StageLoaded     = "loaded" // waits for being sorted in
	StageProblem    = "problem"
)

const (
	wishAgain    = 20 * time.Hour
	wishesPerRun = 20
	seasonsMost  = 20
)

func (s *Service) wished(ctx context.Context, kind string, id int64, scope domain.Scope) (bool, error) {
	if s.wishes == nil {
		return false, nil
	}
	return s.wishes.Wanted(ctx, kind, id, scope)
}

// wishApproved looks for what was just approved.
func (s *Service) wishApproved(ctx context.Context, w wishes.Stored) {
	if _, ok := s.Configured(); !ok {
		return
	}
	if err := s.searchWish(context.WithoutCancel(ctx), w); err != nil {
		s.log.Error("search for a wish could not be started", "wish", w.ID, "err", err)
	}
}

// searchWish starts background searches for what is missing of a wish.
func (s *Service) searchWish(ctx context.Context, w wishes.Stored) error {
	if w.Title.ReleaseDate > s.now().Format(time.DateOnly) {
		return nil // nobody can have it yet
	}
	for _, scope := range s.scopes(ctx, w) {
		list, err := s.store.SearchesOf(ctx, w.Title.Kind, w.Title.TMDBID)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(list, func(q store.Search) bool {
			return q.Origin != domain.OriginGap && !q.Unsure && q.Scope == scope && q.Purpose == domain.PurposeMissing && !q.Concealed && (q.State.Open() || s.now().Sub(q.CreatedAt) < wishAgain)
		}) {
			continue
		}
		v := store.Search{Title: w.Title, Scope: scope, Purpose: domain.PurposeMissing, Origin: domain.OriginWish}
		if _, _, err := s.store.AddSearch(ctx, v, nil, s.task(TaskSearch, TaskSearchHidden, false, 0, domain.SystemActor())); err != nil {
			return err
		}
	}
	s.queue.Wake()
	return nil
}

// scopes returns the parts of a wish to look for: releases of series come by season.
func (s *Service) scopes(ctx context.Context, w wishes.Stored) []domain.Scope {
	if w.Title.Kind == media.MediaMovie {
		return []domain.Scope{{}}
	}
	if w.Season > 0 {
		return []domain.Scope{{Season: w.Season}}
	}
	t := &w.Title
	if len(t.Seasons) == 0 {
		if stored, err := s.store.Title(ctx, t.Kind, t.TMDBID, store.UseNone); err == nil && stored != nil {
			t = stored
		}
	}
	have, err := s.library.Presence(ctx, t.Kind, t.TMDBID)
	if err != nil {
		s.log.Error("presence of a title unavailable", "err", err)
	}
	var out []domain.Scope
	for _, sn := range t.Seasons {
		if sn.Number > 0 && sn.EpisodeCount > 0 && have.Episodes[sn.Number] < sn.EpisodeCount && (sn.AirDate == "" || sn.AirDate <= s.now().Format(time.DateOnly)) && len(out) < seasonsMost {
			out = append(out, domain.Scope{Season: sn.Number})
		}
	}
	if len(out) == 0 {
		return []domain.Scope{{}}
	}
	return out
}

// searchWishes repeats the search for wishes nothing was found for, the ones that
// waited longest first.
func (s *Service) searchWishes(ctx context.Context) error {
	list, err := s.wishes.Approved(ctx)
	if err != nil {
		return err
	}
	stages, err := s.stages(ctx, stored(list))
	if err != nil {
		return err
	}
	n := 0
	for _, w := range slices.Backward(list) {
		if code := stages[w.ID].Code; code != "" && code != StageNotFound {
			continue
		}
		if w.Title.ReleaseDate > s.now().Format(time.DateOnly) {
			continue // it takes nobody's turn
		}
		if n++; n > wishesPerRun {
			break
		}
		if err := s.searchWish(ctx, w.Wish); err != nil {
			return err
		}
	}
	return nil
}

func stored(list []wishes.Wish) []wishes.Stored {
	out := make([]wishes.Stored, len(list))
	for i, w := range list {
		out[i] = w.Wish
	}
	return out
}

func (s *Service) stages(ctx context.Context, list []wishes.Stored) (map[int64]stage, error) {
	out := map[int64]stage{}
	profile, err := s.files.Profile(ctx, domain.SystemActor())
	if err != nil {
		return nil, err
	}
	for _, w := range list {
		if w.State != domain.WishApproved {
			continue
		}
		scope := domain.Scope{Season: w.Season}
		downloads, err := s.store.DownloadsOf(ctx, w.Title.Kind, w.Title.TMDBID)
		if err != nil {
			return nil, err
		}
		var newest *Download
		for i := range downloads {
			d := &downloads[i]
			// What was started for hidden files must not show.
			if d.Concealed || !overlaps(d.Scope, scope) || d.State == domain.DownloadCancelled || d.State == domain.DownloadGone {
				continue
			}
			if newest == nil || (d.State.Active() && !newest.State.Active()) {
				newest = d
			}
		}
		if newest != nil {
			out[w.ID] = stageOf(*newest)
			continue
		}
		searches, err := s.store.SearchesOf(ctx, w.Title.Kind, w.Title.TMDBID)
		if err != nil {
			return nil, err
		}
		found := stage{}
		for _, q := range searches {
			if q.Origin == domain.OriginGap || q.Concealed || q.Purpose != domain.PurposeMissing || !overlaps(q.Scope, scope) || q.State == domain.SearchCancelled {
				continue
			}
			if q.State.Open() {
				found = stage{Code: StageSearching}
				break
			}
			if found.Code == StageFound {
				continue
			}
			found.Code = StageNotFound
			if q.Found > 0 {
				hits, err := s.store.Hits(ctx, q.ID)
				if err != nil {
					return nil, err
				}
				goal := s.goal(ctx, q, profile, nil)
				if slices.ContainsFunc(hits, func(h store.Hit) bool { return judge(goal, h.Name, h.Size, h.ByID, h.ByTerm).Fits }) {
					found.Code, found.Search = StageFound, q.ID
				}
			}
		}
		if found.Code != "" {
			out[w.ID] = found
		}
	}
	return out, nil
}

func stageOf(d Download) stage {
	switch d.State {
	case domain.DownloadWaiting, domain.DownloadSubmitting, domain.DownloadQueued:
		return stage{Code: StageLoading}
	case domain.DownloadRunning:
		return stage{Code: StageLoading, Percent: d.Percent}
	case domain.DownloadProcessing:
		return stage{Code: StageProcessing}
	case domain.DownloadDone:
		return stage{Code: StageLoaded}
	default:
		return stage{Code: StageProblem}
	}
}
