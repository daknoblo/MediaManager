package fileops

import (
	"context"
	"errors"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/disk"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/naming"
)

// ErrBusy reports a title something else is going on with.
var ErrBusy = errors.New("something else is going on with the title")

const (
	titlesAge = 10 * time.Minute // to confirm a plan for whole titles
	titlesGap = time.Hour        // such a plan can have been interrupted, or it ends
	deepest   = 12
)

// Guard derives a plan for whole titles once more from what is there now. It returns why the
// plan must not go on, or nothing if everything that is still to go would be in it again.
type Guard func(ctx context.Context, actor domain.Actor, p domain.Plan) (why string, err error)

// GuardTitles sets who knows what belongs to a title. Without it no such plan is accepted.
func (f *Files) GuardTitles(g Guard) { f.guard = g }

// ConfirmTitles is Confirm for a plan that deletes whole titles. Whoever calls it has made sure
// that the person has typed what was asked for.
func (f *Files) ConfirmTitles(ctx context.Context, actor domain.Actor, id string) (domain.Plan, string, error) {
	return f.confirm(ctx, actor, id, true)
}

// titlesAsShown looks whether a plan for whole titles is still true, before it is confirmed.
func (f *Files) titlesAsShown(ctx context.Context, actor domain.Actor, p domain.Plan) error {
	if f.guard == nil {
		return ErrPlan
	}
	why, err := f.guard(ctx, actor, p)
	switch {
	case err != nil:
		return err
	case why == domain.StopBusy:
		return ErrBusy
	case why != "":
		return ErrStale
	}
	for _, s := range p.Steps {
		if s.Kind != domain.StepDelete {
			continue
		}
		now, err := f.drive.look(ctx, s.Source)
		if err != nil {
			return err
		}
		if !now.regular || now.size != s.Stamp.Size || now.modTime != s.Stamp.ModTime {
			return ErrStale
		}
	}
	return nil
}

// titlesReady decides whether a confirmed plan for whole titles may begin or go on with what is
// left of it. Every single file is compared before the first one goes: if one of them is not
// as shown, all stay. bad is that file, or -1.
func (f *Files) titlesReady(ctx context.Context, p domain.Plan, actor domain.Actor, lost bool) (why string, bad int, err error) {
	latest := p.ConfirmedAt
	pending := false
	for _, s := range p.Steps {
		if s.FinishedAt.After(latest) {
			latest = s.FinishedAt
		}
		pending = pending || ((s.State == domain.StepPlanned || s.State == domain.StepWorking) && s.Kind == domain.StepDelete)
	}
	if !pending {
		return "", -1, nil
	}
	if lost {
		return domain.StopRights, -1, nil
	}
	reason, err := f.Decide(ctx, actor, DeleteTitle)
	switch {
	case errors.Is(err, domain.ErrForbidden):
		return domain.StopRights, -1, nil
	case err != nil:
		return "", -1, err
	case reason == ReadOnly:
		return domain.StopReadOnly, -1, nil
	case reason != "":
		return domain.StopWhatIf, -1, nil
	case f.now().Sub(latest) > titlesGap || f.now().Before(p.ConfirmedAt.Add(-titlesGap)):
		return domain.StopExpired, -1, nil
	case f.guard == nil:
		return domain.StopRule, -1, nil
	}
	if why, err = f.guard(ctx, actor, p); why != "" || err != nil {
		return why, -1, err
	}
	r := &runner{d: f.drive, settle: f.settle}
	for i, s := range p.Steps {
		if s.State != domain.StepPlanned || s.Kind != domain.StepDelete {
			continue
		}
		at, _, err := r.at(ctx, s.Source, s.Stamp, false)
		if err != nil {
			err = problemOf(err)
			var no stop
			if errors.As(err, &no) {
				return string(no), i, nil
			}
			return "", -1, err
		}
		switch at {
		case absent:
			return domain.StopGone, i, nil
		case other:
			return domain.StopChanged, i, nil
		}
	}
	return "", -1, nil
}

// titleFile checks once more, whatever led to a plan for whole titles, that a file belongs to
// one of them: a video has to be certain in the inventory, and everything else has to go
// with such a video by its name and place.
func (f *Files) titleFile(ctx context.Context, folders []domain.Folder, p domain.Plan, s domain.Step) (why string, err error) {
	h := home(folders, s.Source)
	if s.Rule != "" || len(s.Survivors) > 0 || h == nil || !h.Role.Library() {
		return domain.StopPlace, nil
	}
	if s.Kind == domain.StepTidy {
		return "", nil
	}
	main := func(s domain.Step) bool {
		return naming.Video(path.Base(s.Source)) && naming.Parse(h.Role, strings.TrimPrefix(s.Source, h.Path+"/")).Kind.Main()
	}
	if main(s) {
		v, err := f.store.FileAt(ctx, s.Source)
		if err != nil {
			return "", err
		}
		if v == nil || !v.Confirmed || s.Needs >= 0 || s.Note.TMDBID == 0 || !v.Match.Assigned() || naming.Misplaced(v) || changedSince(v, s.Note, false) {
			return domain.StopTitle, nil
		}
		return "", nil
	}
	if s.Needs < 0 || s.Needs >= len(p.Steps) {
		return domain.StopPlace, nil
	}
	video := p.Steps[s.Needs]
	if video.Kind != domain.StepDelete || !main(video) || !strings.HasPrefix(video.Source, h.Path+"/") {
		return domain.StopPlace, nil
	}
	if naming.Video(path.Base(s.Source)) {
		// Whatever its name sounds like, it can have been assigned to something.
		if v, err := f.store.FileAt(ctx, s.Source); err != nil {
			return "", err
		} else if v != nil && v.Match.Assigned() {
			return domain.StopTitle, nil
		}
	}
	if naming.Companion(s.Source, video.Source) {
		return "", nil
	}
	dir := naming.Place(video.Note.TitleKind, strings.TrimPrefix(video.Source, h.Path+"/"))
	rest, inside := strings.CutPrefix(s.Source, h.Path+"/"+dir+"/")
	if dir == "" || !inside || (!naming.Artwork(path.Base(s.Source)) && !bonus(rest)) {
		return domain.StopPlace, nil
	}
	return "", nil
}

