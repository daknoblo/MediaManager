package acquisition

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/connectors/sabnzbd"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/store"
)

// Priorities of jobs by name.
var Priorities = map[string]int{"low": sabnzbd.PriorityLow, "normal": sabnzbd.PriorityNormal, "high": sabnzbd.PriorityHigh, "force": sabnzbd.PriorityForce}

// PriorityNames lists them in display order.
var PriorityNames = []string{"force", "high", "normal", "low"}

// Command changes jobs of SABnzbd. Without a selection it concerns nothing.
type Command struct {
	Action    fileops.Action
	Jobs      []string // IDs of SABnzbd
	Downloads []int64
	All       bool // the whole queue
	Priority  string
}

// Outcome is what SABnzbd says after a command.
type Outcome struct {
	Reason    string // set if nothing happened because it would only be shown
	Changed   int
	Unchanged int
	Plans     []string // that delete files now, see internal/fileops
}

// selection is what a command concerns.
type selection struct {
	queued    []sabnzbd.Job
	finished  []sabnzbd.Entry
	waiting   []store.Download // not handed over
	downloads map[string]int64
}

func (c selection) jobs() []string {
	var out []string
	for _, j := range c.queued {
		out = append(out, j.ID)
	}
	return out
}

func (c selection) entries() []string {
	var out []string
	for _, e := range c.finished {
		out = append(out, e.ID)
	}
	return out
}

// choose finds what a command concerns among what the actor may see. Something that
// is not there is an error, so that nobody believes it was changed.
func (s *Service) choose(ctx context.Context, actor domain.Actor, c Command) (selection, error) {
	out := selection{}
	see, err := s.sight(ctx, actor)
	if err != nil {
		return out, err
	}
	if out.downloads, err = s.store.DownloadJobs(ctx); err != nil {
		return out, err
	}
	wanted := slices.Clone(c.Jobs)
	for _, id := range c.Downloads {
		d, err := s.downloadFor(ctx, actor, id)
		if err != nil {
			return out, err
		}
		switch {
		case d.Job != "":
			wanted = append(wanted, d.Job)
		case d.State == domain.DownloadWaiting || d.State == domain.DownloadUnclear:
			out.waiting = append(out.waiting, d)
		default:
			return out, ErrState
		}
	}
	if len(wanted) == 0 && !c.All {
		return out, nil
	}
	if err := s.poll(ctx, true); err != nil {
		return out, ErrOffline
	}
	s.live.mu.Lock()
	queue, history, setup := s.live.queue, s.live.history, s.live.setup
	s.live.mu.Unlock()
	mine, err := s.jobDownloads(ctx, queue.Jobs, history)
	if err != nil {
		return out, err
	}
	for _, j := range queue.Jobs {
		if (c.All || slices.Contains(wanted, j.ID)) && see.job(j.ID, j.Category, setup, mine) {
			out.queued = append(out.queued, j)
			wanted = slices.DeleteFunc(wanted, func(id string) bool { return id == j.ID })
		}
	}
	if !c.All {
		for _, e := range history {
			if slices.Contains(wanted, e.ID) && see.entry(e, setup, mine) {
				out.finished = append(out.finished, e)
				wanted = slices.DeleteFunc(wanted, func(id string) bool { return id == e.ID })
			}
		}
		if len(wanted) > 0 {
			return out, domain.ErrNotFound
		}
	}
	return out, nil
}

