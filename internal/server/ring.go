package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/activity"
	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/history"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/planning"
	"github.com/daknoblo/MediaManager/internal/refresher"
	"github.com/daknoblo/MediaManager/internal/sorting"
	"github.com/daknoblo/MediaManager/internal/web"
)

// ring collects what is going on, as far as the viewer may know. Every page shows it and it is
// asked for every few seconds, so only what is known already counts: no other service is asked.
func (s *Server) ring(ctx context.Context) web.Ring {
	data, states := s.diagnosticSnapshot(ctx)
	r := web.Ring{Severity: data.Severity}
	actor := auth.ActorFrom(ctx)
	add := func(kind string, percent int) {
		if i := slices.IndexFunc(r.Works, func(w web.Work) bool { return w.Kind == kind }); i >= 0 {
			r.Works[i].Percent = max(r.Works[i].Percent, percent)
			return
		}
		r.Works = append(r.Works, web.Work{Kind: kind, Percent: percent})
	}
	for _, state := range states {
		if state.Status != activity.Running {
			continue
		}
		percent := -1
		if state.Known && state.Total > 0 {
			percent = state.Percent()
		}
		switch state.Job {
		case activity.Scan:
			add(web.WorkScan, percent)
		case activity.Sources:
			add(web.WorkSources, percent)
		case activity.Suggestions:
			add(web.WorkIdeas, percent)
		case activity.Cache:
			add(web.WorkCache, percent)
		}
	}
	if p := s.files.Progress(actor); p != nil {
		percent := -1
		if p.Total > 0 {
			percent = min(100, 100*p.Done/p.Total)
		}
		add(web.WorkFolders, percent)
	}
	if s.acquire != nil {
		if percent, busy, err := s.acquire.Loading(ctx, actor); err != nil {
			s.ringFailed(ctx, err)
		} else if busy {
			add(web.WorkDownloads, percent)
		}
	}
	running, err := s.tasks.Running(ctx)
	if err != nil {
		s.ringFailed(ctx, err)
	}
	for _, t := range running {
		s.addTask(ctx, actor, t, add)
	}
	slices.SortStableFunc(r.Works, func(a, b web.Work) int {
		return cmp.Compare(slices.Index(web.Works, a.Kind), slices.Index(web.Works, b.Kind))
	})
	return r
}

func (s *Server) addTask(ctx context.Context, actor domain.Actor, t domain.Task, add func(string, int)) {
	switch t.Type {
	case fileops.TaskFiles:
		if s.changes == nil {
			return
		}
		plan, err := s.changes.Underway(ctx, actor, t)
		if err != nil {
			s.ringFailed(ctx, err)
			return
		}
		done := 0
		for _, step := range plan.Steps {
			if step.State != domain.StepPlanned && step.State != domain.StepWorking {
				done++
			}
		}
		percent := -1
		if len(plan.Steps) > 1 {
			percent = 100 * done / len(plan.Steps)
		}
		if plan.Kind == domain.PlanSort {
			add(web.WorkSort, percent)
		} else {
			add(web.WorkDelete, percent)
		}
	case acquisition.TaskSearch, acquisition.TaskSearchHidden:
		if s.acquire == nil {
			return
		}
		if known, err := s.acquire.Searching(ctx, actor, t); err != nil {
			s.ringFailed(ctx, err)
		} else if known {
			add(web.WorkSearch, -1)
		}
	case acquisition.TaskSurvey:
		if actor.Can(domain.Download) {
			add(web.WorkSurvey, -1)
		}
	case history.TaskMatch, history.TaskDigest, planning.TaskSuggest, planning.TaskSuggestAI:
		var p struct {
			User int64 `json:"user"`
		}
		if json.Unmarshal(t.Payload, &p) == nil && p.User > 0 && p.User == actor.UserID {
			add(web.WorkMine, -1)
		}
	case planning.TaskProviders:
		add(web.WorkProviders, -1)
	case refresher.TaskCleanup, inventory.TaskCleanup, acquisition.TaskCleanup:
		add(web.WorkCleanup, -1)
	case sorting.TaskRescan, sorting.TaskReread:
		// These follow changes that can be in a hidden folder.
		if actor.Administrator() {
			add(web.WorkServers, -1)
		}
	case sorting.TaskAsk, inventory.TaskAdvice:
		if actor.Administrator() {
			add(web.WorkAI, -1)
		}
	}
}

// ringFailed logs what is no answer to a question somebody may not ask.
func (s *Server) ringFailed(ctx context.Context, err error) {
	if ctx.Err() == nil && !errors.Is(err, domain.ErrNotFound) && !errors.Is(err, domain.ErrForbidden) {
		s.log.Error("running work is unavailable", "err", err)
	}
}