// bonus reports whether a video is an extra of a title or of one of its seasons. at is below the
// directory of the title.
func bonus(at string) bool {
	if dir, rest, ok := strings.Cut(at, "/"); ok {
		if _, seasonal := naming.Season(dir); seasonal {
			return naming.Bonus(rest)
		}
	}
	return naming.Bonus(at)
}

// alone reports whether nothing is left that could be a movie or an episode where a file lies
// that belongs to a whole directory: something else may still need it. An extra may stay beside
// other extras.
func (r *runner) alone(ctx context.Context, h domain.Folder, s, video domain.Step) (bool, error) {
	home := h.Path + "/" + naming.Place(video.Note.TitleKind, strings.TrimPrefix(video.Source, h.Path+"/")) + "/"
	extra := naming.Video(path.Base(s.Source))
	var free func(at string, depth int) (bool, error)
	free = func(at string, depth int) (bool, error) {
		names, err := r.d.list(ctx, at)
		if errors.Is(err, disk.ErrMissing) {
			return true, r.d.mounted(ctx)
		}
		if err != nil || depth > deepest {
			return false, err
		}
		for _, name := range names {
			below := at + "/" + name
			if naming.Content(name) && (!extra || !bonus(strings.TrimPrefix(below, home))) {
				return false, nil
			}
			if Own(name) {
				return false, nil // something is going on there
			}
			f, err := r.d.look(ctx, below)
			if err != nil {
				return false, err
			}
			if f.dir {
				if ok, err := free(below, depth+1); !ok || err != nil {
					return ok, err
				}
			}
		}
		return true, nil
	}
	for _, at := range slices.Compact([]string{path.Dir(s.Source), path.Dir(video.Source)}) {
		if ok, err := free(at, 0); !ok || err != nil {
			return ok, err
		}
	}
	return true, nil
}

// titleStep carries out one step of a plan for whole titles. Unlike others such a plan never
// waits for the preview mode or a permission to come back: it ends, and a file that was about
// to go gets its name back. It reports whether the plan may go on.
func (f *Files) titleStep(ctx context.Context, p domain.Plan, s *domain.Step, actor domain.Actor, lost bool, veto string) (again bool, err error) {
	begun := s.State == domain.StepWorking && s.Phase != ""
	if veto == "" {
		reason, err := "", error(domain.ErrForbidden)
		if !lost {
			reason, err = f.Decide(ctx, actor, DeleteTitle)
		}
		switch {
		case errors.Is(err, domain.ErrForbidden):
			veto = domain.StopRights
		case err != nil:
			return false, err
		case reason == ReadOnly:
			veto = domain.StopReadOnly
		case reason != "":
			veto = domain.StopWhatIf
		}
	}
	if s.Kind == domain.StepTidy {
		// Only what this plan has emptied, whatever else has become of it.
		if !slices.ContainsFunc(p.Steps, func(o domain.Step) bool {
			return o.Kind == domain.StepDelete && o.State == domain.StepDone && strings.HasPrefix(o.Source, s.Source+"/")
		}) {
			return true, f.finish(ctx, p, s, stop(domain.StopNeeds))
		}
		if veto == domain.StopWhole {
			veto = "" // empty is empty
		}
	}
	if veto != "" && !begun {
		return false, f.finish(ctx, p, s, stop(veto))
	}
	if begun && f.ReadOnly(ctx) {
		return false, f.halt(ctx, p, domain.StopReadOnly, previewIn) // it cannot even be given back
	}
	outcome := f.step(ctx, p, s, actor, begun, veto)
	var w wait
	switch {
	case ctx.Err() != nil:
		return false, ctx.Err()
	case errors.As(outcome, &w):
		f.log.Warn("the media do not answer, deleting a title waits", "plan", p.ID, "step", s.Seq, "err", w.err)
		return false, f.halt(ctx, p, domain.StopOffline, offlineIn)
	}
	if err := f.finish(ctx, p, s, outcome); err != nil {
		return false, err
	}
	return s.State == domain.StepDone, nil
}
