// Package refresher keeps the title model current: it requests outdated titles
// again in small steps and removes what nobody needs any more.
package refresher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/daknoblo/MediaManager/internal/activity"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/maintenance"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/tasks"
	"github.com/daknoblo/MediaManager/internal/titles"
)

// Task types of this package.
const (
	TaskRefresh = "metadata.refresh"
	TaskCleanup = "metadata.cleanup"
)

// Lane is shared by all tasks that mainly wait for TMDB.
const Lane = "tmdb"

// Refresher refreshes and cleans up stored metadata as tasks.
type Refresher struct {
	cfg        *config.Manager
	store      *store.Store
	titles     *titles.Service
	queue      *tasks.Queue
	log        *slog.Logger
	activities *activity.Tracker
}

// maxBatch bounds one run, however much is stored.
const maxBatch = 500

// cleanupHour is the local hour of day (24h) at which the nightly cleanup runs.
const cleanupHour = 3

type refreshPayload struct {
	Manual bool `json:"manual,omitempty"`
}

// New creates a Refresher and registers its tasks.
func New(cfg *config.Manager, st *store.Store, model *titles.Service, queue *tasks.Queue, log *slog.Logger, activities *activity.Tracker) *Refresher {
	if log == nil {
		log = slog.Default()
	}
	r := &Refresher{cfg: cfg, store: st, titles: model, queue: queue, log: log, activities: activities}
	// Both only make stored data more current, so they can be repeated. What an
	// interrupted refresh already renewed is no longer due.
	queue.Handle(TaskRefresh, tasks.Handler{Lane: Lane, MaxAttempts: 1, Run: func(ctx context.Context, t domain.Task) error {
		var p refreshPayload
		if err := json.Unmarshal(t.Payload, &p); err != nil {
			return tasks.Permanent(err)
		}
		return r.refresh(ctx, p.Manual)
	}})
	queue.Handle(TaskCleanup, tasks.Handler{Lane: Lane, MaxAttempts: 3, Run: func(ctx context.Context, _ domain.Task) error {
		return r.cleanup(ctx)
	}})
	queue.Plan(TaskRefresh, tasks.Timetable{Type: TaskRefresh, Every: func() time.Duration {
		cache := cfg.Get().Cache
		if !cache.RefreshEnabled {
			return 0
		}
		return time.Duration(max(1, cache.RefreshIntervalMinutes)) * time.Minute
	}})
	queue.Plan(TaskCleanup, tasks.Timetable{Type: TaskCleanup, At: nextCleanup})
	return r
}

// Trigger queues one manual batch, even when automatic refresh is disabled.
func (r *Refresher) Trigger(ctx context.Context) error {
	if r.cfg.Get().TMDB.APIKey == "" {
		return errors.New("TMDB must be configured")
	}
	if r.Busy(ctx) {
		return maintenance.ErrBusy
	}
	_, err := r.queue.Enqueue(ctx, tasks.Request{Type: TaskRefresh, Key: TaskRefresh + ":manual", Payload: refreshPayload{Manual: true}, Priority: 1})
	return err
}

// Busy reports whether a refresh or cleanup is running or about to.
func (r *Refresher) Busy(ctx context.Context) bool {
	return r.queue.Active(ctx, TaskRefresh) || r.queue.Active(ctx, TaskCleanup)
}

// nextCleanup returns the next cleanupHour after now in local time.
func nextCleanup(now time.Time) time.Time {
	next := time.Date(now.Year(), now.Month(), now.Day(), cleanupHour, 0, 0, 0, now.Location())
	if !next.After(now) {
		next = next.AddDate(0, 0, 1)
	}
	return next
}

// usedSince is the oldest use that still counts as needed.
func usedSince(cache config.CacheSettings) time.Time {
	days := cache.CleanupMaxAgeDays
	if days <= 0 {
		days = 30
	}
	return time.Now().AddDate(0, 0, -days)
}

