package sorting

import (
	"context"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/store"
)

// Entry is an entry of a download folder for display.
type Entry struct {
	store.IntakeItem
	Proposal
	Size   int64
	Sorted bool // MediaManager has sorted it, and nothing of it was left
}

// Main returns the video that stands for the entry, or nil.
func (e Entry) Main() *File {
	var best *File
	for _, f := range e.videos() {
		if best == nil || (f.Known() && !best.Known()) || (f.Known() == best.Known() && f.Size > best.Size) {
			best = f
		}
	}
	return best
}

// Shown is the state people see: what was sorted is not missing.
func (e Entry) Shown() string {
	if e.Sorted {
		return StateDone
	}
	return e.State
}

func sorted(item *store.IntakeItem) bool { return item.State == StateGone && item.Reason == leftSorted }

// Several reports whether the videos belong to more than one title.
func (e Entry) Several() bool {
	first := e.Main()
	return first != nil && slices.ContainsFunc(e.videos(), func(f *File) bool {
		return f.TMDBID != first.TMDBID || f.TitleKind != first.TitleKind
	})
}

// Videos counts movies and episodes.
func (e Entry) Videos() int { return len(e.videos()) }

func entryOf(item store.IntakeItem) Entry {
	e := Entry{IntakeItem: item, Proposal: proposalOf(&item)}
	if len(e.Files) == 0 {
		// Not studied yet.
		var files []Listed
		_ = json.Unmarshal(item.Listing, &files)
		for _, f := range files {
			e.Files = append(e.Files, File{Listed: f, Kind: KindOther, Action: ActionKeep})
		}
	}
	for _, f := range e.Files {
		e.Size += f.Size
	}
	if e.Sorted = sorted(&item); e.Sorted {
		e.IntakeItem.Reason = ""
	}
	return e
}

// sight is what only administrators may know about. It is worked out anew from what is
// known at the moment and never stored with an entry, where it could get lost.
type sight struct {
	folders   inventory.Hidden
	entries   map[string][]store.PlanPlace // something was done with them in a hidden folder
	downloads acquisition.Concealment
}

func (s *Service) sight(ctx context.Context) (out sight, err error) {
	if out.folders, err = s.files.Hidden(ctx); err != nil {
		return out, err
	}
	if out.downloads, err = s.downloads.Concealment(ctx); err != nil {
		return out, err
	}
	list, err := s.store.ConcealedEntries(ctx)
	out.entries = map[string][]store.PlanPlace{}
	for _, v := range list {
		at := strings.ToLower(v.Place)
		out.entries[at] = append(out.entries[at], v)
	}
	return out, err
}

// place reports whether what was at a place at some time can be known to everybody:
// neither it nor anything it is in is concealed. since is how long it had been there.
func (h sight) place(at string, when, since time.Time) bool {
	if h.folders.Inside(at) {
		return false
	}
	for ; at != "." && at != ""; at = path.Dir(at) {
		others := h.downloads.Since(at)
		if h.downloads.Of(at, since) || slices.ContainsFunc(h.entries[strings.ToLower(at)], func(v store.PlanPlace) bool {
			return !when.After(v.At) || (!v.Left && !others.After(v.At))
		}) {
			return false
		}
	}
	return true
}

func (h sight) entry(item *store.IntakeItem) bool {
	return h.place(item.Folder+"/"+item.Name, time.Now(), item.StableSince)
}

// secret reports whether an entry itself is concealed. That its download folder is hidden
// says nothing about what is in there: it is a workshop, not a safe.
func (h sight) secret(item *store.IntakeItem) bool {
	h.folders = inventory.Hidden{}
	return !h.entry(item)
}

// may reports whether somebody may know about an entry. One that has to do with a hidden
// folder does not exist for others.
func (h sight) may(actor domain.Actor, item *store.IntakeItem) bool {
	return h.sees(actor, item, proposalOf(item))
}

func (h sight) sees(actor domain.Actor, item *store.IntakeItem, p Proposal) bool {
	if actor.Administrator() {
		return true
	}
	return !item.AdminOnly && !p.Concealed && h.entry(item) && !slices.ContainsFunc(p.Files, func(f File) bool { return h.folders.Inside(f.Target) })
}

// visible returns an entry somebody may know about.
func (s *Service) visible(ctx context.Context, actor domain.Actor, id int64) (store.IntakeItem, error) {
	item, err := s.store.IntakeItem(ctx, id)
	if err != nil {
		return item, err
	}
	hidden, err := s.sight(ctx)
	if err != nil {
		return item, err
	}
	if !hidden.may(actor, &item) {
		return store.IntakeItem{}, domain.ErrNotFound
	}
	return item, nil
}

// Views of the intake.
const (
	ShowReview  = "review"
	ShowCertain = "certain"
	ShowWaiting = "waiting"
	ShowDone    = "done"
	ShowKept    = "kept"
	ShowGone    = "gone"
)

// Views is the complete list in display order.
var Views = []string{ShowReview, ShowCertain, ShowWaiting, ShowDone, ShowKept, ShowGone}

// List is one page of the intake.
type List struct {
	Entries  []Entry
	Counts   map[string]int
	Show     string
	Number   int
	Pages    int
	Total    int
	Folders  int               // download folders there are
	Problems map[string]string // by path of a download folder
	LookedAt time.Time
	Preview  string // why changes are only shown, see internal/fileops
	Settings Settings
}

const entriesPerPage = 25

func viewOf(state string) string {
	if state == StateWorking {
		return ShowCertain
	}
	return state
}

