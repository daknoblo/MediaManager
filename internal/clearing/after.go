package clearing

import (
	"context"
	"slices"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
)

const (
	freshFor  = 3 * 24 * time.Hour  // what a media server has said about the history of somebody
	lastNight = 90 * 24 * time.Hour // a series somebody has watched since then is not over for them
)

// warn finds reasons to think twice. What others want is a single answer for lists, favorites,
// wishes and series they are in the middle of, so that nobody learns which of them it was.
func (s *Service) warn(ctx context.Context, actor domain.Actor, r *Removal) error {
	now := s.Now()
	wanted, err := s.Store.StillWanted(ctx, actor.UserID, now.Add(-lastNight).Format(time.DateOnly))
	if err != nil {
		return err
	}
	mine, err := s.Store.UserStatuses(ctx, actor.UserID)
	if err != nil {
		return err
	}
	kept, err := s.Store.KeptTitles(ctx)
	if err != nil {
		return err
	}
	scores, err := s.Store.TitleScores(ctx)
	if err != nil {
		return err
	}
	// A wish is only told to the person and to those who decide about wishes. For others it is a
	// part of what somebody still wants.
	of := actor.UserID
	if actor.Can(domain.WishApprove) {
		of = 0
	}
	open, err := s.Store.ActiveWishes(ctx, of, domain.WishOpen)
	if err != nil {
		return err
	}
	approved, err := s.Store.ActiveWishes(ctx, of, domain.WishApproved)
	if err != nil {
		return err
	}
	unread, err := s.Store.Unread(ctx, actor.UserID, now.Add(-freshFor))
	if err != nil {
		return err
	}
	owned, err := s.Library.Owned(ctx)
	if err != nil {
		return err
	}
	r.Unread = unread > 0
	for i := range r.Titles {
		t := &r.Titles[i]
		key := t.Key()
		status := mine[key]
		for _, w := range []struct {
			is   bool
			code string
		}{
			{wanted[key], WarnWanted}, {status == domain.StatusPlanned || status == domain.StatusWatching, WarnMine},
			{open[key], WarnOpen}, {approved[key], WarnApproved}, {scores[key].Monitored, WarnTracked}, {kept[key], WarnKept},
		} {
			if w.is {
				t.Warnings = append(t.Warnings, w.code)
			}
		}
		// The list of hidden gaps is for everybody, so a title only administrators know about must
		// not get there. Nobody else would see a gap of it anyway.
		visible, err := s.Files.OfTitle(ctx, domain.AnyoneActor(), t.Kind, t.TMDBID)
		if err != nil {
			return err
		}
		t.Hidable = !media.Own(t.TMDBID) && (owned[key] || len(visible.Rows) > 0)
	}
	return nil
}

func gapOf(t Title) store.HiddenGap {
	return store.HiddenGap{Kind: t.Kind, TMDBID: t.TMDBID, Season: t.Season, Episode: media.AllOf, Name: t.Name}
}

func sameGap(a, b store.HiddenGap) bool {
	return a.Kind == b.Kind && a.TMDBID == b.TMDBID && a.Season == b.Season && a.Episode == b.Episode
}

// hide lets titles not count as gaps, and returns those that did before.
func (s *Service) hide(ctx context.Context, userID int64, plan string, r *Removal, note string) (hid []Title, err error) {
	known, err := s.Store.HiddenGaps(ctx)
	if err != nil {
		return nil, err
	}
	var list []store.HiddenGap
	for i := range r.Titles {
		t := &r.Titles[i]
		gap := gapOf(*t)
		if !t.Hidable || slices.ContainsFunc(known, func(v store.HiddenGap) bool { return sameGap(v, gap) }) {
			continue
		}
		gap.Reason, gap.UserID = note, userID
		t.Hid = true
		list, hid = append(list, gap), append(hid, *t)
	}
	if len(list) == 0 {
		return nil, nil
	}
	if err := s.save(ctx, plan, *r); err != nil {
		return nil, err
	}
	if err := s.Store.HideGaps(ctx, list); err != nil {
		return nil, err
	}
	return hid, s.Library.DropHidden(ctx)
}

// show takes back what hide has done for titles of which nothing was deleted.
func (s *Service) show(ctx context.Context, titles []Title) error {
	known, err := s.Store.HiddenGaps(ctx)
	if err != nil {
		return err
	}
	var ids []int64
	for _, t := range titles {
		for _, v := range known {
			if sameGap(v, gapOf(t)) {
				ids = append(ids, v.ID)
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	_, err = s.Store.ShowGaps(ctx, ids)
	return err
}

// ended follows a plan: what is gone does not count as a gap, and what is not does as before.
func (s *Service) ended(ctx context.Context, p domain.Plan) {
	if p.Kind != domain.PlanTitles {
		return
	}
	// The plan has just ended, so nobody would do this later if the application stops now.
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer stop()
	r, err := s.Removal(ctx, p.ID)
	if err != nil {
		s.Log.Error("what a deletion was about is unknown", "plan", p.ID, "err", err)
		return
	}
	var back []Title
	for _, t := range r.Titles {
		gone := slices.ContainsFunc(p.Steps, func(v domain.Step) bool {
			return v.Kind == domain.StepDelete && v.State == domain.StepDone && v.Note.TitleKind == t.Kind && v.Note.TMDBID == t.TMDBID && (t.Season == media.AllOf || v.Note.Season == t.Season)
		})
		if !gone && t.Hid {
			back = append(back, t)
		}
	}
	s.undo(ctx, p.ID, r, back)
}

// undo takes back that titles were hidden for a plan, and notes that it has nothing to do with
// them any more: what somebody hides from now on is no business of it.
func (s *Service) undo(ctx context.Context, plan string, r Removal, back []Title) {
	if err := s.show(ctx, back); err != nil {
		s.Log.Error("gaps stay hidden although nothing was deleted", "plan", plan, "err", err)
		return
	}
	for i := range r.Titles {
		r.Titles[i].Hid = false
	}
	if err := s.save(ctx, plan, r); err != nil {
		s.Log.Error("the end of a deletion was not noted", "plan", plan, "err", err)
	}
}

// Settle finishes what was interrupted around a plan: titles that were hidden for one that never
// began, or that ended at the same moment as the application.
func (s *Service) Settle(ctx context.Context) error {
	plans, err := s.Store.UnsettledRemovals(ctx)
	if err != nil {
		return err
	}
	for _, id := range plans {
		p, err := s.Store.Plan(ctx, id)
		if err != nil {
			return err
		}
		s.ended(ctx, p)
	}
	return nil
}
