package acquisition

import (
	"context"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/connectors/sabnzbd"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/store"
)

// How often SABnzbd is asked: while somebody looks at it, while something is being
// loaded, and otherwise.
const (
	pollWatched = 2 * time.Second
	pollActive  = 15 * time.Second
	pollIdle    = time.Minute
	pollFiles   = 10 * time.Second
	pollHistory = 10 * time.Second
	pollSetup   = 5 * time.Minute
	watchedFor  = 10 * time.Second
	historySize = 50
)

// Health says whether a service answers.
type Health struct {
	Configured bool
	Problem    string    // a code, empty if everything is fine or nothing is known yet
	Since      time.Time // of the problem
	At         time.Time // last good answer
	Next       time.Time // next attempt while there is a problem
}

// OK reports whether the last request was answered.
func (h Health) OK() bool { return h.Configured && h.Problem == "" && !h.At.IsZero() }

func (h *Health) fail(problem string, now time.Time, wait time.Duration) {
	if h.Problem == "" {
		h.Since = now
	}
	h.Problem, h.Next = problem, now.Add(wait)
}

func (h *Health) good(now time.Time) {
	h.Problem, h.Since, h.At, h.Next = "", time.Time{}, now, time.Time{}
}

// left counts files of a job.
type left struct{ files, all int }

// live is the last known state of SABnzbd.
type live struct {
	mu      sync.Mutex
	polling sync.Mutex // one request after the other
	wake    chan struct{}

	from      config.ServiceSettings
	health    Health
	failures  int
	watched   time.Time
	queue     sabnzbd.Queue
	history   []sabnzbd.Entry
	historyAt time.Time
	setup     sabnzbd.Setup
	setupAt   time.Time
	files     map[string]left
	filesAt   time.Time
	missing   map[int64]time.Time // downloads that are nowhere to be found, since when
}

func (l *live) reset() {
	l.mu.Lock()
	l.from, l.health, l.failures = config.ServiceSettings{}, Health{}, 0
	l.queue, l.history, l.setup, l.files = sabnzbd.Queue{}, nil, sabnzbd.Setup{}, nil
	l.historyAt, l.setupAt, l.filesAt = time.Time{}, time.Time{}, time.Time{}
	l.missing = nil
	l.mu.Unlock()
	l.nudge()
}

func (l *live) nudge() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// watch notes that somebody looks at the queue.
func (l *live) watch(now time.Time) {
	l.mu.Lock()
	first := now.Sub(l.watched) > watchedFor
	l.watched = now
	wait := l.health.Problem != "" && now.Before(l.health.Next)
	l.mu.Unlock()
	if first && !wait {
		l.nudge()
	}
}

func (s *Service) watchQueue(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-s.live.wake:
		}
		_ = s.poll(ctx, false)
		timer.Stop()
		timer.Reset(s.untilNextPoll())
	}
}

func (s *Service) untilNextPoll() time.Duration {
	l, now := &s.live, s.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case !l.health.Configured:
		return pollIdle
	case l.health.Problem != "":
		return max(time.Second, l.health.Next.Sub(now))
	case now.Sub(l.watched) < watchedFor:
		return pollWatched
	case len(l.queue.Jobs) > 0:
		return pollActive
	default:
		return pollIdle
	}
}

// unknown reports whether a job has a category that was added in the meantime.
func (l *live) unknown(jobs []sabnzbd.Job) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.ContainsFunc(jobs, func(j sabnzbd.Job) bool {
		_, known := l.setup.Find(j.Category)
		return !known && j.Category != ""
	})
}

