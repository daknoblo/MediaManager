package fileops

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/daknoblo/MediaManager/internal/audit"
	"github.com/daknoblo/MediaManager/internal/disk"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/tasks"
)

// Reasons a plan is refused.
var (
	// ErrPlan reports steps that make no sense or that this package does not allow.
	ErrPlan = errors.New("the plan is not possible")
	// ErrStale reports a plan that is too old, used before, or not true any more.
	ErrStale = errors.New("the plan is out of date")
	// ErrMisplaced reports a deletion because of a file nobody knows the title of: it lies in
	// the directory of another one than a person has assigned it to.
	ErrMisplaced = errors.New("a file lies in the directory of another title")
)

// TaskFiles is the type of the tasks that carry out plans. The list of tasks would tell
// everybody about them, so they are private; their own pages show them.
const TaskFiles = "files.change"

const (
	filesLane = "changes"
	planAge   = 15 * time.Minute
	planMost  = 2000
	offlineIn = time.Minute
	// strandedFor is how long a deletion waits for a drive that went away in the middle. If it
	// comes back later, the next scan finds the file, and a person can give it back. See Strays.
	strandedFor = 24 * time.Hour
	previewIn   = 5 * time.Minute
)

// Files changes media files. Everything goes through plans: a plan is shown, confirmed
// once and then carried out step by step, each written down before it begins.
type Files struct {
	ops   *Service
	store *store.Store
	drive *drive
	queue *tasks.Queue
	audit *audit.Log
	log   *slog.Logger
	now   func() time.Time
	// settle is only changed in tests, see runner and OnFastDrive.
	settle time.Duration

	mu     sync.Mutex // one plan at a time
	guard  Guard
	done   []func(context.Context, domain.Plan, domain.Step)
	ended  []func(context.Context, domain.Plan)
	mounts struct {
		sync.Mutex
		at       time.Time
		readOnly bool
	}
}

// NewFiles builds the service for everything below root and registers its task.
func NewFiles(ops *Service, st *store.Store, root string, queue *tasks.Queue, trail *audit.Log, log *slog.Logger) *Files {
	if log == nil {
		log = slog.Default()
	}
	f := &Files{ops: ops, store: st, drive: newDrive(root), queue: queue, audit: trail, log: log, now: time.Now, settle: 2 * time.Second}
	// Repeating is safe: a step goes on from what was written down and what is there.
	queue.Handle(TaskFiles, tasks.Handler{Lane: filesLane, MaxAttempts: 5, Private: true, Run: f.task})
	return f
}

// OnFastDrive leaves out the time a network drive needs to forget what a directory looked like.
// It is for tests on a local drive.
func (f *Files) OnFastDrive() *Files {
	f.settle = 0
	return f
}

// OnDone registers what follows a finished step. It can be called twice for the same
// step if the application ends in between.
func (f *Files) OnDone(fn func(context.Context, domain.Plan, domain.Step)) {
	f.done = append(f.done, fn)
}

// OnEnd registers what follows a finished plan.
func (f *Files) OnEnd(fn func(context.Context, domain.Plan)) { f.ended = append(f.ended, fn) }

// ReadOnly reports whether the media are mounted for reading only. It looks at how they
// are mounted and tries nothing.
func (f *Files) ReadOnly(ctx context.Context) bool {
	f.mounts.Lock()
	defer f.mounts.Unlock()
	if !f.mounts.at.IsZero() && f.now().Sub(f.mounts.at) < 30*time.Second {
		return f.mounts.readOnly
	}
	ro, err := readOnce(ctx, f.drive, "mount", ".", f.drive.mountedReadOnly)
	if err != nil {
		return f.mounts.readOnly // whoever tries to change something learns the truth
	}
	f.mounts.at, f.mounts.readOnly = f.now(), ro
	return ro
}

// Decide is Service.Decide for media files: they can be mounted for reading only.
func (f *Files) Decide(ctx context.Context, actor domain.Actor, a Action) (reason string, err error) {
	reason, err = f.ops.Decide(actor, a)
	if err == nil && f.ReadOnly(ctx) {
		return ReadOnly, nil // says more than the preview mode
	}
	return reason, err
}

func action(k domain.StepKind) Action {
	if k == domain.StepDelete {
		return DeleteFile
	}
	return MoveFile
}

// decide returns what applies to a whole plan.
func (f *Files) decide(ctx context.Context, actor domain.Actor, p domain.Plan) (string, error) {
	if p.Kind == domain.PlanTitles {
		return f.Decide(ctx, actor, DeleteTitle)
	}
	first := ""
	for _, a := range []Action{MoveFile, DeleteFile} {
		if !slices.ContainsFunc(p.Steps, func(s domain.Step) bool { return s.Kind != domain.StepTidy && action(s.Kind) == a }) {
			continue
		}
		reason, err := f.Decide(ctx, actor, a)
		if err != nil {
			return "", err
		}
		if first == "" {
			first = reason
		}
	}
	return first, nil
}

