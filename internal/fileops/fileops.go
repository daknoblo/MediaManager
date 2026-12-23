// Package fileops is the only place where MediaManager changes something outside
// of itself. Today these are jobs of SABnzbd. Whoever wants an effect, a person, a
// program or a background task, comes through here, and here alone it is decided
// whether it happens or is only shown.
package fileops

import (
	"context"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/connectors/sabnzbd"
	"github.com/daknoblo/MediaManager/internal/domain"
)

// Action is something with an effect outside MediaManager.
type Action string

const (
	Submit   Action = "submit"   // hand over a job
	Pause    Action = "pause"    //
	Resume   Action = "resume"   //
	Priority Action = "priority" //
	Remove   Action = "remove"   // take a job off the queue, its files stay
	Delete   Action = "delete"   // take a job off the queue together with its files
)

// Reasons why something is only shown.
const (
	WhatIf             = "what_if"
	AgentsMayNotDelete = "agent_delete_disabled"
)

// Queue is the part of SABnzbd that only reads.
type Queue interface {
	Queue(ctx context.Context) (sabnzbd.Queue, error)
	History(ctx context.Context, q sabnzbd.HistoryQuery) ([]sabnzbd.Entry, error)
	FilesLeft(ctx context.Context, job string) (left, all int, err error)
	Setup(ctx context.Context) (sabnzbd.Setup, error)
}

// Service decides about effects and causes them.
type Service struct {
	settings func() config.Settings
}

// New builds the service. The settings are read again for every decision.
func New(cfg *config.Manager) *Service { return &Service{settings: cfg.Get} }

// Reader returns access to SABnzbd for reading.
func (s *Service) Reader() Queue { return s.client() }

// ReaderFor returns access to a SABnzbd that is not set up yet, to check it.
func ReaderFor(c config.ServiceSettings) Queue { return sabnzbd.New(c.URL, c.APIKey) }

func (s *Service) client() *sabnzbd.Client {
	c := s.settings().Downloads.SABnzbd
	return sabnzbd.New(c.URL, c.APIKey)
}

func allowed(actor domain.Actor, a Action) bool {
	switch a {
	case Submit, Pause, Resume, Priority, Remove:
		return actor.Can(domain.Download)
	case Delete:
		return actor.Can(domain.Download) && actor.Can(domain.Delete)
	default:
		return false
	}
}

// Decide reports whether an action would happen: domain.ErrForbidden without the
// permission, a reason if it would only be shown, and neither if it would happen.
// The order matters: whoever lacks the permission learns nothing about the settings.
func (s *Service) Decide(actor domain.Actor, a Action) (reason string, err error) {
	if !allowed(actor, a) {
		return "", domain.ErrForbidden
	}
	safety := s.settings().Safety
	if safety.WhatIf {
		return WhatIf, nil
	}
	if a == Delete && actor.Type == domain.ActorAgent && !safety.AgentsMayDelete {
		return AgentsMayNotDelete, nil
	}
	return "", nil
}

// SubmitJob hands a job over. The ID is empty if there is a reason.
func (s *Service) SubmitJob(ctx context.Context, actor domain.Actor, job sabnzbd.NewJob) (id, reason string, err error) {
	if reason, err = s.Decide(actor, Submit); err != nil || reason != "" {
		return "", reason, err
	}
	id, err = s.client().Add(ctx, job)
	return id, "", err
}

// Change pauses, resumes or prioritizes jobs. Without jobs it concerns the whole
// queue, which has no priority of its own.
func (s *Service) Change(ctx context.Context, actor domain.Actor, a Action, jobs []string, priority int) (reason string, err error) {
	if reason, err = s.Decide(actor, a); err != nil || reason != "" {
		return reason, err
	}
	c := s.client()
	switch {
	case a == Pause && len(jobs) == 0:
		err = c.PauseAll(ctx)
	case a == Resume && len(jobs) == 0:
		err = c.ResumeAll(ctx)
	case a == Pause:
		err = c.Pause(ctx, jobs)
	case a == Resume:
		err = c.Resume(ctx, jobs)
	case a == Priority && len(jobs) > 0:
		err = c.SetPriority(ctx, jobs, priority)
	default:
		err = domain.ErrForbidden
	}
	return "", err
}

// Take removes jobs from the queue and entries from the history. a says whether
// their files are deleted. SABnzbd never deletes finished downloads this way.
func (s *Service) Take(ctx context.Context, actor domain.Actor, a Action, queued, finished []string) (reason string, err error) {
	if a != Remove && a != Delete {
		return "", domain.ErrForbidden
	}
	if reason, err = s.Decide(actor, a); err != nil || reason != "" {
		return reason, err
	}
	c := s.client()
	if len(queued) > 0 {
		if err := c.Remove(ctx, queued, a == Delete); err != nil {
			return "", err
		}
	}
	if len(finished) > 0 {
		return "", c.Forget(ctx, finished, a == Delete)
	}
	return "", nil
}
