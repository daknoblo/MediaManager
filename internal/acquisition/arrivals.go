package acquisition

import (
	"context"
	"path"
	"slices"
	"strings"
	"time"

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
		if d.State.Active() && plain(jobName(d)) == plain(name) {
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

// Concealment knows the entries of download folders that belong to downloads only
// administrators may know about, from the moment they were requested.
type Concealment struct {
	active map[string]bool      // names of jobs that are going on
	names  map[string]bool      // of jobs that ended nobody knows where
	places map[string]bool      // where others ended
	others map[string]time.Time // where later downloads of somebody else ended, and when
}

// Concealment returns what is known at the moment. A later download of somebody else
// under the same name or at the same place is theirs.
func (s *Service) Concealment(ctx context.Context) (Concealment, error) {
	list, err := s.store.DownloadsSinceConcealed(ctx)
	if err != nil || len(list) == 0 {
		return Concealment{}, err
	}
	folders, err := s.store.Folders(ctx)
	if err != nil {
		return Concealment{}, err
	}
	return concealment(s.files.Root(), folders, list), nil
}

// concealment goes through downloads, the oldest first. An entry stays concealed until
// there is proof that it belongs to somebody else: a later download that ended exactly
// there. A job that is missing, or a request that did not get that far, proves nothing.
func concealment(root string, folders []domain.Folder, list []store.Download) Concealment {
	out := NewConcealment(nil, nil)
	for _, d := range list {
		at, known := target(root, d.Storage)
		known = known && !slices.ContainsFunc(folders, func(f domain.Folder) bool { return covers(at, f.Path) }) // a folder is no entry
		at = strings.ToLower(at)
		switch {
		case d.Concealed && known:
			out.places[at] = true
			delete(out.others, at)
		case d.Concealed && d.State.Active():
			out.active[plain(jobName(d))] = true
		case d.Concealed:
			out.names[plain(jobName(d))] = true
		case known:
			delete(out.places, at)
			out.others[at] = d.FinishedAt
		}
	}
	return out
}

// NewConcealment takes names of jobs and places below the root.
func NewConcealment(jobs, places []string) Concealment {
	out := Concealment{active: map[string]bool{}, names: map[string]bool{}, places: map[string]bool{}, others: map[string]time.Time{}}
	for _, j := range jobs {
		out.names[plain(j)] = true
	}
	for _, p := range places {
		out.places[strings.ToLower(p)] = true
	}
	return out
}

// named reports whether the name of an entry can come from a job: SABnzbd adds a number if
// the name is taken, and a single file has an extension.
func named(at string, job func(plain string) bool) bool {
	name := path.Base(at)
	if job(plain(name)) {
		return true
	}
	ext := path.Ext(name)
	return ext != "" && job(plain(strings.TrimSuffix(name, ext)))
}

// Of reports whether an entry is concealed. at is its path below the root. While a job of
// that name is going on, it counts more than what was at its place before.
func (c Concealment) Of(at string) bool {
	in := func(names map[string]bool) bool {
		return len(names) > 0 && named(at, func(n string) bool { return n != "" && names[n] })
	}
	if c.places[strings.ToLower(at)] || in(c.active) {
		return true
	}
	return c.Since(at).IsZero() && in(c.names)
}

// Since returns since when an entry belongs to somebody else for sure, if it does.
func (c Concealment) Since(at string) time.Time { return c.others[strings.ToLower(at)] }
