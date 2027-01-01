package usage

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/store"
)

// Reasons an import is refused.
var (
	ErrForeign = errors.New("this is no database of enhancer")
	ErrTwice   = errors.New("two libraries of enhancer for the same media folder")
)

const (
	importAge  = 30 * time.Minute
	importMost = 4 // at once
)

// Import is what can be taken over from a copy of the database of enhancer.
type Import struct {
	ID      string
	Broken  int // measurements without a usable time or size
	Folders []ImportFolder
	Targets []Target
}

// Target is a media folder something can be taken over for.
type Target struct {
	ID    int64
	Path  string
	Bytes int64 // now
}

// ImportFolder is a library of enhancer and what would be new of it.
type ImportFolder struct {
	ID     int64
	Name   string
	Path   string
	Target int64 // media folder, 0 to leave it out

	First, Last Day
	Bytes       int64 // the last measurement
	Days        int   // with a measurement
	Empty       int   // of them nothing was there, which looks like a drive that was not mounted

	// What would happen for the chosen media folder.
	New     int // days
	Later   int // since this application measures itself
	Present int // taken over before, or thinned out because they are old
	Differs bool

	Savings int
	Gained  int64
	NewSave int
	NewGain int64
	Counted int // this application has deleted the same file itself
}

type pending struct {
	Import
	by  string
	at  time.Time
	raw map[int64]store.EnhancerFolder
}

// PreviewImport reads a copy of the database, with its -wal file if there is one, and shows what
// would be taken over. Nothing is stored yet.
func (s *Service) PreviewImport(ctx context.Context, actor domain.Actor, data, wal io.Reader) (Import, error) {
	if !actor.Administrator() {
		return Import{}, domain.ErrForbidden
	}
	zone := s.zone()
	raw, err := s.store.ReadEnhancer(ctx, data, wal, s.now(), func(t time.Time) string { return DayOf(t, zone).Format(time.DateOnly) })
	if errors.Is(err, store.ErrForeign) {
		return Import{}, fmt.Errorf("%w: %w", ErrForeign, err)
	}
	if err != nil {
		return Import{}, err
	}
	p := &pending{Import: Import{ID: strings.ToLower(rand.Text()), Broken: raw.Broken}, by: actor.Key(), at: s.now(), raw: map[int64]store.EnhancerFolder{}}
	targets, err := s.targets(ctx)
	if err != nil {
		return Import{}, err
	}
	taken := map[int64]bool{}
	for _, f := range raw.Folders {
		if len(f.Sizes) == 0 && len(f.Saved) == 0 {
			continue
		}
		p.raw[f.ID] = f
		v := ImportFolder{ID: f.ID, Name: f.Name, Path: f.Path}
		// Both programs usually have the same directories, mounted somewhere else.
		for _, t := range targets {
			if !taken[t.ID] && (strings.EqualFold(path.Base(t.Path), path.Base(f.Path)) || strings.EqualFold(path.Base(t.Path), f.Name)) {
				v.Target, taken[t.ID] = t.ID, true
				break
			}
		}
		p.Folders = append(p.Folders, v)
	}
	if len(p.Folders) == 0 {
		return Import{}, ErrForeign
	}
	if err := s.plan(ctx, p); err != nil {
		return Import{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	maps.DeleteFunc(s.imports, func(_ string, v *pending) bool { return s.now().Sub(v.at) > importAge })
	if len(s.imports) >= importMost {
		clear(s.imports)
	}
	s.imports[p.ID] = p
	return p.Import, nil
}

func (s *Service) targets(ctx context.Context) ([]Target, error) {
	folders, err := s.store.Folders(ctx)
	if err != nil {
		return nil, err
	}
	var out []Target
	for _, f := range folders {
		if !f.Role.Library() {
			continue
		}
		size, err := s.store.FolderSize(ctx, f.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, Target{ID: f.ID, Path: f.Path, Bytes: size.Bytes})
	}
	return out, nil
}

// work is what an import would store.
type work struct {
	points  []store.SizePoint
	savings []store.ImportedSaving
}

// plan says what would be new for the chosen media folders.
func (s *Service) plan(ctx context.Context, p *pending) error {
	_, err := s.work(ctx, p)
	return err
}

func (s *Service) work(ctx context.Context, p *pending) (work, error) {
	var out work
	var err error
	if p.Targets, err = s.targets(ctx); err != nil {
		return out, err
	}
	all, err := s.store.SizePoints(ctx)
	if err != nil {
		return out, err
	}
	known, err := s.store.Savings(ctx)
	if err != nil {
		return out, err
	}
	deleted, err := s.store.DeletedFiles(ctx)
	if err != nil {
		return out, err
	}
	used := map[int64]bool{}
	places := map[int64]string{} // media folder of each library
	for _, v := range p.Folders {
		if at := slices.IndexFunc(p.Targets, func(t Target) bool { return t.ID == v.Target }); at >= 0 {
			places[v.ID] = p.Targets[at].Path
		}
	}
	for i := range p.Folders {
		v := &p.Folders[i]
		at := slices.IndexFunc(p.Targets, func(t Target) bool { return t.ID == v.Target })
		raw := p.raw[v.ID]
		*v = ImportFolder{ID: v.ID, Name: v.Name, Path: v.Path, Target: v.Target}
		incoming := s.incoming(raw.Sizes, v)
		for _, e := range raw.Saved {
			v.Savings++
			v.Gained += e.Gained
		}
		if at < 0 {
			v.Target = 0
			continue
		}
		target := p.Targets[at]
		if used[target.ID] {
			return out, ErrTwice
		}
		used[target.ID] = true
		v.Differs = v.Bytes > 0 && target.Bytes > 0 && (v.Bytes > target.Bytes*3/2 || v.Bytes < target.Bytes/2)
		stored := pointsOf(all[target.Path])
		fresh, later := s.fresh(stored, incoming)
		v.New, v.Later, v.Present = len(fresh), later, len(incoming)-later-len(fresh)
		for _, n := range fresh {
			out.points = append(out.points, store.SizePoint{Place: target.Path, Day: n.Day.Format(time.DateOnly), Bytes: n.Bytes, Files: n.Files})
		}
		for _, e := range raw.Saved {
			key := savingKey(raw.Path, e)
			before, there := known[key]
			switch {
			case deleted[store.Deleted{Path: target.Path + "/" + e.Path, Size: e.Size}]:
				v.Counted++
			case !there || e.At.After(before.At):
				// What was only deleted in an older copy can be replaced in this one.
				instead, seen := places[e.Instead]
				v.NewSave++
				v.NewGain += e.Gained - before.Bytes
				known[key] = store.ImportedSaving{Key: key, Place: target.Path, Instead: instead, Bytes: e.Gained, At: e.At, Concealed: !seen}
				out.savings = append(out.savings, known[key])
			}
		}
	}
	return out, nil
}

// incoming turns measurements into points and describes them.
func (s *Service) incoming(sizes []store.EnhancerSize, v *ImportFolder) []Point {
	zone := s.zone()
	var out []Point
	for _, m := range sizes {
		p := Point{Day: DayOf(m.At, zone), Bytes: m.Bytes, Files: m.Files, Imported: true}
		v.Days++
		if p.Bytes == 0 {
			v.Empty++
			continue
		}
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b Point) int { return a.Day.Compare(b.Day) })
	if n := len(out); n > 0 {
		v.First, v.Last, v.Bytes = out[0].Day, out[n-1].Day, out[n-1].Bytes
	}
	return out
}

// fresh returns the points that would be added and stay, and how many are left out because this
// application was measuring itself by then.
func (s *Service) fresh(stored, incoming []Point) (add []Point, later int) {
	own := slices.IndexFunc(stored, func(p Point) bool { return !p.Imported })
	there := map[Day]bool{}
	for _, p := range stored {
		there[p.Day] = true
	}
	all := slices.Clone(stored)
	isNew := map[Day]bool{}
	for _, p := range incoming {
		switch {
		case own >= 0 && !p.Day.Before(stored[own].Day), p.Day.After(s.today()):
			later++
		case !there[p.Day]:
			isNew[p.Day] = true
			all = append(all, p)
		}
	}
	slices.SortFunc(all, func(a, b Point) int { return a.Day.Compare(b.Day) })
	for _, p := range Thin(all, s.today()) {
		if isNew[p.Day] {
			add = append(add, p)
		}
	}
	return add, later
}

// savingKey identifies a file that is gone without keeping its name.
func savingKey(folder string, e store.EnhancerSaving) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "enhancer\x00%s\x00%s\x00%d", folder, e.Path, e.Size))
	return hex.EncodeToString(sum[:])
}

