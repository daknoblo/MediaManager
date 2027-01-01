package acquisition

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/daknoblo/MediaManager/internal/connectors/prowlarr"
	"github.com/daknoblo/MediaManager/internal/connectors/sabnzbd"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/quality"
	"github.com/daknoblo/MediaManager/internal/releases"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/tasks"
)

// Receipt says what became of a confirmed release.
type Receipt struct {
	// Download is the download, also if it existed before.
	Download int64
	Fresh    bool
	// Reason is set if nothing happened because it would only be shown.
	Reason string
	Name   string
	Size   int64
}

// Confirm loads a release somebody has chosen. Asking for the same release twice
// leads to the same download. sure says that somebody has checked that it is the title, which is
// necessary for what only came up because of a term.
func (s *Service) Confirm(ctx context.Context, actor domain.Actor, hit int64, again, sure bool) (Receipt, error) {
	if actor.Type == domain.ActorSystem || !actor.Can(domain.Download) || !actor.Approved() {
		return Receipt{}, domain.ErrForbidden // nothing is ever loaded without somebody choosing it
	}
	h, err := s.store.Hit(ctx, hit)
	if err != nil {
		return Receipt{}, err
	}
	q, err := s.searchFor(ctx, actor, h.SearchID)
	if err != nil {
		return Receipt{}, err
	}
	sab, indexers := s.Configured()
	if !sab || !indexers {
		return Receipt{}, ErrNotConfigured
	}
	name, _ := releases.Password(h.Name)
	out := Receipt{Name: name, Size: h.Size}
	before, err := s.store.DownloadsByIdentity(ctx, []string{h.Identity})
	if err != nil {
		return out, err
	}
	see, err := s.sight(ctx, actor)
	if err != nil {
		return out, err
	}
	all, err := s.store.DownloadsOf(ctx, q.Title.Kind, q.Title.TMDBID)
	if err != nil {
		return out, err
	}
	wanted := plain(jobName(store.Download{Release: h.Name}))
	for _, d := range slices.Concat(all, before) {
		// Nobody knows whether SABnzbd has it, also if another indexer offers the same.
		if actor.Type != domain.ActorUser && see.download(d) && d.State == domain.DownloadCancelled && d.Job == "" && !d.SubmittedAt.IsZero() &&
			(d.Identity == h.Identity || plain(jobName(d)) == wanted) {
			return out, ErrPerson
		}
	}
	for _, d := range before {
		if !see.download(d) {
			continue // must not change the answer
		}
		if d.State.Active() {
			out.Download = d.ID
			return out, nil
		}
		if d.State == domain.DownloadDone && !again {
			out.Download = d.ID
			return out, ErrLoaded
		}
	}
	if !s.usable(q) {
		return out, ErrStale
	}
	if !sure && Doubtful(judge(s.goal(ctx, q, quality.Profile{}, nil), h.Name, h.Size, h.ByID, h.ByTerm).Against) {
		return out, ErrUnsure
	}
	if out.Reason, err = s.ops.Decide(actor, fileops.Submit); err != nil || out.Reason != "" {
		return out, err
	}
	// What is known already spares waiting for a refusal. The limit is checked again
	// right before loading.
	if ix, ok := s.knownIndexer(h.IndexerID); ok && !ix.Grabs() {
		return out, ErrGrabs
	}
	d := store.Download{Title: q.Title, Scope: q.Scope, Purpose: q.Purpose, FileID: q.FileID, Identity: h.Identity, Release: h.Name, IndexerID: h.IndexerID, Indexer: h.Indexer, Size: h.Size,
		Link: h.Link, Origin: q.Origin, UserID: actor.UserID, Agent: actor.Agent(), Confirmed: store.ConfirmedBy(actor), Concealed: q.Concealed, Unsure: q.Unsure}
	if d.Origin != domain.OriginWish {
		d.Origin = domain.OriginPerson
		if actor.Type == domain.ActorAgent {
			d.Origin = domain.OriginAgent
		}
	}
	var unseen []int64
	for _, o := range append(all, before...) {
		if o.State.Active() && !see.download(o) {
			unseen = append(unseen, o.ID)
		}
	}
	out.Download, out.Fresh, err = s.store.AddDownload(ctx, d, unseen, s.task(TaskHandoff, TaskHandoffQuiet, d.Concealed, 2, actor))
	s.queue.Wake()
	return out, err
}

