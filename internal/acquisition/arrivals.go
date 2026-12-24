package acquisition

import (
	"context"
	"path"
	"strings"

	"github.com/daknoblo/MediaManager/internal/connectors/sabnzbd"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/store"
)

// How far SABnzbd is with an entry of a download folder.
const (
	ArrivalUnknown = ""       // it knows nothing about it
	ArrivalBusy    = "busy"   // still loading, repairing or unpacking
	ArrivalDone    = "done"   // complete
	ArrivalFailed  = "failed" // it could not be completed
)

// Arrival is what is known about an entry of a download folder.
type Arrival struct {
	State string
	// Download is set if MediaManager requested it. Its title is known then.
	Download *Download
}

// Arrivals is a picture of the downloads at one moment.
type Arrivals struct {
	root    string
	current bool // SABnzbd answers
	jobs    []sabnzbd.Job
	history []sabnzbd.Entry
	stored  []store.Download
}

// Arrivals returns what SABnzbd and the stored downloads say. It asks nobody.
func (s *Service) Arrivals(ctx context.Context) (Arrivals, error) {
	stored, err := s.store.Downloads(ctx, 500)
	if err != nil {
		return Arrivals{}, err
	}
	s.live.mu.Lock()
	defer s.live.mu.Unlock()
	return Arrivals{root: s.files.Root(), current: s.live.health.OK(), jobs: s.live.queue.Jobs, history: s.live.history, stored: stored}, nil
}

// Of returns what is known about an entry. at is its path below the root. Only a job that
// ended exactly there says something about it: next to one that ended somewhere below there
// can be others.
func (a Arrivals) Of(at string) Arrival {
	name := path.Base(at)
	var out Arrival
	for i, d := range a.stored {
		if to, ok := target(a.root, d.Storage); ok && d.State == domain.DownloadDone && strings.EqualFold(at, to) {
			out = Arrival{State: ArrivalDone, Download: &a.stored[i]}
			break
		}
		if d.State.Active() && strings.EqualFold(releaseOf(d.Release), releaseOf(name)) {
			// Without an answer of SABnzbd nobody knows whether it is complete.
			return Arrival{State: ArrivalBusy, Download: &a.stored[i]}
		}
	}
	for _, j := range a.jobs {
		if strings.EqualFold(releaseOf(j.Name), releaseOf(name)) {
			return Arrival{State: ArrivalBusy, Download: out.Download}
		}
	}
	for _, e := range a.history {
		to, ok := target(a.root, e.Storage)
		if (!ok || !covers(at, to)) && !strings.EqualFold(releaseOf(e.Name), releaseOf(name)) {
			continue
		}
		switch e.Status {
		case "completed":
			if ok && strings.EqualFold(at, to) {
				out.State = ArrivalDone
			}
		case "failed":
			if out.State == ArrivalUnknown {
				out.State = ArrivalFailed
			}
		default:
			return Arrival{State: ArrivalBusy, Download: out.Download}
		}
		break // the newest one counts
	}
	return out
}

// covers reports whether a job ended in an entry of the folder.
func covers(entry, storage string) bool {
	entry, storage = strings.ToLower(entry), strings.ToLower(storage)
	return entry == storage || strings.HasPrefix(storage, entry+"/")
}

// releaseOf makes names comparable: SABnzbd can replace dots and spaces.
func releaseOf(name string) string {
	return strings.Join(strings.FieldsFunc(strings.TrimSuffix(name, ".nzb"), func(r rune) bool { return r == '.' || r == ' ' || r == '_' }), " ")
}

// OnArrival registers what happens when SABnzbd finished something. Configure before Run.
func (s *Service) OnArrival(fn func()) { s.arrived = fn }