// Stamp looks at a file the way a plan does. exists is false if there is no such file.
func (f *Files) Stamp(ctx context.Context, at string) (stamp domain.Stamp, exists bool, err error) {
	info, print, err := f.drive.printed(ctx, at)
	return domain.Stamp{Size: info.size, ModTime: info.modTime, Print: print}, info.exists && info.regular, err
}

// Taken returns the name at the target's place that would be taken for it, or nothing.
func (f *Files) Taken(ctx context.Context, target string) (string, error) {
	dir, name := split(target)
	return f.drive.find(ctx, dir, name)
}

// inside reports whether a path is below a folder. Drives that do not tell upper from
// lower case must not open a way around.
func inside(at, folder string) bool {
	return strings.HasPrefix(strings.ToLower(at), strings.ToLower(folder)+"/")
}

// home returns the folder a path is in.
func home(folders []domain.Folder, at string) *domain.Folder {
	for i, f := range folders {
		if inside(at, f.Path) {
			return &folders[i]
		}
	}
	return nil
}

// within reports whether a place is in the library already.
func within(folders []domain.Folder, at string) bool {
	h := home(folders, at)
	return h != nil && h.Role.Library()
}

// where checks that a step stays where it is allowed to, whoever asks for it.
func where(folders []domain.Folder, actor domain.Actor, p domain.Plan, s domain.Step) (target *domain.Folder, err error) {
	places := []string{s.Source}
	if s.Kind == domain.StepMove {
		places = append(places, s.Target)
	}
	var homes []*domain.Folder
	for _, at := range places {
		if !disk.Valid(at) {
			return nil, ErrPlan
		}
		h := home(folders, at)
		if h == nil || h.Role == domain.RoleOther || (h.AdminOnly && !actor.Administrator()) {
			return nil, ErrPlan
		}
		// The spelling has to be the one that was chosen, or paths would not agree later.
		if !strings.HasPrefix(at, h.Path+"/") {
			return nil, ErrPlan
		}
		homes = append(homes, h)
	}
	for _, at := range places {
		for part := range strings.SplitSeq(at, "/") {
			if Own(part) {
				return nil, ErrPlan
			}
		}
	}
	if p.Kind == domain.PlanTitles && (s.Kind == domain.StepMove || !homes[0].Role.Library() || s.Rule != "" || len(s.Survivors) > 0) {
		return nil, ErrPlan
	}
	switch s.Kind {
	case domain.StepMove:
		// Into the library, or another name in the same directory of it.
		from, name := split(s.Source)
		to, fresh := split(s.Target)
		if !homes[1].Role.Library() || s.Source == s.Target {
			return nil, ErrPlan
		}
		// Or, if a person gives the directory of a title another name, under the same name into
		// another directory of the same media folder.
		renamed := p.Renames() && actor.Type != domain.ActorSystem && homes[0].ID == homes[1].ID && name == fresh
		if homes[0].Role != domain.RoleDownload && from != to && !renamed {
			return nil, ErrPlan
		}
		return homes[1], nil
	case domain.StepDelete:
		if homes[0].Role.Library() && len(s.Survivors) == 0 && p.Kind != domain.PlanTitles {
			return nil, ErrPlan // nothing disappears from the library without a replacement, unless a person deletes the title
		}
	case domain.StepTidy:
	default:
		return nil, ErrPlan
	}
	return homes[0], nil
}

// automatic checks once more what the application may delete by itself. Whatever led to
// the plan, a movie or an episode never passes here: the name has to say that the file
// is a remainder, and what it came with has to be in the library by then.
func automatic(actor domain.Actor, s domain.Step, folder *domain.Folder) bool {
	if actor.Type != domain.ActorSystem {
		return s.Rule == ""
	}
	if s.Kind != domain.StepDelete {
		return true
	}
	if s.Rule == "" || folder.Role != domain.RoleDownload || s.Needs < 0 || len(s.Survivors) == 0 ||
		s.Rule != naming.Remainder(strings.TrimPrefix(s.Source, folder.Path+"/"), s.Stamp.Size) {
		return false
	}
	return !slices.ContainsFunc(s.Survivors, func(v domain.Survivor) bool {
		return !v.Moved || !naming.Video(v.Path) || (s.Rule == naming.RestSample && s.Stamp.Size > v.Stamp.Size/10)
	})
}

// remains reports whether something that goes without a person came with a video of the
// same plan: it lies next to it, in a directory that is named like it. A folder with the
// downloads of a whole category is none.
func remains(steps []domain.Step, s domain.Step) bool {
	if s.Rule == naming.RestSample && (s.Note.Tech == nil || s.Note.Tech.Duration <= 0 || s.Note.Tech.Duration >= naming.LongestSample) {
		return false // only its length tells a sample from an episode
	}
	return slices.ContainsFunc(steps, func(o domain.Step) bool {
		return o.Kind == domain.StepMove && naming.Video(o.Source) && naming.Beside(s.Source, o.Source) && naming.Named(o.Source, o.Note.Title)
	})
}