// twin reports whether the same release is on its way for somebody else already. Only
// requests that must not know about each other exist twice, and then one after the other.
func (s *Service) twin(ctx context.Context, d store.Download) (bool, error) {
	list, err := s.store.ActiveDownloads(ctx)
	return slices.ContainsFunc(list, func(o store.Download) bool {
		return o.ID != d.ID && o.Identity == d.Identity && (o.ID < d.ID || o.State != domain.DownloadWaiting)
	}), err
}

func (s *Service) knownIndexer(id int64) (IndexerState, bool) {
	s.budget.mu.Lock()
	defer s.budget.mu.Unlock()
	for _, ix := range s.budget.list {
		if ix.ID == id {
			return ix, true
		}
	}
	return IndexerState{}, false
}

// Pauses while a hand-over waits for something.
const (
	waitCategory = 2 * time.Minute
	waitGrabs    = 30 * time.Minute
	waitWhatIf   = 5 * time.Minute
	waitBusy     = time.Minute
	resolveTries = 12 // about half an hour
)

// handoffTask brings a download one step further. Everything it needs to know is in
// the stored state, so it can be interrupted at any point:
//
//   - waiting: SABnzbd has never been asked. Loading the file can be repeated.
//   - submitting: SABnzbd may have been asked. This is stored before the request, and
//     whoever finds it later does not know how the request ended.
//   - unclear: SABnzbd is searched for the job. It is never handed over again by
//     itself.
func (s *Service) handoffTask(ctx context.Context, t domain.Task) error {
	id, err := taskID(t)
	if err != nil {
		return err
	}
	d, err := s.store.Download(ctx, id)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	switch d.State {
	case domain.DownloadWaiting:
		return s.submit(ctx, d)
	case domain.DownloadSubmitting:
		if _, err := s.store.MoveDownload(ctx, d.ID, []domain.DownloadState{domain.DownloadSubmitting}, store.DownloadChange{State: domain.DownloadUnclear, Percent: -1, Checks: 0}); err != nil {
			return err
		}
		d.State, d.Checks = domain.DownloadUnclear, 0
		return s.resolve(ctx, d)
	case domain.DownloadUnclear:
		return s.resolve(ctx, d)
	}
	return nil
}

// hold keeps a download waiting and says why.
func (s *Service) hold(ctx context.Context, d store.Download, problem string, wait time.Duration) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	checks := d.Checks + 1
	if problem == domain.ProblemBusy {
		checks = d.Checks // nothing went wrong
	}
	if _, err := s.store.MoveDownload(ctx, d.ID, []domain.DownloadState{domain.DownloadWaiting}, store.DownloadChange{State: domain.DownloadWaiting, Problem: problem, Percent: -1, Checks: checks}); err != nil {
		return err
	}
	return tasks.Later(errors.New(problem), wait)
}

func (s *Service) give(ctx context.Context, d store.Download, problem string) error {
	_, err := s.store.MoveDownload(ctx, d.ID, []domain.DownloadState{domain.DownloadWaiting}, store.DownloadChange{State: domain.DownloadFailed, Problem: problem, Percent: -1, Checks: -1})
	return err
}