// List returns the entries somebody may see. size 0 is the usual number per page.
func (s *Service) List(ctx context.Context, actor domain.Actor, show string, page, size int) (List, error) {
	if !actor.Can(domain.LibraryView) {
		return List{}, domain.ErrForbidden
	}
	out := List{Counts: map[string]int{}, Problems: map[string]string{}, Show: show, Preview: s.Preview(ctx)}
	if !slices.Contains(Views, show) {
		out.Show = ShowReview
	}
	var err error
	if out.Settings, err = s.Settings(ctx); err != nil {
		return out, err
	}
	items, err := s.store.IntakeItems(ctx, 0)
	if err != nil {
		return out, err
	}
	hidden, err := s.sight(ctx)
	if err != nil {
		return out, err
	}
	folders, err := s.store.Folders(ctx)
	if err != nil {
		return out, err
	}
	s.mu.Lock()
	out.LookedAt = s.lookedAt
	for _, f := range folders {
		if f.Role != domain.RoleDownload || (f.AdminOnly && !actor.Administrator()) {
			continue
		}
		out.Folders++
		if code := s.problems[f.ID]; code != "" {
			out.Problems[f.Path] = code
		}
	}
	s.mu.Unlock()
	var list []store.IntakeItem
	for _, item := range items {
		if !hidden.may(actor, &item) {
			continue
		}
		view := viewOf(item.State)
		if sorted(&item) {
			view = ShowDone
		}
		out.Counts[view]++
		if view == out.Show {
			list = append(list, item)
		}
	}
	if size <= 0 {
		size = entriesPerPage
	}
	out.Total, out.Pages = len(list), max(1, (len(list)+size-1)/size)
	out.Number = max(1, min(page, out.Pages))
	from := (out.Number - 1) * size
	for _, item := range list[from:min(len(list), from+size)] {
		out.Entries = append(out.Entries, entryOf(item))
	}
	return out, nil
}

// Waiting counts the entries a person has to decide about. Every page shows it, so it can
// be some seconds old.
func (s *Service) Waiting(ctx context.Context, actor domain.Actor) (int, error) {
	if !actor.Can(domain.Sort) {
		return 0, domain.ErrForbidden
	}
	all := actor.Administrator()
	s.mu.Lock()
	c, ok := s.counted[all]
	s.mu.Unlock()
	if ok && s.now().Sub(c.at) < 5*time.Second {
		return c.n, nil
	}
	l, err := s.List(ctx, actor, ShowReview, 1, 1)
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.counted == nil {
		s.counted = map[bool]count{}
	}
	s.counted[all] = count{l.Counts[ShowReview], s.now()}
	return l.Counts[ShowReview], nil
}

// Detail is one entry with everything somebody needs to decide.
type Detail struct {
	Entry
	Choice  Choice
	Folders []domain.Folder // where it can go
	Plans   []domain.Plan   // what was done with it, the newest first
	Preview string
	CanAsk  bool
	// Problem says why targets could not be worked out.
	Problem string
	// Neighbours are entries that can be named together with this one, Together those that were.
	Neighbours []Neighbour
	Together   []Entry
	// Similar are directories with almost the name of the new one.
	Similar []string
}

// Detail returns one entry the way somebody may see it.
func (s *Service) Detail(ctx context.Context, actor domain.Actor, id int64) (Detail, error) {
	if !actor.Can(domain.LibraryView) {
		return Detail{}, domain.ErrForbidden
	}
	item, err := s.visible(ctx, actor, id)
	if err != nil {
		return Detail{}, err
	}
	d := Detail{Entry: entryOf(item), Choice: choiceOf(&item), Preview: s.Preview(ctx)}
	if settings, err := s.Settings(ctx); err == nil {
		d.CanAsk = s.mayAsk(ctx, settings, &item)
	}
	if d.Folders, err = s.targets(ctx, actor); err != nil {
		return d, err
	}
	if item.State != StateGone && item.State != StateWorking {
		quick, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		err := s.arrange(quick, actor, &item, &d.Proposal, d.Choice)
		var failed *diskError
		switch {
		case errors.As(err, &failed):
			d.Problem = failed.code
		case err != nil && ctx.Err() == nil && quick.Err() != nil:
			d.Problem = domain.ProblemTimeout
		case err != nil:
			return d, err
		}
	}
	if actor.Can(domain.Sort) && item.State != StateGone && item.State != StateWorking {
		if main := d.Main(); main != nil && !main.Known() {
			if d.Neighbours, err = s.Neighbours(ctx, actor, d.Entry); err != nil {
				return d, err
			}
		}
		if d.Together, err = s.Together(ctx, actor, d); err != nil {
			return d, err
		}
		if main := d.Main(); main != nil && main.Own() && d.Fresh {
			// Without an answer of the drive there is only no hint.
			d.Similar, _ = s.Directories(ctx, actor, d.Proposal.Folder, main.Title)
		}
	}
	plans, err := s.store.PlansFor(ctx, domain.PlanSort, ref(&item))
	if err != nil {
		return d, err
	}
	for _, p := range plans {
		full, err := s.ops.Plan(ctx, actor, p.ID)
		if errors.Is(err, domain.ErrNotFound) {
			continue
		}
		if err != nil {
			return d, err
		}
		d.Plans = append(d.Plans, full)
	}
	return d, nil
}

// Sidecars returns the paths of the files that go with a video.
func (e Entry) Sidecars(video string) []File {
	var out []File
	for _, f := range e.Files {
		if f.Kind == KindSidecar && f.Of == video && f.Action == ActionMove && strings.TrimSpace(f.Target) != "" {
			out = append(out, f)
		}
	}
	return out
}