// disputed reports whether a file would go because of one that is from another year, as the
// names say. A movie and its remake are no versions of each other, whatever they were
// taken for. A file that was moved is asked for the names it had before as well, whenever
// that was.
func disputed(folders []domain.Folder, origins store.Origins, steps []domain.Step, s domain.Step) bool {
	if s.Kind != domain.StepDelete || s.Rule != "" {
		return false
	}
	source, note, stamp := s.Source, s.Note, s.Stamp
	if s.Needs >= 0 && !naming.Video(source) && steps[s.Needs].Kind == domain.StepDelete {
		source, note, stamp = steps[s.Needs].Source, steps[s.Needs].Note, steps[s.Needs].Stamp // it goes because its video does
	}
	foreign := func(places []string) bool {
		return slices.ContainsFunc(places, func(at string) bool {
			if h := home(folders, at); h != nil {
				at = strings.TrimPrefix(at, h.Path+"/")
			}
			return naming.Foreign(at, note.Year, note.Title, note.Original)
		})
	}
	of := func(at string, stamp domain.Stamp) []string {
		var out []string
		for _, was := range origins.Of(at, stamp.Size, stamp.ModTime) {
			if h := home(folders, was); h != nil {
				was = strings.TrimPrefix(was, h.Path+"/") // the name of a download folder says nothing
			}
			out = append(out, was)
		}
		return out
	}
	// What a download folder is called says nothing about what is in it.
	below := func(at string) string {
		if h := home(folders, at); h != nil && !h.Role.Library() {
			return strings.TrimPrefix(at, h.Path+"/")
		}
		return at
	}
	// In the library only what the inventory reads from a name counts.
	cut := func(places []string) string {
		for _, at := range places {
			found := ""
			if h := home(folders, at); h != nil && h.Role.Library() {
				found = naming.Parse(h.Role, strings.TrimPrefix(at, h.Path+"/")).Edition
			} else {
				found = naming.Cut(at)
			}
			if found != "" {
				return found
			}
		}
		return ""
	}
	goes := append([]string{below(source)}, of(source, stamp)...)
	return slices.ContainsFunc(s.Survivors, func(v domain.Survivor) bool {
		stays := append([]string{v.Path}, of(v.Path, v.Stamp)...)
		for _, o := range steps {
			if o.Kind == domain.StepMove && strings.EqualFold(o.Target, v.Path) {
				stays = append(append(stays, below(o.Source)), of(o.Source, o.Stamp)...)
			}
		}
		return naming.Apart(goes, stays) || foreign(goes) != foreign(stays) || cut(goes) != cut(stays)
	})
}

// misplaced reports whether a file would go, or another one in its favour, although it was put
// into the directory of another title after a person had said what it is.
func (f *Files) misplaced(ctx context.Context, steps []domain.Step, s domain.Step) (bool, error) {
	if s.Kind != domain.StepDelete || s.Rule != "" {
		return false, nil
	}
	at, about := s.Source, s.Note
	if s.Needs >= 0 && !naming.Video(s.Source) && steps[s.Needs].Kind == domain.StepDelete {
		at, about = steps[s.Needs].Source, steps[s.Needs].Note // it goes because its video does
	}
	v, err := f.store.FileAt(ctx, at)
	if err != nil {
		return false, err
	}
	if v != nil && (naming.Misplaced(v) || changedSince(v, about, false)) {
		return true, nil
	}
	var same []*domain.File
	if v != nil && v.Role.Library() && v.Match.Assigned() {
		same = append(same, v)
	}
	for _, other := range s.Survivors {
		v, err := f.store.FileAt(ctx, other.Path)
		if err != nil {
			return false, err
		}
		if v != nil && (naming.Misplaced(v) || changedSince(v, about, true)) {
			return true, nil
		}
		switch {
		case v == nil || !v.Role.Library():
			same = append(same, &domain.File{Match: domain.FileManual}) // what is sorted in has the name of the title
		case v.Match.Assigned():
			same = append(same, v)
		}
	}
	return naming.Differ(same), nil
}

// changedSince reports whether a file does not count any more as what a plan says about the one
// that goes. Somebody can have corrected it since the plan was made. The one that stays may
// have more episodes.
func changedSince(v *domain.File, about domain.StepNote, stays bool) bool {
	if about.TMDBID == 0 || !naming.Video(v.Path) || (!v.Role.Library() && v.Match != domain.FileManual) {
		return false // what is not sorted yet is judged by its entry
	}
	if !v.Match.Assigned() {
		return true
	}
	if v.TitleKind != about.TitleKind || v.TMDBID != about.TMDBID {
		return true
	}
	if about.TitleKind != media.MediaSeries {
		return false
	}
	if v.Season != about.Season || slices.ContainsFunc(about.Episodes, func(n int) bool { return !slices.Contains(v.Episodes, n) }) {
		return true
	}
	return !stays && len(v.Episodes) != len(about.Episodes)
}

// Propose looks at everything a plan concerns and stores it for confirmation. Nothing is
// changed. The reason is set if confirming it would change nothing either.
func (f *Files) Propose(ctx context.Context, actor domain.Actor, kind domain.PlanKind, ref string, steps []domain.Step) (domain.Plan, string, error) {
	return f.ProposeAbout(ctx, actor, kind, ref, false, steps)
}