// poll reads the queue and what depends on it, and updates the downloads. With all
// set, nothing that is only a little old is good enough.
func (s *Service) poll(ctx context.Context, all bool) error {
	l := &s.live
	l.polling.Lock()
	defer l.polling.Unlock()
	from, now := s.cfg.Get().Downloads.SABnzbd, s.now()
	l.mu.Lock()
	if l.from != from {
		l.from, l.health, l.failures = from, Health{Configured: from.Ready()}, 0
		l.queue, l.history, l.setup, l.files = sabnzbd.Queue{}, nil, sabnzbd.Setup{}, nil
		l.historyAt, l.setupAt, l.filesAt = time.Time{}, time.Time{}, time.Time{}
	}
	l.health.Configured = from.Ready()
	setupAge, historyAge, filesAge := now.Sub(l.setupAt), now.Sub(l.historyAt), now.Sub(l.filesAt)
	watched := now.Sub(l.watched) < watchedFor
	before := l.queue.Jobs
	l.mu.Unlock()
	if !from.Ready() {
		return sabnzbd.ErrNotConfigured
	}

	sab := s.ops.Reader()
	fail := func(err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.from != from {
			return err
		}
		l.failures++
		problem := problemOf(err)
		if l.health.Problem != problem {
			s.log.Warn("SABnzbd is not available", "problem", problem)
		}
		l.health.fail(problem, now, backoff(problem, l.failures))
		return err
	}
	queue, err := sab.Queue(ctx)
	if err != nil {
		return fail(err)
	}
	var setup *sabnzbd.Setup
	if all || setupAge >= pollSetup || (setupAge >= 10*time.Second && l.unknown(queue.Jobs)) {
		v, err := sab.Setup(ctx)
		if err != nil {
			return fail(err)
		}
		setup = &v
	}
	var history []sabnzbd.Entry
	readHistory := all || historyAge >= pollIdle || (watched && historyAge >= pollHistory) || lost(before, queue.Jobs)
	if readHistory {
		if history, err = sab.History(ctx, sabnzbd.HistoryQuery{Limit: historySize}); err != nil {
			return fail(err)
		}
	}
	files := map[string]left{}
	readFiles := watched && filesAge >= pollFiles
	if readFiles {
		for _, j := range queue.Jobs[:min(len(queue.Jobs), 3)] {
			if n, all, err := sab.FilesLeft(ctx, j.ID); err == nil {
				files[j.ID] = left{n, all}
			}
		}
	}

	l.mu.Lock()
	if l.from != from {
		l.mu.Unlock()
		return nil
	}
	recovered := l.health.Problem != "" || l.health.At.IsZero()
	if l.health.Problem != "" {
		s.log.Info("SABnzbd is available again")
	}
	l.health.good(now)
	l.failures, l.queue = 0, queue
	if setup != nil {
		l.setup, l.setupAt = *setup, now
	}
	news := false
	if readHistory {
		news = !slices.EqualFunc(l.history, history, func(a, b sabnzbd.Entry) bool { return a.ID == b.ID && a.Status == b.Status && a.Storage == b.Storage })
		l.history, l.historyAt = history, now
	}
	if readFiles {
		l.files, l.filesAt = files, now
	}
	l.mu.Unlock()
	if recovered {
		s.carryOn(ctx)
	}
	if err := s.follow(ctx, sab, queue); err != nil && ctx.Err() == nil {
		s.log.Error("state of downloads could not be updated", "err", err)
	}
	if news && s.arrived != nil {
		s.arrived()
	}
	return nil
}

// lost reports whether a job is not in the queue any more.
func lost(before, now []sabnzbd.Job) bool {
	there := map[string]bool{}
	for _, j := range now {
		there[j.ID] = true
	}
	for _, j := range before {
		if !there[j.ID] {
			return true
		}
	}
	return false
}

// goneAfter is how long a job has to be missing until it counts as removed.
const goneAfter = 30 * time.Second