func (s *Service) submit(ctx context.Context, d store.Download) error {
	// Whoever confirmed the release may have lost the permission while it waited.
	who, err := s.store.Confirmer(ctx, d.Confirmed)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return err
	}
	if err != nil || !who.Can(domain.Download) {
		return s.give(ctx, d, domain.ProblemRights)
	}
	settings := s.cfg.Get().Downloads
	if !settings.SABnzbd.Ready() || (!d.Loaded && !settings.Prowlarr.Ready()) {
		return s.hold(ctx, d, domain.ProblemSetup, backoff(domain.ProblemSetup, 1))
	}
	if reason, err := s.ops.Decide(who, fileops.Submit); err != nil {
		return err
	} else if reason != "" {
		return s.hold(ctx, d, domain.ProblemWhatIf, waitWhatIf)
	}
	// SABnzbd first: without it, the download would only be taken off the limit.
	sab := s.ops.Reader()
	setup, err := sab.Setup(ctx)
	if err != nil {
		return s.hold(ctx, d, problemOf(err), backoff(problemOf(err), d.Checks+1))
	}
	category, ok := setup.Find(settings.Category)
	if !ok {
		return s.hold(ctx, d, domain.ProblemCategory, waitCategory)
	}
	if twin, err := s.twin(ctx, d); err != nil {
		return err
	} else if twin {
		return s.hold(ctx, d, domain.ProblemBusy, waitBusy)
	}
	data, err := s.load(ctx, d)
	if err != nil {
		return err
	}
	if data == nil {
		return nil // given up
	}
	_, secret := releases.Password(d.Release)
	job := sabnzbd.NewJob{Name: jobName(d), File: jobFile(d.ID), Password: secret, Category: category.Name, Data: data}
	public, err := s.sight(ctx, domain.AnyoneActor())
	if err != nil {
		return err
	}
	known, active, veiled, err := s.sameName(ctx, sab, job.Name, func(id, category, storage string) (bool, error) {
		mine, err := s.store.DownloadsByJob(ctx, []string{id})
		if err != nil {
			return false, err
		}
		return public.category(setup, category) && public.place(storage) && !slices.ContainsFunc(mine, func(o store.Download) bool { return !public.download(o) }), nil
	})
	if err != nil {
		return s.hold(ctx, d, problemOf(err), backoff(problemOf(err), d.Checks+1))
	}
	if veiled {
		return s.hold(ctx, d, domain.ProblemBusy, waitBusy) // says nothing about what is hidden
	}
	if active {
		return s.give(ctx, d, domain.ProblemSameName)
	}
	// From here on nobody can be sure any more, so that is what gets stored first.
	moved, err := s.store.MoveDownload(ctx, d.ID, []domain.DownloadState{domain.DownloadWaiting}, store.DownloadChange{State: domain.DownloadSubmitting, KnownJobs: known, Category: category.Name, Percent: 0, Checks: 0, Submitted: true})
	if err != nil || !moved {
		return err
	}
	id, reason, err := s.ops.SubmitJob(ctx, who, job)
	// The answer has to be stored even while the process is shutting down.
	keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	from := []domain.DownloadState{domain.DownloadSubmitting}
	switch {
	case reason != "":
		_, err = s.store.MoveDownload(keep, d.ID, from, store.DownloadChange{State: domain.DownloadWaiting, Problem: domain.ProblemWhatIf, Percent: -1, Checks: -1})
		return errors.Join(err, tasks.Later(errors.New(domain.ProblemWhatIf), waitWhatIf))
	case err == nil:
		_, err = s.store.MoveDownload(keep, d.ID, from, store.DownloadChange{State: domain.DownloadQueued, Job: id, Percent: 0, Checks: 0})
		if err == nil {
			s.logDownload(d, "release handed over")
			s.live.nudge()
		}
		return err
	case errors.Is(err, sabnzbd.ErrNotSent), errors.Is(err, sabnzbd.ErrDenied), errors.Is(err, sabnzbd.ErrHost):
		problem := problemOf(err)
		if _, err := s.store.MoveDownload(keep, d.ID, from, store.DownloadChange{State: domain.DownloadWaiting, Problem: problem, Percent: -1, Checks: 1}); err != nil {
			return err
		}
		return tasks.Later(errors.New(problem), backoff(problem, 1))
	case errors.Is(err, sabnzbd.ErrRejected):
		_, err = s.store.MoveDownload(keep, d.ID, from, store.DownloadChange{State: domain.DownloadFailed, Problem: domain.ProblemRejected, Percent: -1, Checks: -1})
		return err
	}
	if _, err := s.store.MoveDownload(keep, d.ID, from, store.DownloadChange{State: domain.DownloadUnclear, Percent: -1, Checks: 0}); err != nil {
		return err
	}
	s.logDownload(d, "hand-over without an answer, SABnzbd is searched for the job")
	return tasks.Later(errors.New("unclear"), 5*time.Second)
}

func (s *Service) logDownload(d store.Download, message string) {
	if !d.Concealed {
		s.log.Info(message, "download", d.ID)
	}
}