// ProposeAbout is Propose for files that can belong to something only administrators may know
// about although they are not in a hidden folder, such as what was loaded for one.
func (f *Files) ProposeAbout(ctx context.Context, actor domain.Actor, kind domain.PlanKind, ref string, concealed bool, steps []domain.Step) (p domain.Plan, reason string, err error) {
	if len(steps) == 0 || len(steps) > planMost {
		return p, "", ErrPlan
	}
	if kind == domain.PlanTitles && f.guard == nil {
		return p, "", ErrPlan
	}
	p = domain.Plan{ID: strings.ToLower(rand.Text()), Kind: kind, Concealed: concealed, Ref: ref, ActorType: actor.Type, UserID: actor.UserID, TokenID: actor.TokenID(), Actor: actor.Label, State: domain.PlanOpen, Steps: steps, CreatedAt: f.now()}
	if reason, err = f.decide(ctx, actor, p); err != nil {
		return p, "", err
	}
	folders, err := f.store.Folders(ctx)
	if err != nil {
		return p, "", err
	}
	origins, err := f.store.Origins(ctx)
	if err != nil {
		return p, "", err
	}
	sources, targets := map[string]bool{}, map[string]bool{}
	for i := range p.Steps {
		s := &p.Steps[i]
		s.Seq, s.State = i, domain.StepPlanned
		h, err := where(folders, actor, p, *s)
		if err != nil {
			return p, "", err
		}
		p.Concealed = p.Concealed || h.AdminOnly || hiddenStep(folders, *s)
		if s.Needs >= i || s.Needs < -1 {
			return p, "", ErrPlan
		}
		if s.Kind == domain.StepTidy {
			continue
		}
		if p.Kind == domain.PlanTitles {
			if why, err := f.titleFile(ctx, folders, p, *s); err != nil {
				return p, "", err
			} else if why == domain.StopTitle {
				return p, "", ErrMisplaced
			} else if why != "" {
				return p, "", ErrPlan
			}
		}
		// A file can only go one way, and two files never to the same place.
		from, to := strings.ToLower(s.Source), strings.ToLower(s.Target)
		if sources[from] || (to != "" && targets[to]) {
			return p, "", ErrPlan
		}
		sources[from] = true
		if to != "" {
			targets[to] = true
		}
		// What an earlier step puts there cannot be looked at yet.
		made := func(at string) (domain.Stamp, bool) {
			for _, o := range p.Steps[:i] {
				if o.Kind == domain.StepMove && o.Target == at {
					return o.Stamp, true
				}
			}
			return domain.Stamp{}, false
		}
		look := func(at string, want domain.Stamp) (domain.Stamp, error) {
			if stamp, ok := made(at); ok {
				return stamp, nil
			}
			now, exists, err := f.Stamp(ctx, at)
			switch {
			case err != nil:
				return now, err
			case !exists, want.Size > 0 && want.Size != now.Size, want.ModTime != 0 && want.ModTime != now.ModTime, want.Print != "" && want.Print != now.Print:
				return now, ErrStale
			}
			return now, nil
		}
		if s.Kind == domain.StepDelete && slices.ContainsFunc(p.Steps[:i], func(o domain.Step) bool { return o.Kind == domain.StepMove && strings.EqualFold(o.Target, s.Source) }) {
			return p, "", ErrPlan // what was just put there was never shown as something that goes
		}
		if s.Stamp, err = look(s.Source, s.Stamp); err != nil {
			return p, "", err
		}
		for n := range s.Survivors {
			v := &s.Survivors[n]
			if strings.EqualFold(v.Path, s.Source) || !disk.Valid(v.Path) {
				return p, "", ErrPlan
			}
			if v.Stamp, err = look(v.Path, v.Stamp); err != nil {
				return p, "", err
			}
			_, v.Moved = made(v.Path)
		}
		if disputed(folders, origins, p.Steps, *s) {
			return p, "", ErrPlan
		}
		if other, err := f.misplaced(ctx, p.Steps, *s); err != nil {
			return p, "", err
		} else if other {
			return p, "", ErrMisplaced
		}
		if !automatic(actor, *s, home(folders, s.Source)) {
			return p, "", ErrPlan
		}
		token := fmt.Sprintf("%s-%d", p.ID[:12], i)
		dir, name := split(s.Source)
		s.Aside = dir + "/" + asideName(token, name)
		if s.Kind == domain.StepMove {
			dir, _ = split(s.Target)
			s.Partial = dir + "/" + ownPrefix + token + ".partial"
		}
	}
	// What is deleted cannot be what has to stay, and nothing goes because a language model
	// was sure about something.
	guessed := slices.ContainsFunc(p.Steps, func(s domain.Step) bool { return s.Note.Guessed })
	for _, s := range p.Steps {
		if s.Rule != "" && (guessed || !remains(p.Steps, s)) {
			return p, "", ErrPlan
		}
		for _, v := range s.Survivors {
			if slices.ContainsFunc(p.Steps, func(o domain.Step) bool { return o.Kind == domain.StepDelete && strings.EqualFold(o.Source, v.Path) }) {
				return p, "", ErrPlan
			}
		}
	}
	return p, reason, f.store.AddPlan(ctx, p)
}

