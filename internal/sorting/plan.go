package sorting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/disk"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/tasks"
)

// What to do about files the library has already.
const (
	ClashBoth    = "both"    // keep both
	ClashReplace = "replace" // the old one goes once the new one is there
	ClashDiscard = "discard" // the new one goes
)

// Order is what a person or a program wants to happen with an entry.
type Order struct {
	// Signature is the state of the entry that was shown.
	Signature string
	Folder    int64
	Dir       string
	Files     map[string]FileChoice
	// Clash applies to all files without a choice of their own.
	Clash string
	// Shown are the targets somebody has seen, by the paths of the files. Titles TMDB does not
	// know only go where this says.
	Shown map[string]string
}

// Outcome is what became of an order.
type Outcome struct {
	Plan domain.Plan
	// Reason is set if confirming the plan would change nothing.
	Reason string
	// Started is set if it is being carried out. Otherwise somebody has to confirm it, because
	// files would be deleted, or a title TMDB does not know goes to another place than was shown.
	Started bool
}

func ref(item *store.IntakeItem) string { return strconv.FormatInt(item.ID, 10) }

// Sort plans what an order says. Without deletions it starts at once.
func (s *Service) Sort(ctx context.Context, actor domain.Actor, id int64, o Order) (Outcome, error) {
	if !actor.Can(domain.Sort) {
		return Outcome{}, domain.ErrForbidden
	}
	s.looking.Lock()
	defer s.looking.Unlock()
	item, err := s.visible(ctx, actor, id)
	if err != nil {
		return Outcome{}, err
	}
	if item.State == StateWorking || item.State == StateWaiting || item.State == StateGone {
		return Outcome{}, ErrBusy
	}
	if err := s.current(ctx, &item, o.Signature); err != nil {
		return Outcome{}, err
	}
	old, err := s.outdated(ctx, &item, proposalOf(&item))
	if err != nil {
		return Outcome{}, err
	}
	if old || proposalOf(&item).Parser != naming.Version {
		// It was made before an update, or before somebody said something else on the page of
		// the file. Nobody has seen yet what holds now.
		if err := s.studyAgain(ctx, &item); err != nil {
			return Outcome{}, err
		}
		return Outcome{}, ErrChanged
	}
	p, choice := proposalOf(&item), choiceOf(&item)
	if o.Folder > 0 {
		choice.Folder = o.Folder
	}
	if o.Dir = strings.TrimSpace(o.Dir); o.Dir != "" {
		if !validDir(o.Dir) || (o.Dir != p.Dir && !typedDir(o.Dir)) {
			return Outcome{}, ErrInvalid
		}
		choice.Dir = o.Dir
	}
	for _, f := range p.videos() {
		if c := o.Files[f.Path]; c.Number {
			if !validNumbers(c) {
				return Outcome{}, ErrInvalid
			}
			f.Season, f.Episodes = c.Season, c.Episodes
			// The form also sends back what it was filled in with. For a title that was connected
			// with one of TMDB only the page of the file makes the number certain.
			f.ByPerson = !f.Connected
		}
	}
	if err := s.arrange(ctx, actor, &item, &p, choice); err != nil {
		return Outcome{}, err
	}
	if choice.Folder > 0 && p.Folder != 0 && p.Folder != choice.Folder {
		return Outcome{}, ErrInvalid
	}
	if slices.ContainsFunc(p.videos(), func(f *File) bool { return f.Reason == WhyShared }) {
		return Outcome{}, ErrMixed
	}
	steps, err := s.steps(ctx, actor, &item, p, o)
	if err != nil {
		return Outcome{}, err
	}
	hidden, err := s.sight(ctx)
	if err != nil {
		return Outcome{}, err
	}
	plan, reason, err := s.ops.ProposeAbout(ctx, actor, domain.PlanSort, ref(&item), hidden.secret(&item), steps)
	if err != nil {
		return Outcome{}, planError(err)
	}
	out := Outcome{Plan: plan, Reason: reason}
	if reason != "" {
		return out, s.rememberSteps(ctx, &item, p, steps, actor.Label)
	}
	if plan.Deletes() || slices.ContainsFunc(plan.Steps, func(v domain.Step) bool {
		return media.Own(v.Note.TMDBID) && v.Kind == domain.StepMove && !shown(&item, p, o, v)
	}) {
		return out, nil
	}
	if out.Plan, out.Reason, err = s.ops.Confirm(ctx, actor, plan.ID); err != nil {
		return out, planError(err)
	}
	out.Started = out.Reason == ""
	return out, s.begun(ctx, &item)
}