// Control pauses, resumes, prioritizes and removes. Afterwards SABnzbd is read again:
// it often confirms things it did not do.
func (s *Service) Control(ctx context.Context, actor domain.Actor, c Command) (Outcome, error) {
	if c.Action == fileops.Delete || c.Action == fileops.Submit {
		return Outcome{}, ErrInvalid // these need more than one step
	}
	priority, known := Priorities[c.Priority]
	if c.Action == fileops.Priority && !known {
		return Outcome{}, ErrInvalid
	}
	if len(c.Jobs)+len(c.Downloads) == 0 && !c.All {
		return Outcome{}, ErrInvalid
	}
	reason, err := s.ops.Decide(actor, c.Action)
	if err != nil {
		return Outcome{}, err
	}
	s.changing.Lock()
	defer s.changing.Unlock()
	sel, err := s.choose(ctx, actor, c)
	if err != nil || reason != "" {
		return Outcome{Reason: reason}, err
	}
	if c.Action != fileops.Remove && (len(sel.waiting) > 0 || len(sel.finished) > 0) {
		return Outcome{}, ErrState
	}
	out := Outcome{}
	switch {
	case c.Action == fileops.Remove:
		for _, d := range sel.waiting {
			if err := s.drop(ctx, d); err != nil {
				return out, err
			}
			out.Changed++
		}
		if len(sel.queued)+len(sel.finished) == 0 {
			return out, nil
		}
		if out.Reason, err = s.ops.Take(ctx, actor, fileops.Remove, sel.jobs(), sel.entries()); err != nil || out.Reason != "" {
			return out, offline(err)
		}
		return s.removed(ctx, sel, out)
	case c.All && c.Action != fileops.Priority:
		out.Reason, err = s.ops.Change(ctx, actor, c.Action, nil, 0)
	case len(sel.queued) == 0:
		return out, nil
	default:
		out.Reason, err = s.ops.Change(ctx, actor, c.Action, sel.jobs(), priority)
	}
	if err != nil || out.Reason != "" {
		return out, offline(err)
	}
	if err := s.poll(ctx, true); err != nil {
		return out, ErrOffline
	}
	s.live.mu.Lock()
	queue := s.live.queue
	s.live.mu.Unlock()
	if c.All && c.Action != fileops.Priority {
		if queue.Paused != (c.Action == fileops.Pause) {
			return out, ErrUnchanged
		}
		out.Changed = 1
		return out, nil
	}
	now := map[string]sabnzbd.Job{}
	for _, j := range queue.Jobs {
		now[j.ID] = j
	}
	for _, j := range sel.queued {
		after, there := now[j.ID]
		ok := there
		switch c.Action {
		case fileops.Pause:
			ok = there && after.Status == "paused"
		case fileops.Resume:
			ok = !there || after.Status != "paused" || queue.Paused
		case fileops.Priority:
			ok = there && after.Priority == c.Priority
		}
		if ok {
			out.Changed++
		} else {
			out.Unchanged++
		}
	}
	if out.Changed == 0 {
		return out, ErrUnchanged
	}
	return out, nil
}

func offline(err error) error {
	if err == nil || errors.Is(err, domain.ErrForbidden) {
		return err
	}
	return ErrOffline
}

// drop gives up a download SABnzbd does not have.
func (s *Service) drop(ctx context.Context, d store.Download) error {
	moved, err := s.store.MoveDownload(ctx, d.ID, []domain.DownloadState{domain.DownloadWaiting, domain.DownloadUnclear}, store.DownloadChange{State: domain.DownloadCancelled, Percent: -1, Checks: -1})
	if err != nil {
		return err
	}
	if !moved {
		return ErrState // is being handed over right now
	}
	for _, typ := range []string{TaskHandoff, TaskHandoffQuiet} {
		if _, err := s.queue.Cancel(ctx, key(typ, d.ID)); err != nil {
			return err
		}
	}
	return nil
}

// removed checks what is really gone and ends the downloads of those jobs.
func (s *Service) removed(ctx context.Context, sel selection, out Outcome) (Outcome, error) {
	if err := s.poll(ctx, true); err != nil {
		return out, ErrOffline
	}
	s.live.mu.Lock()
	queue, history := s.live.queue, s.live.history
	s.live.mu.Unlock()
	for _, j := range sel.queued {
		if slices.ContainsFunc(queue.Jobs, func(q sabnzbd.Job) bool { return q.ID == j.ID }) {
			out.Unchanged++
			continue
		}
		out.Changed++
		if id, ok := sel.downloads[j.ID]; ok {
			if _, err := s.store.MoveDownload(ctx, id, []domain.DownloadState{domain.DownloadQueued, domain.DownloadRunning, domain.DownloadProcessing}, store.DownloadChange{State: domain.DownloadCancelled, Percent: -1, Checks: -1}); err != nil {
				return out, err
			}
		}
	}
	for _, e := range sel.finished {
		if slices.ContainsFunc(history, func(h sabnzbd.Entry) bool { return h.ID == e.ID }) {
			out.Unchanged++
		} else {
			out.Changed++
		}
	}
	if out.Changed == 0 {
		return out, ErrUnchanged
	}
	return out, nil
}

const (
	removalMost = 20
	removalAge  = 15 * time.Minute
)