// refresh requests outdated entries again, at most the configured share of the
// model per run. A manual run also renews entries that are still fresh.
func (r *Refresher) refresh(ctx context.Context, manual bool) error {
	settings := r.cfg.Get()
	run := r.activities.Start(activity.Cache)
	outcome := activity.Failed
	defer func() { run.Finish(ctx, outcome, 0) }()
	run.Phase(activity.Refresh, -1)
	if settings.TMDB.APIKey == "" {
		outcome = activity.Waiting
		return nil
	}
	since := usedSince(settings.Cache)
	count, _, err := r.store.ModelEntries(ctx, since)
	if err != nil {
		run.Report(activity.Diagnostic{Reason: activity.StorageUnavailable, Severity: activity.Error})
		return err
	}
	batch := min(max(1, count*min(max(1, settings.Cache.RefreshPercent), 100)/100), maxBatch)
	due, err := r.titles.Due(ctx, since, batch, manual)
	if err != nil {
		run.Report(activity.Diagnostic{Reason: activity.StorageUnavailable, Severity: activity.Error})
		return err
	}
	// Progress and logs count and name shared titles only. What a single person
	// follows is nobody else's business.
	shared := 0
	for _, d := range due {
		if d.Shared {
			shared++
		}
	}
	run.Phase(activity.Refresh, shared)

	var refreshed, failed int
	for _, d := range due {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		work := ctx
		if d.Shared {
			work = activity.WithRun(ctx, run)
		}
		err := r.titles.Refresh(work, d)
		if err == nil {
			if d.Shared {
				refreshed++
				run.Advance(false, false)
			}
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, titles.ErrRateLimited) {
			// The rest stays due and is picked up by the next run.
			r.log.Info("metadata refresh paused, TMDB asked for fewer requests")
			run.Problem(activity.CacheUnavailable, activity.Warning)
			outcome = activity.Completed
			return nil
		}
		if d.Shared {
			run.Report(activity.Diagnostic{Reason: activity.CacheUnavailable, Severity: activity.Error, Query: duePath(d), Current: d.Name})
			run.Advance(true, false)
			failed++
			r.log.Warn("metadata refresh failed", "path", duePath(d), "error", err)
		}
		if err := r.store.RefreshFailed(ctx, d); err != nil {
			run.Problem(activity.StorageUnavailable, activity.Error)
			return err
		}
	}
	outcome = activity.Completed
	if shared > 0 {
		r.log.Info("metadata refreshed", "refreshed", refreshed, "failed", failed)
	}
	return nil
}

func duePath(d store.Due) string {
	switch {
	case d.Kind == store.DueCollection:
		return fmt.Sprintf("/collection/%d", d.TMDBID)
	case d.Kind == store.DueSeason:
		return fmt.Sprintf("/tv/%d/season/%d", d.TMDBID, d.Season)
	case d.Media == media.MediaMovie:
		return fmt.Sprintf("/movie/%d", d.TMDBID)
	default:
		return fmt.Sprintf("/tv/%d", d.TMDBID)
	}
}

// cleanup removes titles and cached lists nobody has used for the configured
// number of days. Titles on somebody's list stay.
func (r *Refresher) cleanup(ctx context.Context) error {
	cache := r.cfg.Get().Cache
	if !cache.CleanupEnabled {
		return nil
	}
	run := r.activities.Start(activity.Cache)
	outcome := activity.Failed
	defer func() { run.Finish(ctx, outcome, 0) }()
	run.Phase(activity.Cleanup, -1)
	cutoff := usedSince(cache)
	lists, err := r.store.TMDBCachePrune(ctx, cutoff)
	var removed int64
	if err == nil {
		removed, err = r.store.PruneTitles(ctx, cutoff)
	}
	if err != nil {
		run.Report(activity.Diagnostic{Reason: activity.StorageUnavailable, Severity: activity.Error})
		return err
	}
	if lists+removed > 0 {
		r.log.Info("metadata cleaned up")
	}
	outcome = activity.Completed
	return nil
}