// shown reports whether somebody has seen where a step puts a file.
func shown(item *store.IntakeItem, p Proposal, o Order, v domain.Step) bool {
	return slices.ContainsFunc(p.Files, func(f File) bool { return source(item, f) == v.Source && o.Shown[f.Path] == v.Target })
}

func validNumbers(c FileChoice) bool {
	return c.Season >= 0 && c.Season <= 9999 && len(c.Episodes) > 0 && len(c.Episodes) <= 200 && !slices.ContainsFunc(c.Episodes, func(n int) bool { return n < 1 || n > 9999 })
}

func planError(err error) error {
	switch {
	case errors.Is(err, fileops.ErrMisplaced):
		return errors.Join(ErrMisplaced, err)
	case errors.Is(err, fileops.ErrStale):
		return errors.Join(ErrChanged, err)
	case errors.Is(err, fileops.ErrPlan):
		return errors.Join(ErrInvalid, err)
	}
	return err
}

// current makes sure that an entry still is what was shown.
func (s *Service) current(ctx context.Context, item *store.IntakeItem, shown string) error {
	if shown != item.Signature {
		return ErrChanged
	}
	at := item.Folder + "/" + item.Name
	var files []Listed
	if item.Directory {
		var err error
		if files, err = s.contents(ctx, at); err != nil {
			return errors.Join(ErrChanged, err)
		}
	} else {
		stamp, exists, err := s.ops.Stamp(ctx, at)
		if err != nil {
			return err
		}
		if exists {
			files = []Listed{{Size: stamp.Size, ModTime: stamp.ModTime}}
		}
	}
	if signature(files) != item.Signature {
		return ErrChanged
	}
	return nil
}

func (s *Service) begun(ctx context.Context, item *store.IntakeItem) error {
	// It may be over already.
	now, err := s.store.IntakeItem(ctx, item.ID)
	if err != nil || now.State == StateDone {
		return err
	}
	open, err := s.store.PlansFor(ctx, domain.PlanSort, ref(item))
	if err != nil {
		return err
	}
	if len(open) == 0 || open[0].State != domain.PlanConfirmed {
		return nil
	}
	item.State, item.Reason = StateWorking, ""
	return s.store.SaveIntake(ctx, item)
}

// ConfirmSorting starts the plan for an entry that was shown, unless it deletes something.
func (s *Service) ConfirmSorting(ctx context.Context, actor domain.Actor, id int64, plan string) (domain.Plan, string, error) {
	p, err := s.store.Plan(ctx, plan)
	if err != nil {
		return domain.Plan{}, "", err
	}
	if p.Kind != domain.PlanSort || p.Ref != strconv.FormatInt(id, 10) || p.Deletes() {
		return domain.Plan{}, "", ErrInvalid
	}
	return s.Confirm(ctx, actor, plan)
}

// Confirm starts a plan somebody was shown.
func (s *Service) Confirm(ctx context.Context, actor domain.Actor, id string) (domain.Plan, string, error) {
	s.looking.Lock()
	defer s.looking.Unlock()
	if planned, err := s.store.Plan(ctx, id); err == nil && planned.Kind == domain.PlanSort && !planned.Renames() {
		if err := s.stillMeant(ctx, planned); err != nil {
			return planned, "", err
		}
	}
	p, reason, err := s.ops.Confirm(ctx, actor, id)
	if err != nil || reason != "" || p.Kind != domain.PlanSort || p.Renames() {
		return p, reason, planError(err)
	}
	n, _ := strconv.ParseInt(p.Ref, 10, 64)
	item, err := s.store.IntakeItem(ctx, n)
	if err != nil {
		return p, "", nil //nolint:nilerr // the plan counts, the entry only shows it
	}
	return p, "", s.begun(ctx, &item)
}