// RemovalItem is a job that would be deleted together with its files.
type RemovalItem struct {
	Job      string `json:"job"`
	Name     string `json:"name"`
	Finished bool   `json:"finished,omitempty"` // from the history
	Loaded   int64  `json:"loaded"`             // bytes that are deleted
	// Kept is set for complete downloads whose files are not in a download folder:
	// SABnzbd forgets them, but the files stay.
	Kept bool `json:"kept,omitempty"`
	// Plan is what deletes the files of a complete download.
	Plan  string `json:"plan,omitempty"`
	Files int    `json:"files,omitempty"`
	// Paths are these files, below the root.
	Paths []string `json:"paths,omitempty"`
}

// Removal is what would be deleted.
type Removal struct {
	ID     string
	Items  []RemovalItem
	Reason string // set if confirming it would change nothing
}

// PreviewRemoval shows what deleting jobs with their files would do. Only what was
// shown can be deleted afterwards.
func (s *Service) PreviewRemoval(ctx context.Context, actor domain.Actor, jobs []string, downloads []int64) (Removal, error) {
	reason, err := s.ops.Decide(actor, fileops.Delete)
	if err != nil {
		return Removal{}, err
	}
	if n := len(jobs) + len(downloads); n == 0 || n > removalMost {
		return Removal{}, ErrInvalid
	}
	sel, err := s.choose(ctx, actor, Command{Jobs: jobs, Downloads: downloads})
	if err != nil {
		return Removal{}, err
	}
	if len(sel.waiting) > 0 {
		return Removal{}, ErrState // there are no files, removing is enough
	}
	out := Removal{ID: strings.ToLower(rand.Text()), Items: items(sel), Reason: reason}
	if err := s.withMedia(ctx, actor, sel, &out); err != nil {
		return Removal{}, err
	}
	raw, err := json.Marshal(out.Items)
	if err != nil {
		return Removal{}, err
	}
	return out, s.store.AddRemoval(ctx, store.Removal{ID: out.ID, Actor: actor.Key(), Items: raw, CreatedAt: s.now()})
}

// shared reports whether the directory a job ended in holds more than this job: it is not
// named after it, or another job ended there as well, above or below. Then its files are
// not deleted, because nobody can tell which ones they are.
func (s *Service) shared(place string, job sabnzbd.Entry) bool {
	named := strings.ToLower(releaseOf(path.Base(place)))
	if name := strings.ToLower(releaseOf(job.Name)); named != name && !numbered(named, name) {
		return true
	}
	s.live.mu.Lock()
	defer s.live.mu.Unlock()
	for _, e := range s.live.history {
		other, ok := target(s.files.Root(), e.Storage)
		if ok && e.ID != job.ID && (covers(place, other) || covers(other, place)) {
			return true
		}
	}
	return false
}

// numbered reports whether a directory got a number because its name was taken.
func numbered(dir, name string) bool {
	rest, ok := strings.CutPrefix(dir, name+" ")
	return ok && len(rest) > 0 && strings.Trim(rest, "0123456789") == ""
}

// withMedia adds the files of complete downloads to a preview.
func (s *Service) withMedia(ctx context.Context, actor domain.Actor, sel selection, out *Removal) error {
	if s.media == nil {
		return nil
	}
	hidden, err := s.Concealment(ctx)
	if err != nil {
		return err
	}
	for i := range out.Items {
		item := &out.Items[i]
		if !item.Finished || !item.Kept {
			continue
		}
		at := slices.IndexFunc(sel.finished, func(e sabnzbd.Entry) bool { return e.ID == item.Job })
		if at < 0 || sel.finished[at].Status != "completed" {
			continue
		}
		place, ok := target(s.files.Root(), sel.finished[at].Storage)
		if !ok {
			continue
		}
		if s.shared(place, sel.finished[at]) {
			continue // there are files of others
		}
		steps, err := s.media.Everything(ctx, place)
		if errors.Is(err, fileops.ErrPlan) || (err == nil && len(steps) == 0) {
			continue // not in a download folder, or sorted already
		}
		if err != nil {
			return errors.Join(ErrFiles, err)
		}
		files, size := []string{}, int64(0)
		for _, v := range steps {
			if v.Kind == domain.StepDelete {
				files, size = append(files, v.Source), size+v.Stamp.Size
			}
		}
		if len(files) == 0 {
			continue
		}
		plan, reason, err := s.media.ProposeAbout(ctx, actor, domain.PlanDownload, item.Job, hidden.Of(place, s.now()), steps)
		if err != nil {
			return errors.Join(ErrFiles, err)
		}
		if out.Reason == "" {
			out.Reason = reason
		}
		item.Plan, item.Files, item.Paths, item.Loaded, item.Kept = plan.ID, len(files), files, size, false
	}
	return nil
}

