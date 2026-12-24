package chain

import (
	"context"
	"path"
	"slices"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/releases"
	"github.com/daknoblo/MediaManager/internal/sorting"
)

// Kinds of events in the history of a title.
const (
	EventRequested = "requested" // somebody chose a release
	EventLoaded    = "loaded"
	EventFailed    = "failed"
	EventRemoved   = "removed" // it was taken out of SABnzbd
	EventMoved     = "moved"
	EventDeleted   = "deleted"
	EventStopped   = "stopped" // a file could not be changed
	EventTaken     = "taken"   // another program took it out of the download folder
)

// Event is something that happened with a title. It never says who has asked for it.
type Event struct {
	At    time.Time
	Kind  string
	Scope domain.Scope
	// Name is that of the release or file, From and To are directories below the root.
	Name, From, To string
	// Who has done it, empty if that is not known. Program is set for tokens, System if
	// MediaManager did it by itself.
	Who     string
	Program bool
	System  bool
	Why     Why
	Plan    string
	Hidden  bool // only administrators know about it
}

const mostEvents = 100

// History returns what happened with a title, the newest first.
func (s *Service) History(ctx context.Context, actor domain.Actor, kind string, id int64) ([]Event, error) {
	if !actor.Can(domain.LibraryView) {
		return nil, domain.ErrForbidden
	}
	trail, err := s.acquire.Trail(ctx, actor, kind, id)
	if err != nil {
		return nil, err
	}
	var out []Event
	requested := map[int64]bool{}
	for _, d := range trail.Downloads {
		requested[d.ID] = true
		name, _ := releases.Password(d.Release)
		e := Event{At: d.CreatedAt, Kind: EventRequested, Scope: d.Scope, Name: name, Hidden: d.Concealed}
		if actor.Can(domain.Download) {
			if e.Who = d.User; d.Agent != "" {
				e.Who, e.Program = d.Agent, true
			}
		}
		out = append(out, e)
		end := Event{At: d.FinishedAt, Scope: d.Scope, Name: name, Hidden: d.Concealed}
		switch d.State {
		case domain.DownloadDone:
			end.Kind = EventLoaded
		case domain.DownloadFailed:
			end.Kind, end.Why = EventFailed, Why{AreaDownload, d.Problem}
		case domain.DownloadGone:
			end.Kind = EventRemoved
		default:
			continue
		}
		out = append(out, end)
	}
	changes, err := s.changes.ChangesOf(ctx, actor, kind, id, mostEvents)
	if err != nil {
		return nil, err
	}
	for _, c := range changes {
		e := Event{At: c.FinishedAt, Kind: EventMoved, Name: path.Base(c.Source), From: path.Dir(c.Source), Who: c.Actor, Program: c.ActorType == domain.ActorAgent, System: c.ActorType == domain.ActorSystem, Plan: c.Plan, Hidden: c.Concealed}
		e.Scope = domain.Scope{Season: c.Note.Season}
		if len(c.Note.Episodes) == 1 {
			e.Scope.Episode = c.Note.Episodes[0]
		}
		switch {
		case c.State != domain.StepDone:
			e.Kind, e.Why = EventStopped, Why{AreaStop, c.Problem}
		case c.Step.Kind == domain.StepDelete:
			e.Kind = EventDeleted
		default:
			e.To = path.Dir(c.Target)
		}
		out = append(out, e)
	}
	tracks, err := s.sorting.Tracks(ctx, actor)
	if err != nil {
		return nil, err
	}
	for _, t := range tracks.List {
		if t.State == sorting.StateGone && !t.Sorted && (requested[t.DownloadID] || (t.Title.Kind == kind && t.Title.TMDBID == id)) {
			out = append(out, Event{At: t.Changed, Kind: EventTaken, Scope: t.Scope(), Name: t.Name})
		}
	}
	slices.SortStableFunc(out, func(a, b Event) int { return b.At.Compare(a.At) })
	return out[:min(len(out), mostEvents)], nil
}