// follow updates the stored downloads from the queue and the history.
func (s *Service) follow(ctx context.Context, sab interface {
	History(context.Context, sabnzbd.HistoryQuery) ([]sabnzbd.Entry, error)
}, queue sabnzbd.Queue) error {
	release, err := s.cfg.Gate().Enter()
	if err != nil {
		return nil //nolint:nilerr // a reset is running, the next round is soon enough
	}
	defer release()
	active, err := s.store.ActiveDownloads(ctx)
	if err != nil {
		return err
	}
	jobs := map[string]sabnzbd.Job{}
	for _, j := range queue.Jobs {
		jobs[j.ID] = j
	}
	var away []store.Download
	for _, d := range active {
		if !d.State.Submitted() || d.Job == "" {
			continue
		}
		j, ok := jobs[d.Job]
		if !ok {
			away = append(away, d)
			continue
		}
		s.found(d.ID)
		c := store.DownloadChange{State: domain.DownloadQueued, Percent: percent(j), Checks: -1}
		if j.Status == "downloading" && j.Left < j.Size {
			c.State = domain.DownloadRunning
		}
		if d.Category != "" && !strings.EqualFold(j.Category, d.Category) {
			c.Problem = domain.ProblemOtherPlace
		}
		if err := s.update(ctx, d, c); err != nil {
			return err
		}
	}
	for len(away) > 0 {
		part := away[:min(len(away), 50)]
		away = away[len(part):]
		ids := make([]string, len(part))
		for i, d := range part {
			ids[i] = d.Job
		}
		entries := map[string]sabnzbd.Entry{}
		for _, archive := range []bool{false, true} {
			list, err := sab.History(ctx, sabnzbd.HistoryQuery{IDs: ids, Limit: len(ids), Archive: archive})
			if err != nil {
				return nil //nolint:nilerr // reported by the next round
			}
			for _, e := range list {
				if _, ok := entries[e.ID]; !ok {
					entries[e.ID] = e
				}
			}
			if len(entries) >= len(ids) {
				break
			}
		}
		for _, d := range part {
			e, ok := entries[d.Job]
			if !ok {
				if s.lostFor(d.ID) >= goneAfter {
					if err := s.update(ctx, d, store.DownloadChange{State: domain.DownloadGone, Percent: -1, Checks: -1}); err != nil {
						return err
					}
				}
				continue
			}
			s.found(d.ID)
			c := store.DownloadChange{State: domain.DownloadProcessing, Percent: 100, Checks: -1, Problem: d.Problem}
			switch e.Status {
			case "completed":
				c.State, c.Storage = domain.DownloadDone, e.Storage
			case "failed":
				c.State, c.Problem, c.Message = domain.DownloadFailed, domain.ProblemLoad, remark(e.Failure)
			}
			if err := s.update(ctx, d, c); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) update(ctx context.Context, d store.Download, c store.DownloadChange) error {
	if c.State == d.State && c.Problem == d.Problem && (c.Percent == d.Percent || c.Percent < 0) {
		return nil
	}
	_, err := s.store.MoveDownload(ctx, d.ID, []domain.DownloadState{domain.DownloadQueued, domain.DownloadRunning, domain.DownloadProcessing}, c)
	if err == nil && c.State != d.State && !c.State.Active() && !d.Concealed {
		s.log.Info("download ended", "download", d.ID, "state", c.State)
	}
	return err
}

func (s *Service) found(id int64) {
	s.live.mu.Lock()
	defer s.live.mu.Unlock()
	delete(s.live.missing, id)
}

func (s *Service) lostFor(id int64) time.Duration {
	s.live.mu.Lock()
	defer s.live.mu.Unlock()
	if s.live.missing == nil {
		s.live.missing = map[int64]time.Time{}
	}
	since, ok := s.live.missing[id]
	if !ok {
		since = s.now()
		s.live.missing[id] = since
	}
	return s.now().Sub(since)
}

func percent(j sabnzbd.Job) int {
	if j.Size <= 0 {
		return 0
	}
	return int(max(0, min(100, 100*(j.Size-j.Left)/j.Size)))
}

// remark shortens what SABnzbd says about a failure and leaves out addresses.
func remark(text string) string {
	words := strings.Fields(text)
	kept := words[:0]
	for _, w := range words {
		if !strings.Contains(w, "://") && !strings.Contains(w, "/") {
			kept = append(kept, w)
		}
	}
	r := []rune(strings.Join(kept, " "))
	return string(r[:min(len(r), 200)])
}

// target is the folder a job ends up in, relative to the root of the media folders.
// SABnzbd is expected to see them under the same path.
func target(root, dir string) (string, bool) {
	root, dir = path.Clean(root), path.Clean(dir)
	if !path.IsAbs(dir) || !strings.HasPrefix(dir, strings.TrimSuffix(root, "/")+"/") {
		return "", false
	}
	return strings.TrimPrefix(dir, strings.TrimSuffix(root, "/")+"/"), true
}