func (f *Files) request(id string) (domain.Task, error) {
	return f.queue.Task(tasks.Request{Type: TaskFiles, Key: TaskFiles + ":" + id, Payload: map[string]string{"plan": id}})
}

// Confirm starts a plan somebody was shown. It works once and only for the one who saw
// it. With a reason nothing happens, and the plan can still be confirmed later.
func (f *Files) Confirm(ctx context.Context, actor domain.Actor, id string) (domain.Plan, string, error) {
	return f.confirm(ctx, actor, id, false)
}

// confirm starts a plan. titles says whether it is one for whole titles, which needs more than
// a click.
func (f *Files) confirm(ctx context.Context, actor domain.Actor, id string, titles bool) (p domain.Plan, reason string, err error) {
	if p, err = f.store.Plan(ctx, id); err != nil {
		return p, "", err
	}
	if p.ActorType != actor.Type || p.UserID != actor.UserID || p.TokenID != actor.TokenID() {
		return domain.Plan{}, "", domain.ErrNotFound
	}
	age := planAge
	if titles != (p.Kind == domain.PlanTitles) {
		return p, "", ErrPlan
	} else if titles {
		age = titlesAge
	}
	if reason, err = f.decide(ctx, actor, p); err != nil {
		return p, "", err
	}
	if old := f.now().Sub(p.CreatedAt); p.State != domain.PlanOpen || old > age || (titles && old < -time.Minute) {
		return p, "", ErrStale
	}
	if reason != "" {
		return p, reason, nil
	}
	if titles {
		if err := f.titlesAsShown(ctx, actor, p); err != nil {
			return p, "", err
		}
	}
	t, err := f.request(id)
	if err != nil {
		return p, "", err
	}
	first, err := f.store.ConfirmPlan(ctx, id, t)
	if err != nil {
		return p, "", err
	}
	if !first {
		return p, "", ErrStale
	}
	p.State = domain.PlanConfirmed
	f.queue.Wake()
	return p, "", nil
}

// Resume makes sure that everything unfinished goes on, after a crash or a reset.
func (f *Files) Resume(ctx context.Context) error {
	open, err := f.store.ConfirmedPlans(ctx)
	if err != nil {
		return err
	}
	for _, id := range open {
		t, err := f.request(id)
		if err != nil {
			return err
		}
		if _, err := f.store.EnqueueTask(ctx, t); err != nil {
			return err
		}
	}
	if len(open) > 0 {
		f.log.Info("unfinished changes of files go on", "plans", len(open))
	}
	f.queue.Wake()
	return nil
}

// Nudge lets plans go on that wait for the preview mode or the drive.
func (f *Files) Nudge(ctx context.Context) error {
	f.mounts.Lock()
	f.mounts.at = time.Time{}
	f.mounts.Unlock()
	open, err := f.store.ConfirmedPlans(ctx)
	for _, id := range open {
		err = errors.Join(err, f.queue.Hurry(ctx, TaskFiles+":"+id))
	}
	return err
}

// actor returns whoever confirmed a plan, with the permissions they have now.
func (f *Files) actor(ctx context.Context, p domain.Plan) (domain.Actor, error) {
	return f.store.Confirmer(ctx, store.Confirmer{Type: p.ActorType, User: p.UserID, TokenID: p.TokenID})
}

