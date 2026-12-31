package acquisition

import (
	"context"

	"github.com/daknoblo/MediaManager/internal/domain"
)

// Loading returns how much of the jobs somebody may know about is loaded, in percent. It
// reports false if nothing is being loaded, and asks nobody: the last known queue counts.
func (s *Service) Loading(ctx context.Context, actor domain.Actor) (percent int, busy bool, err error) {
	if !actor.Can(domain.LibraryView) {
		return 0, false, domain.ErrForbidden
	}
	l := &s.live
	l.mu.Lock()
	idle := len(l.queue.Jobs) == 0 || l.queue.Paused || l.health.Problem != ""
	l.mu.Unlock()
	if idle {
		return 0, false, nil
	}
	jobs, _, err := s.visible(ctx, actor)
	if err != nil {
		return 0, false, err
	}
	var size, left int64
	for _, j := range jobs {
		if j.Status == "paused" {
			continue
		}
		busy = busy || j.Status == "downloading"
		size, left = size+j.Size, left+j.Left
	}
	if size <= 0 {
		return 0, busy, nil
	}
	return int(100 * (size - left) / size), busy, nil
}

// Searching reports whether a task looks for releases and somebody may know about it. Only
// people who load releases do: most searches start because of a wish.
func (s *Service) Searching(ctx context.Context, actor domain.Actor, t domain.Task) (bool, error) {
	if !actor.Can(domain.Download) {
		return false, nil
	}
	switch t.Type {
	case TaskSearch, TaskSearchHidden:
	default:
		return false, nil
	}
	id, err := taskID(t)
	if err != nil {
		return false, err
	}
	q, err := s.store.Search(ctx, id)
	if err != nil {
		return false, err
	}
	see, err := s.sight(ctx, actor)
	return err == nil && see.search(q), err
}