// stillMeant makes sure that nobody has decided something else since a plan was made.
func (s *Service) stillMeant(ctx context.Context, plan domain.Plan) error {
	id, err := strconv.ParseInt(plan.Ref, 10, 64)
	if err != nil {
		return nil //nolint:nilerr // it is not about an entry
	}
	item, err := s.store.IntakeItem(ctx, id)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if item.State == StateKept && item.UpdatedAt.After(plan.CreatedAt) {
		return ErrChanged
	}
	now := proposalOf(&item)
	if choiceOf(&item).At > plan.CreatedAt.UnixMilli() {
		return ErrChanged
	}
	if old, err := s.outdated(ctx, &item, now); err != nil {
		return err
	} else if old {
		return ErrChanged
	}
	folders, err := s.store.Folders(ctx)
	if err != nil {
		return err
	}
	for _, v := range plan.Steps {
		if slices.ContainsFunc(now.Files, func(f File) bool {
			return f.Kind == KindVideo && source(&item, f) == v.Source && (f.TMDBID != v.Note.TMDBID || f.TitleKind != v.Note.TitleKind)
		}) {
			return ErrChanged
		}
		if v.Kind != domain.StepMove || !media.Own(v.Note.TMDBID) {
			continue
		}
		if t, err := s.titles.Lookup(ctx, v.Note.TitleKind, v.Note.TMDBID); err != nil {
			return err
		} else if t == nil || t.TMDBID != v.Note.TMDBID {
			return ErrChanged // it was connected with a title of TMDB
		}
		for _, f := range folders {
			below, ok := strings.CutPrefix(v.Target, f.Path+"/")
			dir, nested := firstDir(below)
			if !ok || !nested {
				continue
			}
			if other, err := s.store.Occupied(ctx, f.ID, dir, v.Note.TitleKind, v.Note.TMDBID); err != nil {
				return err
			} else if other {
				return ErrMixed
			}
		}
	}
	return nil
}

// note says what a file is, for the inventory.
func note(f File) domain.StepNote {
	n := domain.StepNote{TitleKind: f.TitleKind, TMDBID: f.TMDBID, Title: f.Title, Original: f.Original, Year: f.Year, Season: f.Season, Episodes: f.Episodes, ByPerson: f.ByPerson || f.Connected, Guessed: f.Guessed, Unsure: f.Connected || (f.Unsure && !f.ByPerson)}
	if f.Probe == domain.ProbeOK {
		n.Tech = &f.Tech
	}
	return n
}

// noteOfFile says what a file of the library is.
func noteOfFile(f *domain.File) domain.StepNote {
	return domain.StepNote{TitleKind: f.TitleKind, TMDBID: f.TMDBID, Title: f.TitleName, Original: f.TitleOriginal, Year: f.TitleYear, Season: f.Season, Episodes: f.Episodes}
}

func remainder(f File) domain.StepNote {
	if f.Probe != domain.ProbeOK {
		return domain.StepNote{}
	}
	return domain.StepNote{Tech: &f.Tech}
}

func stampOf(l Listed) domain.Stamp { return domain.Stamp{Size: l.Size, ModTime: l.ModTime} }

func stampOfFile(f *domain.File) domain.Stamp {
	return domain.Stamp{Size: f.Size, ModTime: f.ModTime.UnixNano()}
}

// second changes the name of a file a little.
func second(target, mark string) string {
	ext := path.Ext(target)
	return strings.TrimSuffix(target, ext) + " " + mark + ext
}