func (f *Files) task(ctx context.Context, t domain.Task) error {
	id, err := planOf(t)
	if err != nil {
		return tasks.Permanent(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err = f.run(ctx, id); err != nil && ctx.Err() == nil && !tasks.Waits(err) {
		f.log.Error("changes of files are interrupted", "plan", id, "err", err)
		err = tasks.Later(err, offlineIn) // never given up in the middle
	}
	return err
}

// halt says why a plan waits and when to look again.
func (f *Files) halt(ctx context.Context, p domain.Plan, why string, in time.Duration) error {
	if p.Problem != why {
		if err := f.store.EndPlan(ctx, p.ID, domain.PlanConfirmed, why); err != nil {
			return err
		}
	}
	return tasks.Later(errors.New(why), in)
}

// run carries out what is left of a plan.
func (f *Files) run(ctx context.Context, id string) error {
	p, err := f.store.Plan(ctx, id)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if p.State != domain.PlanConfirmed {
		return nil
	}
	actor, err := f.actor(ctx, p)
	lost := errors.Is(err, domain.ErrNotFound)
	if err != nil && !lost {
		return err
	}
	titles, veto := p.Kind == domain.PlanTitles, ""
	if titles {
		why, bad, err := f.titlesReady(ctx, p, actor, lost)
		var w wait
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.As(err, &w):
			return f.halt(ctx, p, domain.StopOffline, offlineIn)
		case err != nil:
			return err
		case why != "":
			// Nothing of it begins any more, and what had begun is given back.
			if veto = why; bad >= 0 {
				veto = domain.StopWhole
			}
			for i := range p.Steps {
				if s := &p.Steps[i]; s.State == domain.StepPlanned {
					reason := veto
					if i == bad {
						reason = why
					}
					if err := f.finish(ctx, p, s, stop(reason)); err != nil {
						return err
					}
				}
			}
		}
	}
	for i := range p.Steps {
		s := &p.Steps[i]
		if s.State != domain.StepPlanned && s.State != domain.StepWorking {
			continue
		}
		if titles {
			// The plan can take long, and the person can lose the permission in the meantime.
			actor, err := f.actor(ctx, p)
			lost := errors.Is(err, domain.ErrNotFound)
			if err != nil && !lost {
				return err
			}
			again, err := f.titleStep(ctx, p, s, actor, lost, veto)
			if err != nil {
				return err
			}
			if !again && s.Kind == domain.StepDelete && veto == "" {
				veto = domain.StopWhole // it is not what was shown any more
			}
			continue
		}
		begun := s.State == domain.StepWorking && s.Phase != ""
		// What was begun comes to an end even if the person has lost the permission since
		// then: half of a change helps nobody. Nothing new begins.
		who := actor
		if begun {
			who = domain.SystemActor()
		}
		var reason string
		if s.Kind == domain.StepTidy {
			reason, err = f.Decide(ctx, domain.SystemActor(), MoveFile)
		} else if lost && !begun {
			err = domain.ErrForbidden
		} else {
			reason, err = f.Decide(ctx, who, action(s.Kind))
		}
		switch {
		case errors.Is(err, domain.ErrForbidden):
			if err := f.finish(ctx, p, s, stop(domain.StopRights)); err != nil {
				return err
			}
			continue
		case err != nil:
			return err
		case reason == ReadOnly:
			return f.halt(ctx, p, domain.StopReadOnly, previewIn)
		case reason == WhatIf:
			return f.halt(ctx, p, domain.StopWhatIf, previewIn)
		case reason != "":
			if err := f.finish(ctx, p, s, stop(domain.StopRights)); err != nil {
				return err
			}
			continue
		}
		outcome := f.step(ctx, p, s, who, begun, "")
		var w wait
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.As(outcome, &w):
			f.log.Warn("the media do not answer, a change of a file waits", "plan", p.ID, "step", s.Seq, "err", w.err)
			return f.halt(ctx, p, domain.StopOffline, offlineIn)
		}
		if err := f.finish(ctx, p, s, outcome); err != nil {
			return err
		}
	}
	return f.conclude(ctx, p)
}

// step runs one step from wherever it is. With a veto a file that is about to be deleted is
// given back.
func (f *Files) step(ctx context.Context, p domain.Plan, s *domain.Step, who domain.Actor, begun bool, veto string) error {
	if s.Needs >= 0 && p.Steps[s.Needs].State != domain.StepDone && !begun {
		return stop(domain.StopNeeds)
	}
	if s.Rule != "" && !begun && !remains(p.Steps, *s) {
		return stop(domain.StopRule)
	}
	folders, err := f.store.Folders(ctx)
	if err != nil {
		return err
	}
	origins, err := f.store.Origins(ctx)
	if err != nil {
		return err
	}
	r := &runner{d: f.drive, settle: f.settle, save: f.save, veto: veto}
	if disputed(folders, origins, p.Steps, *s) {
		if !begun {
			return stop(domain.StopYear)
		}
		r.veto = domain.StopYear // it only stays if it is still there
	}
	if other, err := f.misplaced(ctx, p.Steps, *s); err != nil {
		return err
	} else if other {
		if !begun {
			return stop(domain.StopTitle)
		}
		r.veto = domain.StopTitle
	}
	if p.Kind == domain.PlanTitles {
		why, err := f.titleFile(ctx, folders, p, *s)
		if err != nil {
			return err
		}
		if h := home(folders, s.Source); why == "" && !begun && s.Kind == domain.StepDelete && s.Needs >= 0 && !naming.Companion(s.Source, p.Steps[s.Needs].Source) {
			if ok, err := r.alone(ctx, *h, *s, p.Steps[s.Needs]); err != nil {
				return problemOf(err)
			} else if !ok {
				why = domain.StopNeeds
			}
		}
		if why != "" && !begun {
			return stop(why)
		} else if why != "" && r.veto == "" {
			r.veto = why
		}
	}
	// What came with a video only goes once everything has arrived, whoever decided it.
	came := s.Rule != "" || (p.Kind == domain.PlanSort && s.Kind == domain.StepDelete && len(s.Survivors) == 0)
	if came && !begun && slices.ContainsFunc(p.Steps, func(o domain.Step) bool {
		return o.Kind == domain.StepMove && naming.Video(o.Source) && o.State != domain.StepDone && !within(folders, o.Source)
	}) {
		return stop(domain.StopNeeds)
	}
	h, err := where(folders, who, p, *s)
	if err != nil || (!begun && !automatic(who, *s, h)) {
		switch {
		case !begun:
			return stop(domain.StopPlace)
		case s.Kind == domain.StepDelete:
			r.veto = domain.StopPlace // the folders have changed
		case s.Kind != domain.StepMove:
			return stop(domain.StopPlace)
		}
		h = &domain.Folder{} // half a move helps nobody, and its directories are there
	}
	if s.Kind == domain.StepDelete {
		patience := strandedFor
		if at := home(folders, s.Source); at != nil {
			if r.folder = at.Path; at.Role == domain.RoleDownload {
				patience = time.Hour // programs clean up there, so it is rather gone than away
			}
		}
		r.late = begun && f.now().Sub(s.StartedAt) > patience
	}
	if s.State != domain.StepWorking {
		s.State, s.StartedAt = domain.StepWorking, f.now()
		if err := f.save(ctx, s); err != nil {
			return err
		}
	}
	switch s.Kind {
	case domain.StepMove:
		return r.move(ctx, s, h.Path)
	case domain.StepDelete:
		return r.delete(ctx, s)
	default:
		var err error
		if h.Role == domain.RoleDownload {
			err = r.tidy(ctx, s.Source, 0)
		} else if p.Kind == domain.PlanTitles {
			err = r.climb(ctx, path.Dir(s.Source), s.Source) // what is above belongs to others
		} else {
			err = r.climb(ctx, h.Path, s.Source)
		}
		var w wait
		if errors.As(err, &w) {
			return err
		}
		return nil
	}
}