// load returns the NZB file, from the last attempt if possible: every other time
// counts against the limit of the indexer. It returns nothing if the download is given
// up.
func (s *Service) load(ctx context.Context, d store.Download) ([]byte, error) {
	if d.Loaded {
		return s.store.NZB(ctx, d.ID)
	}
	ixs, err := s.budgets(ctx, 10*time.Second)
	if err != nil {
		return nil, s.hold(ctx, d, problemOf(err), backoff(problemOf(err), d.Checks+1))
	}
	i := slices.IndexFunc(ixs, func(ix IndexerState) bool { return ix.ID == d.IndexerID })
	if i < 0 || !ixs[i].Enabled {
		return nil, s.give(ctx, d, domain.ProblemExpired)
	}
	if !ixs[i].Grabs() {
		return nil, s.hold(ctx, d, domain.ProblemGrabs, waitGrabs)
	}
	if ixs[i].Blocked.After(s.now()) {
		return nil, s.hold(ctx, d, domain.ProblemIndexer, min(ixs[i].Blocked.Sub(s.now()), waitGrabs))
	}
	s.budget.grabbed(d.IndexerID)
	data, err := s.indexers(s.cfg.Get().Downloads.Prowlarr).File(ctx, d.Link, ixs[i].Host)
	switch {
	case err == nil:
		return data, s.store.SaveNZB(ctx, d.ID, data)
	case errors.Is(err, prowlarr.ErrLimit):
		return nil, s.hold(ctx, d, domain.ProblemGrabs, waitGrabs)
	case errors.Is(err, prowlarr.ErrGone):
		return nil, s.give(ctx, d, domain.ProblemExpired)
	case errors.Is(err, prowlarr.ErrFile):
		return nil, s.give(ctx, d, domain.ProblemFile)
	case errors.Is(err, prowlarr.ErrPlace):
		return nil, s.give(ctx, d, domain.ProblemPlace)
	case errors.Is(err, prowlarr.ErrIndexer):
		if d.Checks >= 5 { // each attempt counts as a download
			return nil, s.give(ctx, d, domain.ProblemIndexer)
		}
		return nil, s.hold(ctx, d, domain.ProblemIndexer, time.Duration(d.Checks+1)*2*time.Minute)
	default:
		return nil, s.hold(ctx, d, problemOf(err), backoff(problemOf(err), d.Checks+1))
	}
}

// jobName makes a name SABnzbd takes over as it is.
func jobName(d store.Download) string {
	name, _ := releases.Password(d.Release)
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune(`/\:*?"<>|{}`, r) {
			return ' '
		}
		return r
	}, name)
	r := []rune(strings.Trim(strings.Join(strings.Fields(name), " "), " ."))
	name = strings.TrimSpace(string(r[:min(len(r), 200)]))
	if plain(name) == "" {
		return fmt.Sprintf("MediaManager %d", d.ID)
	}
	return name
}

// jobFile names the uploaded file. SABnzbd keeps the name in its history.
func jobFile(id int64) string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("mediamanager-%d-%s.nzb", id, hex.EncodeToString(b[:]))
}

// plain reduces a name to what SABnzbd does not change: depending on its settings, it
// replaces dots, spaces and underscores.
func plain(name string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, name)
}

// sameName returns the jobs SABnzbd has under a name, and whether one is still being
// loaded.
func (s *Service) sameName(ctx context.Context, sab fileops.Queue, name string, public func(id, category, storage string) (bool, error)) (jobs []string, active, veiled bool, err error) {
	jobs = []string{}
	q, err := sab.Queue(ctx)
	if err != nil {
		return nil, false, false, err
	}
	going := func(id, category, storage string) error {
		active = true
		if public == nil {
			return nil
		}
		open, err := public(id, category, storage)
		veiled = veiled || !open
		return err
	}
	want := plain(name)
	for _, j := range q.Jobs {
		if plain(j.Name) == want {
			jobs = append(jobs, j.ID)
			if err := going(j.ID, j.Category, ""); err != nil {
				return nil, false, false, err
			}
		}
	}
	// The search of the history does not know that dots became spaces, so the longest
	// word has to do.
	word := ""
	for _, w := range strings.FieldsFunc(name, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }) {
		if len(w) > len(word) {
			word = w
		}
	}
	for _, archive := range []bool{false, true} {
		entries, err := sab.History(ctx, sabnzbd.HistoryQuery{Search: word, Archive: archive, Limit: 500})
		if err != nil {
			return nil, false, false, err
		}
		for _, e := range entries {
			if plain(e.Name) != want || slices.Contains(jobs, e.ID) {
				continue
			}
			jobs = append(jobs, e.ID)
			if !archive && e.Status != "completed" && e.Status != "failed" {
				if err := going(e.ID, e.Category, e.Storage); err != nil {
					return nil, false, false, err
				}
			}
		}
	}
	return jobs, active, veiled, nil
}