// mediaDeleted takes a download off the list of SABnzbd once its files are gone.
func (s *Service) mediaDeleted(ctx context.Context, p domain.Plan) {
	if p.Kind != domain.PlanDownload || p.State != domain.PlanDone || p.Ref == "" {
		return
	}
	if _, err := s.ops.Take(ctx, domain.SystemActor(), fileops.Remove, nil, []string{p.Ref}); err != nil {
		s.log.Warn("SABnzbd still lists a download whose files were deleted")
		return
	}
	s.live.nudge()
}

func items(sel selection) []RemovalItem {
	var out []RemovalItem
	for _, j := range sel.queued {
		out = append(out, RemovalItem{Job: j.ID, Name: j.Name, Loaded: max(0, j.Size-j.Left)})
	}
	for _, e := range sel.finished {
		out = append(out, RemovalItem{Job: e.ID, Name: e.Name, Finished: true, Kept: e.Status != "failed"})
	}
	return out
}

// ExecuteRemoval deletes what a preview has shown. What changed since then stays.
func (s *Service) ExecuteRemoval(ctx context.Context, actor domain.Actor, id string) (Removal, Outcome, error) {
	reason, err := s.ops.Decide(actor, fileops.Delete)
	if err != nil {
		return Removal{}, Outcome{}, err
	}
	saved, err := s.store.Removal(ctx, id, actor.Key(), s.now().Add(-removalAge))
	if err != nil {
		return Removal{}, Outcome{}, err
	}
	plan := Removal{ID: id, Reason: reason}
	if err := json.Unmarshal(saved.Items, &plan.Items); err != nil {
		return plan, Outcome{}, err
	}
	if reason != "" {
		return plan, Outcome{Reason: reason}, nil
	}
	s.changing.Lock()
	defer s.changing.Unlock()
	var jobs []string
	for _, item := range plan.Items {
		jobs = append(jobs, item.Job)
	}
	sel, err := s.choose(ctx, actor, Command{Jobs: jobs})
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return plan, Outcome{}, err
	}
	same := func(id, name string, finished, complete bool) bool {
		return slices.ContainsFunc(plan.Items, func(i RemovalItem) bool {
			return i.Job == id && i.Name == name && i.Finished == finished && (i.Kept || i.Plan != "") == complete
		})
	}
	all := len(plan.Items)
	sel.queued = slices.DeleteFunc(sel.queued, func(j sabnzbd.Job) bool { return !same(j.ID, j.Name, false, false) })
	sel.finished = slices.DeleteFunc(sel.finished, func(e sabnzbd.Entry) bool { return !same(e.ID, e.Name, true, e.Status != "failed") })
	n := len(sel.queued) + len(sel.finished)
	if n == 0 {
		return plan, Outcome{Unchanged: all}, ErrState
	}
	free, err := s.store.UseRemoval(ctx, id)
	if err != nil {
		return plan, Outcome{}, err
	}
	if !free {
		return plan, Outcome{}, domain.ErrNotFound
	}
	out := Outcome{Unchanged: all - n}
	// Files of complete downloads go through a plan of their own. SABnzbd forgets such a
	// download afterwards.
	for _, item := range plan.Items {
		if item.Plan == "" || !slices.ContainsFunc(sel.finished, func(e sabnzbd.Entry) bool { return e.ID == item.Job }) {
			continue
		}
		sel.finished = slices.DeleteFunc(sel.finished, func(e sabnzbd.Entry) bool { return e.ID == item.Job })
		_, reason, err := s.media.Confirm(ctx, actor, item.Plan)
		switch {
		case errors.Is(err, fileops.ErrStale):
			out.Unchanged++
		case err != nil:
			return plan, out, errors.Join(ErrFiles, err)
		case reason != "":
			out.Reason = reason
			return plan, out, nil
		default:
			out.Changed++
			out.Plans = append(out.Plans, item.Plan)
		}
	}
	if len(sel.queued)+len(sel.finished) == 0 {
		if out.Changed == 0 {
			return plan, out, ErrState
		}
		return plan, out, nil
	}
	if out.Reason, err = s.ops.Take(ctx, actor, fileops.Delete, sel.jobs(), sel.entries()); err != nil || out.Reason != "" {
		return plan, out, offline(err)
	}
	out, err = s.removed(ctx, sel, out)
	return plan, out, err
}