func (s *Service) pending(actor domain.Actor, id string) (*pending, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.imports[id]
	if p == nil || p.by != actor.Key() || s.now().Sub(p.at) > importAge {
		return nil, domain.ErrNotFound
	}
	copied := *p
	copied.Folders = slices.Clone(p.Folders)
	return &copied, nil
}

// ChooseImport changes the media folders of a preview. targets is by the number of the library
// in enhancer.
func (s *Service) ChooseImport(ctx context.Context, actor domain.Actor, id string, targets map[int64]int64) (Import, error) {
	if !actor.Administrator() {
		return Import{}, domain.ErrForbidden
	}
	p, err := s.pending(actor, id)
	if err != nil {
		return Import{}, err
	}
	for i := range p.Folders {
		p.Folders[i].Target = targets[p.Folders[i].ID]
	}
	if err := s.plan(ctx, p); err != nil {
		return p.Import, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.imports[id] = p
	return p.Import, nil
}

// Imported says how much was taken over.
type Imported struct {
	Days   int
	Events int
}

// ApplyImport stores what the preview has shown last. targets has to be what was shown, or
// somebody would store something without having seen it.
func (s *Service) ApplyImport(ctx context.Context, actor domain.Actor, id string, targets map[int64]int64) (Imported, bool, error) {
	if !actor.Administrator() {
		return Imported{}, false, domain.ErrForbidden
	}
	p, err := s.pending(actor, id)
	if err != nil {
		return Imported{}, false, err
	}
	for _, f := range p.Folders {
		if targets[f.ID] != f.Target {
			return Imported{}, false, nil
		}
	}
	s.measuring.Lock()
	defer s.measuring.Unlock()
	w, err := s.work(ctx, p)
	if err != nil {
		return Imported{}, false, err
	}
	var out Imported
	if out.Days, out.Events, err = s.store.ImportSizes(ctx, w.points, w.savings); err != nil {
		return Imported{}, false, err
	}
	s.mu.Lock()
	delete(s.imports, id)
	s.mu.Unlock()
	return out, true, nil
}

// ForgetImport removes everything that was taken over.
func (s *Service) ForgetImport(ctx context.Context, actor domain.Actor) error {
	if !actor.Administrator() {
		return domain.ErrForbidden
	}
	return s.store.ForgetImported(ctx)
}

// Taken reports whether something was taken over.
func (s *Service) Taken(ctx context.Context, actor domain.Actor) (bool, error) {
	if !actor.Administrator() {
		return false, domain.ErrForbidden
	}
	return s.store.HasImported(ctx)
}

// AfterReset forgets what was uploaded.
func (s *Service) AfterReset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.imports)
}