// steps turns an order into single changes. Videos come first, then what belongs to
// them, then what goes.
func (s *Service) steps(ctx context.Context, actor domain.Actor, item *store.IntakeItem, p Proposal, o Order) ([]domain.Step, error) {
	var steps, last []domain.Step
	placed := map[string]string{} // targets of videos by their path
	by := map[string]int{}        // steps of videos by their path
	add := func(v domain.Step) int {
		steps = append(steps, v)
		return len(steps) - 1
	}
	action := func(f File) string {
		if a := o.Files[f.Path].Action; a != "" {
			return a
		}
		if f.Action == ActionDelete && !actor.Can(domain.Delete) {
			return ActionKeep // only suggested
		}
		return f.Action
	}
	for path := range o.Files {
		if !slices.ContainsFunc(p.Files, func(f File) bool { return f.Path == path }) {
			return nil, ErrChanged
		}
	}
	free := func(target string) (string, error) {
		for n := 2; n < 20; n++ {
			next := second(target, "("+strconv.Itoa(n)+")")
			taken, err := s.ops.Taken(ctx, next)
			if err != nil {
				return "", err
			}
			if taken == "" {
				return next, nil
			}
		}
		return "", ErrInvalid
	}
	for _, f := range p.Files {
		if f.Kind != KindVideo && f.Kind != KindExtra {
			continue
		}
		from := source(item, f)
		clash := o.Files[f.Path].Clash
		if clash == "" {
			clash = o.Clash
		}
		switch action(f) {
		case ActionKeep:
			continue
		case ActionDelete:
			v := domain.Step{Kind: domain.StepDelete, Source: from, Stamp: stampOf(f.Listed), Needs: -1, Note: note(f)}
			last = append(last, v)
			continue
		case ActionMove:
		default:
			return nil, ErrInvalid
		}
		if f.Target == "" || f.Kind == KindExtra {
			return nil, ErrInvalid
		}
		move := domain.Step{Kind: domain.StepMove, Source: from, Target: f.Target, Stamp: stampOf(f.Listed), Needs: -1, Note: note(f)}
		if len(f.Clashes) == 0 {
			by[f.Path] = add(move)
			placed[f.Path] = move.Target
			continue
		}
		same := slices.IndexFunc(f.Clashes, func(c Clash) bool { return c.SameName })
		switch clash {
		case ClashDiscard:
			v := domain.Step{Kind: domain.StepDelete, Source: from, Stamp: stampOf(f.Listed), Needs: -1, Note: note(f)}
			for _, c := range f.Clashes {
				if c.File != nil && c.Covers {
					v.Survivors = append(v.Survivors, domain.Survivor{Path: c.Path, Stamp: stampOfFile(c.File)})
				}
			}
			if len(v.Survivors) == 0 {
				return nil, ErrInvalid // something would be missing, or nobody knows
			}
			last = append(last, v)
		case ClashBoth:
			if same >= 0 {
				next, err := free(f.Target)
				if err != nil {
					return nil, err
				}
				move.Target = next
			}
			by[f.Path] = add(move)
			placed[f.Path] = move.Target
		case ClashReplace:
			if slices.ContainsFunc(f.Clashes, func(c Clash) bool { return c.File == nil || !c.Replaceable }) {
				return nil, ErrInvalid
			}
			if same >= 0 {
				move.Target = second(f.Target, "[new]")
			}
			at := add(move)
			for i, c := range f.Clashes {
				gone := add(domain.Step{Kind: domain.StepDelete, Source: c.Path, Stamp: stampOfFile(c.File), Needs: at, Survivors: []domain.Survivor{{Path: move.Target}}, Note: noteOfFile(c.File)})
				if i == same {
					// The name is free now. Directory and letters stay as they are.
					dir, _ := path.Split(move.Target)
					final := domain.Step{Kind: domain.StepMove, Source: move.Target, Target: dir + path.Base(f.Target), Needs: gone, Note: note(f)}
					last = append(last, final)
				}
			}
			by[f.Path] = at
			placed[f.Path] = f.Target
		default:
			return nil, ErrInvalid
		}
	}
	for _, f := range p.Files {
		if f.Kind == KindVideo || f.Kind == KindExtra {
			continue
		}
		switch action(f) {
		case ActionKeep:
		case ActionDelete:
			last = append(last, domain.Step{Kind: domain.StepDelete, Source: source(item, f), Stamp: stampOf(f.Listed), Needs: -1})
		case ActionMove:
			// Something without a video has no place in the library.
			target := placed[f.Of]
			if f.Kind != KindSidecar || target == "" {
				if o.Files[f.Path].Action == ActionMove {
					return nil, ErrInvalid
				}
				continue
			}
			name := base(item, f)
			if own, video := path.Base(target), path.Base(cmpOr(f.Of, item.Name)); own != video && naming.Belongs(name, video) {
				// If the video got another name, what belongs to it does as well.
				name = strings.TrimSuffix(own, path.Ext(own)) + name[len(strings.TrimSuffix(video, path.Ext(video))):]
			}
			to := path.Dir(target) + "/" + name
			taken, err := s.ops.Taken(ctx, to)
			if err != nil {
				return nil, err
			}
			if taken != "" || slices.ContainsFunc(steps, func(v domain.Step) bool { return strings.EqualFold(v.Target, to) }) {
				continue // it stays where it is, nothing is replaced for a sidecar
			}
			add(domain.Step{Kind: domain.StepMove, Source: source(item, f), Target: to, Stamp: stampOf(f.Listed), Needs: by[f.Of]})
		default:
			return nil, ErrInvalid
		}
	}
	steps = append(steps, last...)
	if len(steps) == 0 {
		return nil, ErrInvalid
	}
	if item.Directory {
		steps = append(steps, domain.Step{Kind: domain.StepTidy, Source: item.Folder + "/" + item.Name, Needs: -1})
	}
	return steps, nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// sortCertain sorts an entry without a person. Every video of it is certain and nothing
// is in the way; what goes does so by a rule and only after all videos have arrived.
func (s *Service) sortCertain(ctx context.Context, item *store.IntakeItem, p Proposal, settings Settings) error {
	var steps, last []domain.Step
	var stays []domain.Survivor
	first, guessed := map[string]int{}, false
	if hidden, err := s.sight(ctx); err != nil || publishes(p, hidden, hidden.secret(item)) {
		return err
	}
	for _, f := range p.videos() {
		if f.Own() || f.Confidence < settings.Threshold || f.Clash || f.Target == "" || f.Reason != "" {
			return nil
		}
		guessed = guessed || f.Guessed
		first[f.Path] = len(steps)
		steps = append(steps, domain.Step{Kind: domain.StepMove, Source: source(item, *f), Target: f.Target, Stamp: stampOf(f.Listed), Needs: -1, Note: note(*f)})
		stays = append(stays, domain.Survivor{Path: f.Target})
	}
	if len(steps) == 0 {
		return nil
	}
	for _, f := range p.Files {
		switch {
		case f.Kind == KindSidecar && f.Action == ActionMove && f.Confidence >= settings.Threshold:
			taken, err := s.ops.Taken(ctx, f.Target)
			if err != nil {
				return &diskError{codeOf(err)}
			}
			if taken == "" {
				steps = append(steps, domain.Step{Kind: domain.StepMove, Source: source(item, f), Target: f.Target, Stamp: stampOf(f.Listed), Needs: first[f.Of]})
			}
		case f.Kind == KindRest && f.Action == ActionDelete && !guessed && settings.AutoDelete && f.Confidence >= settings.Threshold:
			last = append(last, domain.Step{Kind: domain.StepDelete, Source: source(item, f), Stamp: stampOf(f.Listed), Needs: 0, Survivors: slices.Clone(stays), Rule: f.Rule, Note: remainder(f)})
		}
	}
	steps = append(steps, last...)
	if item.Directory {
		steps = append(steps, domain.Step{Kind: domain.StepTidy, Source: item.Folder + "/" + item.Name, Needs: -1})
	}
	system := domain.SystemActor()
	hidden, err := s.sight(ctx)
	if err != nil {
		return err
	}
	plan, reason, err := s.ops.ProposeAbout(ctx, system, domain.PlanSort, ref(item), hidden.secret(item), steps)
	if err == nil && reason == "" {
		_, reason, err = s.ops.Confirm(ctx, system, plan.ID)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, fileops.ErrStale) || errors.Is(err, fileops.ErrPlan) {
		s.logFor(item).Info("an entry could not be sorted by itself", "entry", item.ID, "err", err)
		item.State, item.Reason = StateReview, WhyProblem
		return s.store.SaveIntake(ctx, item)
	}
	if err != nil {
		return err
	}
	if reason != "" {
		return nil
	}
	s.logFor(item).Info("an entry is being sorted", "entry", item.ID, "files", len(steps))
	return s.begun(ctx, item)
}

// ended follows a plan that is over.
func (s *Service) ended(ctx context.Context, p domain.Plan) {
	if slices.ContainsFunc(p.Steps, func(v domain.Step) bool { return v.State == domain.StepDone && v.Kind != domain.StepTidy }) && p.Kind != domain.PlanDownload {
		if err := s.enqueueRescan(ctx); err != nil {
			s.log.Error("media servers will not be asked to read their libraries", "err", err)
		}
	}
	if p.Kind != domain.PlanSort || p.Renames() {
		return
	}
	if err := s.concluded(ctx, p); err != nil {
		s.log.Error("an entry of the intake was not updated", "entry", p.Ref, "err", err)
	}
}

func (s *Service) concluded(ctx context.Context, p domain.Plan) error {
	s.looking.Lock()
	defer s.looking.Unlock()
	id, _ := strconv.ParseInt(p.Ref, 10, 64)
	item, err := s.store.IntakeItem(ctx, id)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	at := item.Folder + "/" + item.Name
	files := []Listed{}
	if item.Directory {
		files, err = s.contents(ctx, at)
	} else if stamp, exists, stampErr := s.ops.Stamp(ctx, at); stampErr != nil {
		err = stampErr
	} else if exists {
		files = append(files, Listed{Size: stamp.Size, ModTime: stamp.ModTime})
	}
	if err != nil && !errors.Is(err, disk.ErrMissing) {
		item.State, item.Signature = StateWaiting, "" // the next look knows more
		return s.store.SaveIntake(ctx, &item)
	}
	if item.Listing, err = json.Marshal(files); err != nil {
		return err
	}
	item.Signature = signature(files)
	switch {
	case p.State != domain.PlanDone:
		// Not tried again by itself.
		item.State, item.Reason = StateReview, WhyProblem
	case len(files) > 0:
		item.State, item.Reason = StateDone, WhyLeftover
	default:
		item.State, item.Reason = StateDone, ""
	}
	if len(files) > 0 {
		folder, err := s.store.Folder(ctx, item.FolderID)
		if err != nil || folder == nil {
			return err
		}
		settings, err := s.Settings(ctx)
		if err != nil {
			return err
		}
		arrivals, err := s.downloads.Arrivals(ctx)
		if err != nil {
			return err
		}
		if next, err := s.study(ctx, *folder, &item, files, arrivals.Of(at), settings, true); err == nil {
			if item.Proposal, err = json.Marshal(next); err != nil {
				return err
			}
		}
	}
	return s.store.SaveIntake(ctx, &item)
}

// Rename settles the title of an entry.
func (s *Service) Rename(ctx context.Context, actor domain.Actor, id int64, kind string, tmdbID int64) error {
	if !actor.Can(domain.Sort) {
		return domain.ErrForbidden
	}
	if (kind != media.MediaMovie && kind != media.MediaSeries) || tmdbID <= 0 {
		return ErrInvalid
	}
	if err := s.titles.Load(ctx, kind, tmdbID); err != nil && !errors.Is(err, inventory.ErrNotConfigured) {
		return err
	}
	t, err := s.titles.Lookup(ctx, kind, tmdbID)
	if err != nil {
		return err
	}
	if t == nil || t.Name == "" {
		return domain.ErrNotFound
	}
	return s.change(ctx, actor, id, func(c *Choice) {
		*c = Choice{Kind: kind, TMDBID: tmdbID, Title: t.Name, Year: t.Year, By: actor.Label}
	})
}

// Forget lets MediaManager decide about the title again.
func (s *Service) Forget(ctx context.Context, actor domain.Actor, id int64) error {
	return s.change(ctx, actor, id, func(c *Choice) { *c = Choice{} })
}

// change stores a choice about an entry and studies it again.
func (s *Service) change(ctx context.Context, actor domain.Actor, id int64, apply func(*Choice)) error {
	if !actor.Can(domain.Sort) {
		return domain.ErrForbidden
	}
	s.looking.Lock()
	defer s.looking.Unlock()
	item, err := s.visible(ctx, actor, id)
	if err != nil {
		return err
	}
	if item.State == StateWorking || item.State == StateGone {
		return ErrBusy
	}
	c := choiceOf(&item)
	apply(&c)
	c.At = time.Now().UnixMilli()
	if item.Choice, err = json.Marshal(c); err != nil {
		return err
	}
	return s.studyAgain(ctx, &item)
}

func (s *Service) studyAgain(ctx context.Context, item *store.IntakeItem) error {
	folder, err := s.store.Folder(ctx, item.FolderID)
	if err != nil || folder == nil {
		return errors.Join(err, domain.ErrNotFound)
	}
	settings, err := s.Settings(ctx)
	if err != nil {
		return err
	}
	settings.Auto = false // whoever chooses the title also says when it starts
	arrivals, err := s.downloads.Arrivals(ctx)
	if err != nil {
		return err
	}
	return s.again(ctx, *folder, item, settings, arrivals)
}

// Keep leaves an entry where it is and does not ask about it any more, or takes that
// back.
func (s *Service) Keep(ctx context.Context, actor domain.Actor, id int64, keep bool) error {
	if !actor.Can(domain.Sort) {
		return domain.ErrForbidden
	}
	if !keep {
		return s.Refresh(ctx, actor, id)
	}
	s.looking.Lock()
	defer s.looking.Unlock()
	item, err := s.visible(ctx, actor, id)
	if err != nil {
		return err
	}
	if item.State == StateWorking || item.State == StateGone {
		return ErrBusy
	}
	item.State, item.Reason = StateKept, ""
	return s.store.SaveIntake(ctx, &item)
}

const mostVersions = 20

// RemoveVersions shows what deleting versions of titles would do. One version that was
// examined has to stay of each, and it has to be there at the moment the others go.
func (s *Service) RemoveVersions(ctx context.Context, actor domain.Actor, ids []int64) (domain.Plan, string, error) {
	if !actor.Can(domain.Delete) {
		return domain.Plan{}, "", domain.ErrForbidden
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) == 0 || len(ids) > mostVersions {
		return domain.Plan{}, "", ErrInvalid
	}
	groups, err := s.files.AllVersions(ctx, actor)
	if err != nil {
		return domain.Plan{}, "", err
	}
	var steps []domain.Step
	left := len(ids)
	for _, g := range groups {
		var gone, stay []*domain.File
		for _, v := range g.Files {
			if slices.Contains(ids, v.File.ID) {
				gone = append(gone, v.File)
			} else if v.File.Confirmed && inventory.Whole(v.File) {
				stay = append(stay, v.File)
			}
		}
		if len(gone) == 0 {
			continue
		}
		left -= len(gone)
		all := len(stay)
		stay = slices.DeleteFunc(stay, naming.Misplaced)
		if slices.ContainsFunc(gone, naming.Misplaced) || (all > 0 && len(stay) == 0) {
			return domain.Plan{}, "", ErrMisplaced
		}
		stay = slices.DeleteFunc(stay, func(v *domain.File) bool {
			return slices.ContainsFunc(gone, func(g *domain.File) bool { return !inventory.Instead(v, g) || inventory.Contradict(v, g) })
		})
		if len(stay) == 0 {
			return domain.Plan{}, "", ErrLast
		}
		var survivors []domain.Survivor
		for _, f := range stay {
			survivors = append(survivors, domain.Survivor{Path: f.Folder + "/" + f.Path, Stamp: stampOfFile(f)})
		}
		for _, f := range gone {
			at := f.Folder + "/" + f.Path
			needs := len(steps)
			steps = append(steps, domain.Step{Kind: domain.StepDelete, Source: at, Stamp: stampOfFile(f), Needs: -1, Survivors: slices.Clone(survivors),
				Note: noteOfFile(f)})
			beside, err := s.beside(ctx, at)
			if err != nil {
				return domain.Plan{}, "", err
			}
			for _, b := range beside {
				b.Needs, b.Survivors = needs, slices.Clone(survivors)
				steps = append(steps, b)
			}
			if strings.Contains(f.Path, "/") {
				steps = append(steps, domain.Step{Kind: domain.StepTidy, Source: path.Dir(at), Needs: needs})
			}
		}
	}
	if left > 0 {
		return domain.Plan{}, "", domain.ErrNotFound // not a version of anything, or not visible
	}
	p, reason, err := s.ops.Propose(ctx, actor, domain.PlanVersions, "", steps)
	return p, reason, planError(err)
}

// beside returns the sidecars that belong to one video only.
func (s *Service) beside(ctx context.Context, video string) ([]domain.Step, error) {
	dir, name := path.Split(video)
	list, err := s.disk.List(ctx, strings.TrimSuffix(dir, "/"))
	if err != nil {
		return nil, err
	}
	var out []domain.Step
	for _, f := range list.Files {
		if !naming.Sidecar(f.Name) || !naming.Belongs(f.Name, name) ||
			slices.ContainsFunc(list.Files, func(o disk.Entry) bool {
				return naming.Video(o.Name) && o.Name != name && naming.Belongs(f.Name, o.Name)
			}) {
			continue
		}
		out = append(out, domain.Step{Kind: domain.StepDelete, Source: dir + f.Name, Stamp: domain.Stamp{Size: f.Size, ModTime: f.ModTime.UnixNano()}})
	}
	return out, nil
}

const rescanAfter = 2 * time.Minute

// enqueueRescan asks media servers a little later, once for everything until then.
func (s *Service) enqueueRescan(ctx context.Context) error {
	settings, err := s.Settings(ctx)
	if err != nil || !settings.Rescan {
		return err
	}
	t, err := s.queue.Task(tasks.Request{Type: TaskRescan})
	if err != nil {
		return err
	}
	t.RunAfter = s.now().Add(rescanAfter)
	_, err = s.store.EnqueueTask(ctx, t)
	s.queue.Wake()
	return err
}

const (
	settingRescanned = "rescannedAt"
	mostTouched      = 200 // from then on it is easier to read everything
	rereadAfter      = 5 * time.Minute
)

func (s *Service) rescanTask(ctx context.Context, _ domain.Task) error {
	settings, err := s.Settings(ctx)
	if err != nil || !settings.Rescan {
		return err
	}
	began := s.now()
	what, err := s.touched(ctx)
	if err != nil {
		return err
	}
	asked, reason, err := s.servers.Rescan(ctx, domain.SystemActor(), what)
	if err != nil {
		return fmt.Errorf("a media server did not accept the scan: %w", err)
	}
	if reason != "" || len(asked) == 0 {
		return nil
	}
	s.log.Info("media servers look at what is new", "servers", len(asked))
	if err := s.store.SetInventorySetting(ctx, settingRescanned, began.UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	// Once they have looked, their view is read again: until then they seem to miss it.
	t, err := s.queue.Task(tasks.Request{Type: TaskReread, Payload: reread{asked}})
	if err != nil {
		return err
	}
	t.RunAfter = s.now().Add(rereadAfter)
	_, err = s.store.EnqueueTask(ctx, t)
	return err
}

type reread struct {
	Servers []string `json:"servers"`
}

func (s *Service) rereadTask(_ context.Context, t domain.Task) error {
	var p reread
	if err := json.Unmarshal(t.Payload, &p); err != nil {
		return tasks.Permanent(err)
	}
	for _, id := range p.Servers {
		if s.reread == nil {
			break
		}
		if err := s.reread(id); err != nil {
			s.log.Info("a media server was not read again", "err", err)
		}
	}
	return nil
}

// touched says for each media server which of its files are different since it was asked
// the last time. It has no answer if the paths there are not known or there are too many.
func (s *Service) touched(ctx context.Context) (func(string) []fileops.Changed, error) {
	raw, err := s.store.InventorySetting(ctx, settingRescanned)
	if err != nil {
		return nil, err
	}
	since, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		since = s.now().Add(-time.Hour)
	}
	list, err := s.store.TouchedSince(ctx, since, mostTouched)
	if err != nil {
		return nil, err
	}
	folders, err := s.store.Folders(ctx)
	if err != nil {
		return nil, err
	}
	return func(server string) []fileops.Changed {
		if len(list) > mostTouched {
			return nil
		}
		places, err := s.files.ServerFolders(ctx, server)
		if err != nil {
			return nil
		}
		var out []fileops.Changed
		for _, v := range list {
			for _, f := range folders {
				inside, ok := strings.CutPrefix(v.Path, f.Path+"/")
				if !ok || !f.Role.Library() {
					continue
				}
				prefix, known := places[f.Path]
				if !known {
					return nil
				}
				out = append(out, fileops.Changed{Path: prefix + "/" + inside, Gone: v.Gone})
			}
		}
		return out
	}, nil
}
