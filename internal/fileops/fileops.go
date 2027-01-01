// Package fileops is the only place where MediaManager changes something outside
// of itself: media files, jobs of SABnzbd and scans of media servers. Whoever wants an
// effect, a person, a program or a background task, comes through here, and here alone
// it is decided whether it happens or is only shown.
package fileops

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/connectors/jellyfin"
	"github.com/daknoblo/MediaManager/internal/connectors/sabnzbd"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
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

	MoveFile    Action = "file.move"     // sort a file into the library
	DeleteFile  Action = "file.delete"   // delete a media file for good
	DeleteTitle Action = "title.delete"  // delete all files of a title
	Rescan      Action = "server.rescan" // have media servers read their libraries again
)

// Reasons why something is only shown.
const (
	WhatIf             = "what_if"
	AgentsMayNotDelete = "agent_delete_disabled"
	ReadOnly           = "read_only" // the media are mounted for reading only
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
	case MoveFile, Rescan:
		return actor.Can(domain.Sort)
	case DeleteFile:
		return actor.Can(domain.Delete)
	case DeleteTitle:
		// Only somebody who is signed in, whatever a program is allowed to do otherwise.
		return actor.Type == domain.ActorUser && actor.Can(domain.Delete) && actor.Can(domain.LibraryView)
	default:
		return false
	}
}

// loads reports whether an action only concerns what SABnzbd is loading. Nothing that is
// there disappears with it.
func loads(a Action) bool {
	switch a {
	case Submit, Pause, Resume, Priority, Remove:
		return true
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
	if safety.WhatIf && (!safety.LoadInPreview || !loads(a)) {
		return WhatIf, nil
	}
	if (a == Delete || a == DeleteFile) && actor.Type == domain.ActorAgent && !safety.AgentsMayDelete {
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

// Changed is a file a media server should look at, by the path it has there.
type Changed struct {
	Path string
	Gone bool
}

// Rescan asks media servers to look at what is different and returns which did. what says
// that for one server; without an answer it reads its libraries again.
func (s *Service) Rescan(ctx context.Context, actor domain.Actor, what func(source string) []Changed) (asked []string, reason string, err error) {
	if reason, err = s.Decide(actor, Rescan); err != nil || reason != "" {
		return nil, reason, err
	}
	for _, src := range s.settings().Sources {
		if src.Type != media.Jellyfin || !src.Enabled || src.Jellyfin.URL == "" || src.Jellyfin.APIKey == "" {
			continue
		}
		c := jellyfin.New(src.Jellyfin.URL, src.Jellyfin.APIKey)
		var list []jellyfin.Update
		if what != nil {
			for _, v := range what(src.ID) {
				kind := jellyfin.UpdateCreated
				if v.Gone {
					kind = jellyfin.UpdateDeleted
				}
				list = append(list, jellyfin.Update{Path: v.Path, Kind: kind})
			}
		}
		failed := errors.New("nothing to report")
		if len(list) > 0 {
			failed = c.Updated(ctx, list)
		}
		if failed != nil {
			failed = c.Refresh(ctx)
		}
		if failed != nil {
			err = errors.Join(err, failed)
			continue
		}
		asked = append(asked, src.ID)
	}
	return asked, "", err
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

func planOf(t domain.Task) (string, error) {
	var p struct {
		Plan string `json:"plan"`
	}
	err := json.Unmarshal(t.Payload, &p)
	return p.Plan, err
}