// save writes down how far a step is.
func (f *Files) save(ctx context.Context, s *domain.Step) error {
	if err := f.drive.hook("save", s.Phase, false); err != nil {
		return err
	}
	if err := f.store.SaveStep(ctx, *s); err != nil {
		return err
	}
	return f.drive.hook("save", s.Phase, true)
}

// finish records how a step ended and tells everybody who has to know.
func (f *Files) finish(ctx context.Context, p domain.Plan, s *domain.Step, outcome error) error {
	var why stop
	var lost unclear
	switch {
	case outcome == nil:
		s.State, s.Problem = domain.StepDone, ""
	case errors.As(outcome, &why):
		s.State, s.Problem = domain.StepFailed, string(why)
	case errors.As(outcome, &lost):
		s.State, s.Problem = domain.StepUnclear, lost.why
	default:
		return outcome // the database, the step goes on later
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if s.State == domain.StepDone {
		for _, fn := range f.done {
			fn(ctx, p, *s)
		}
	}
	s.FinishedAt = f.now()
	if err := f.save(ctx, s); err != nil {
		return err
	}
	if s.Kind == domain.StepTidy {
		return nil
	}
	e := audit.Event{Action: "file." + string(s.Kind), ObjectType: "change", ObjectID: fmt.Sprint(s.ID), Outcome: audit.OK, Detail: s.Rule}
	if s.State != domain.StepDone {
		e.Outcome, e.Detail = audit.Failed, s.Problem
		f.log.Warn("a file was not changed as planned", "change", s.ID, "kind", s.Kind, "state", s.State, "problem", s.Problem)
	}
	if f.audit != nil {
		f.audit.Record(ctx, domain.Actor{Type: p.ActorType, UserID: p.UserID, Label: p.Actor}, e)
	}
	return nil
}

func (f *Files) conclude(ctx context.Context, p domain.Plan) error {
	done, bad := 0, 0
	for _, s := range p.Steps {
		switch {
		case s.Kind == domain.StepTidy:
		case s.State == domain.StepDone:
			done++
		default:
			bad++
		}
	}
	p.State = domain.PlanDone
	switch {
	case bad > 0 && done > 0:
		p.State = domain.PlanPartly
	case bad > 0:
		p.State = domain.PlanFailed
	}
	if err := f.store.EndPlan(ctx, p.ID, p.State, ""); err != nil {
		return err
	}
	for _, fn := range f.ended {
		fn(ctx, p)
	}
	return nil
}

// Underway returns the plan a running task works on, if somebody may know about it.
func (f *Files) Underway(ctx context.Context, actor domain.Actor, t domain.Task) (domain.Plan, error) {
	id, err := planOf(t)
	if err != nil {
		return domain.Plan{}, err
	}
	return f.Plan(ctx, actor, id)
}

// Plan returns a plan for whoever made it, and once it was confirmed for everybody who
// may know about it.
func (f *Files) Plan(ctx context.Context, actor domain.Actor, id string) (domain.Plan, error) {
	if !actor.Can(domain.LibraryView) {
		return domain.Plan{}, domain.ErrForbidden
	}
	p, err := f.store.Plan(ctx, id)
	if err != nil {
		return p, err
	}
	own := p.ActorType == actor.Type && p.UserID == actor.UserID && p.TokenID == actor.TokenID()
	if p.State == domain.PlanOpen && !own {
		return domain.Plan{}, domain.ErrNotFound
	}
	if actor.Administrator() {
		return p, nil
	}
	folders, err := f.store.Folders(ctx)
	if err != nil {
		return domain.Plan{}, err
	}
	if p.Concealed || slices.ContainsFunc(p.Steps, func(s domain.Step) bool { return hiddenStep(folders, s) }) {
		return domain.Plan{}, domain.ErrNotFound
	}
	return p, nil
}

// hiddenStep reports whether a step names something in a folder that is for administrators
// only now.
func hiddenStep(folders []domain.Folder, s domain.Step) bool {
	hidden := func(at string) bool {
		h := home(folders, at)
		return h != nil && h.AdminOnly
	}
	return hidden(s.Source) || hidden(s.Target) || slices.ContainsFunc(s.Survivors, func(v domain.Survivor) bool { return hidden(v.Path) })
}

// Change is a line of the journal.
type Change = store.Change

// Changes lists what was done with files, for people who may know about it.
func (f *Files) Changes(ctx context.Context, actor domain.Actor, offset, limit int) ([]Change, int, error) {
	if !actor.Can(domain.LibraryView) {
		return nil, 0, domain.ErrForbidden
	}
	return f.store.Changes(ctx, actor.Administrator(), offset, limit)
}

// ChangesOf lists what was done with files of one title, for people who may know about it.
func (f *Files) ChangesOf(ctx context.Context, actor domain.Actor, kind string, id int64, limit int) ([]Change, error) {
	if !actor.Can(domain.LibraryView) {
		return nil, domain.ErrForbidden
	}
	return f.store.ChangesOf(ctx, actor.Administrator(), kind, id, limit)
}

// Everything returns the steps that delete an entry of a download folder with all its
// files, one by one. Nothing is deleted that was not listed here.
func (f *Files) Everything(ctx context.Context, at string) ([]domain.Step, error) {
	folders, err := f.store.Folders(ctx)
	if err != nil {
		return nil, err
	}
	if h := home(folders, at); h == nil || h.Role != domain.RoleDownload || !strings.HasPrefix(at, h.Path+"/") {
		return nil, ErrPlan
	}
	var steps []domain.Step
	var walk func(at string, depth int) error
	walk = func(at string, depth int) error {
		info, err := f.drive.look(ctx, at)
		switch {
		case err != nil:
			return err
		case !info.exists:
			return nil
		case info.regular:
			steps = append(steps, domain.Step{Kind: domain.StepDelete, Source: at, Needs: -1, Stamp: domain.Stamp{Size: info.size, ModTime: info.modTime}})
			if len(steps) >= planMost {
				return ErrPlan
			}
			return nil
		case !info.dir || depth > 12:
			return ErrPlan // a link or something else nobody expects
		}
		names, err := f.drive.list(ctx, at)
		if err != nil {
			return err
		}
		slices.Sort(names)
		for _, name := range names {
			if err := walk(at+"/"+name, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	info, err := f.drive.look(ctx, at)
	if err != nil {
		return nil, err
	}
	if err := walk(at, 0); err != nil {
		return nil, err
	}
	if info.dir {
		steps = append(steps, domain.Step{Kind: domain.StepTidy, Source: at, Needs: -1})
	}
	return steps, nil
}

// Reason says whether confirming a plan would only show it, for the page that asks.
func (f *Files) Reason(ctx context.Context, actor domain.Actor, p domain.Plan) (string, error) {
	return f.decide(ctx, actor, p)
}

// StrayFile is a file that has lost its way: it still has the name it only got for a moment.
type StrayFile struct {
	Path     string // below the root
	Original string // the path it gets back
	Size     int64
}

// Strays returns what the last scans have found, for people who may know about it. Usually
// there is nothing.
func (f *Files) Strays(ctx context.Context, actor domain.Actor) ([]StrayFile, error) {
	if !actor.Can(domain.LibraryView) {
		return nil, domain.ErrForbidden
	}
	list, err := f.store.Strays(ctx)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	folders, err := f.store.Folders(ctx)
	if err != nil {
		return nil, err
	}
	var out []StrayFile
	for _, v := range list {
		h := home(folders, v.Path)
		if h == nil || (h.AdminOnly && !actor.Administrator()) || (h.Role == domain.RoleOther && v.Original == "") {
			continue
		}
		dir, name := split(v.Path)
		s := StrayFile{Path: v.Path, Size: v.Size}
		if original, ok := Stray(name); ok {
			s.Original = dir + "/" + original
		}
		if v.Original != "" {
			_, original := split(v.Original)
			s.Original = dir + "/" + original
		}
		out = append(out, s)
	}
	return out, nil
}

// GiveBack gives such a file its name back, where it is now. Nothing is overwritten.
func (f *Files) GiveBack(ctx context.Context, actor domain.Actor, at string) (reason string, err error) {
	if reason, err = f.Decide(ctx, actor, MoveFile); err != nil || reason != "" {
		return reason, err
	}
	list, err := f.Strays(ctx, actor)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(list, func(s StrayFile) bool { return s.Path == at })
	if i < 0 {
		return "", domain.ErrNotFound
	}
	r := &runner{d: f.drive, settle: f.settle, save: func(context.Context, *domain.Step) error { return nil }}
	s := domain.Step{Kind: domain.StepDelete, Source: list[i].Original, Aside: at}
	var done stop
	if err := r.restore(ctx, &s, "returned"); !errors.As(err, &done) {
		var w wait
		if errors.As(err, &w) {
			return "", w.err
		}
		return "", err
	}
	if f.audit != nil {
		f.audit.Record(ctx, actor, audit.Event{Action: "file.return", ObjectType: "change", Outcome: audit.OK})
	}
	return "", f.store.DropStray(ctx, at)
}