// resolve looks for the job of a hand-over nobody knows the end of.
func (s *Service) resolve(ctx context.Context, d store.Download) error {
	job, err := s.findJob(ctx, d)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return tasks.Later(errors.New(problemOf(err)), backoff(problemOf(err), 4))
	}
	from := []domain.DownloadState{domain.DownloadUnclear}
	if job != "" {
		_, err := s.store.MoveDownload(ctx, d.ID, from, store.DownloadChange{State: domain.DownloadQueued, Job: job, Percent: 0, Checks: 0})
		if err == nil {
			s.logDownload(d, "SABnzbd has the job")
			s.live.nudge()
		}
		return err
	}
	if d.Checks+1 >= resolveTries {
		_, err := s.store.MoveDownload(ctx, d.ID, from, store.DownloadChange{State: domain.DownloadUnclear, Problem: domain.ProblemNotFound, Percent: -1, Checks: d.Checks + 1})
		return err
	}
	if _, err := s.store.MoveDownload(ctx, d.ID, from, store.DownloadChange{State: domain.DownloadUnclear, Percent: -1, Checks: d.Checks + 1}); err != nil {
		return err
	}
	return tasks.Later(errors.New("unclear"), min(5*time.Second<<d.Checks, 5*time.Minute))
}

// findJob returns the job of a hand-over: one of the same name that was not there
// before and belongs to no other download.
func (s *Service) findJob(ctx context.Context, d store.Download) (string, error) {
	jobs, _, _, err := s.sameName(ctx, s.ops.Reader(), jobName(d), nil)
	if err != nil {
		return "", err
	}
	taken, err := s.store.DownloadJobs(ctx)
	if err != nil {
		return "", err
	}
	for _, job := range jobs {
		if _, other := taken[job]; !other && !slices.Contains(d.KnownJobs, job) && sabnzbd.ValidID(job) {
			return job, nil
		}
	}
	return "", nil
}

// Retry gives a waiting or unclear download another push. An unclear one is only handed
// over again if SABnzbd was searched just now and has no such job.
func (s *Service) Retry(ctx context.Context, actor domain.Actor, id int64) (reason string, err error) {
	if !actor.Can(domain.Download) || !actor.Approved() {
		return "", domain.ErrForbidden
	}
	d, err := s.downloadFor(ctx, actor, id)
	if err != nil {
		return "", err
	}
	if reason, err = s.ops.Decide(actor, fileops.Submit); err != nil || reason != "" {
		return reason, err
	}
	s.changing.Lock()
	defer s.changing.Unlock()
	confirm := func() error { return s.store.ConfirmDownload(ctx, d.ID, store.ConfirmedBy(actor)) }
	switch {
	case d.State == domain.DownloadWaiting && d.Problem == domain.ProblemBusy:
		return "", nil // goes on by itself
	case d.State == domain.DownloadWaiting:
		if err := confirm(); err != nil {
			return "", err
		}
	case d.State == domain.DownloadUnclear && d.Problem == domain.ProblemNotFound:
		if actor.Type != domain.ActorUser {
			return "", ErrPerson // it may lead to a second download
		}
		job, err := s.findJob(ctx, d)
		if err != nil {
			return "", ErrOffline
		}
		if err := confirm(); err != nil {
			return "", err
		}
		change := store.DownloadChange{State: domain.DownloadWaiting, Percent: -1, Checks: 0}
		if job != "" {
			change = store.DownloadChange{State: domain.DownloadQueued, Job: job, Percent: 0, Checks: 0}
		}
		if moved, err := s.store.MoveDownload(ctx, d.ID, []domain.DownloadState{domain.DownloadUnclear}, change); err != nil || !moved || job != "" {
			return "", err
		}
	default:
		return "", ErrState
	}
	return "", s.push(ctx, d, actor)
}

// push makes sure that the task of a download runs now.
func (s *Service) push(ctx context.Context, d store.Download, actor domain.Actor) error {
	t, err := s.task(TaskHandoff, TaskHandoffQuiet, d.Concealed, 2, actor)(d.ID)
	if err != nil {
		return err
	}
	if _, err := s.store.EnqueueTask(ctx, t); err != nil {
		return err
	}
	return s.queue.Hurry(ctx, t.Key)
}
