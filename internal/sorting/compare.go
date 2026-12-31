package sorting

import (
	"context"
	"encoding/json"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/disk"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/store"
)

// Where a file is compared with what MediaManager would have done.
const (
	OutcomeOpen      = ""          // it is still in the download folder
	OutcomeSearching = "searching" // it is not there any more, nobody knows where it is
	OutcomeSame      = "same"      // exactly where MediaManager wanted it
	OutcomeName      = "name"      // in the same directory under another name
	OutcomeTitle     = "title"     // with the same title, but in another directory of it
	OutcomeOther     = "other"     // in the same media folder with another title
	OutcomeFolder    = "folder"    // in another media folder
	OutcomeGone      = "gone"      // deleted, or nowhere to be found
	OutcomeKept      = "keptElse"  // it was to stay or to go, but is in the library
)

// Outcomes is the complete list in display order.
var Outcomes = []string{OutcomeSame, OutcomeName, OutcomeTitle, OutcomeOther, OutcomeFolder, OutcomeKept, OutcomeGone, OutcomeSearching, OutcomeOpen}

func titleOf(f File) []byte {
	raw, _ := json.Marshal(note(f))
	return raw
}

// remember notes what would happen with an entry now.
func (s *Service) remember(ctx context.Context, item *store.IntakeItem, p Proposal, by string) error {
	var list []store.SortDecision
	for _, f := range p.Files {
		d := store.SortDecision{FolderID: item.FolderID, Item: item.Name, Source: source(item, f), Size: f.Size, ModTime: f.ModTime, Action: f.Action, Target: f.Target,
			Certain: by == "" && p.Reason == "" && f.Action != ActionKeep, Confidence: f.Confidence, Reason: f.Reason, By: by, Title: titleOf(f), Concealed: item.AdminOnly || p.Concealed}
		if d.Reason == "" && f.Kind == KindVideo {
			d.Reason = p.Reason
		}
		if d.Reason == "" {
			d.Reason = f.Rule
		}
		list = append(list, d)
	}
	return s.store.SaveDecisions(ctx, list)
}

// rememberSteps notes what a person would have had done.
func (s *Service) rememberSteps(ctx context.Context, item *store.IntakeItem, p Proposal, steps []domain.Step, by string) error {
	for i := range p.Files {
		f := &p.Files[i]
		f.Action, f.Target = ActionKeep, ""
		at := source(item, *f)
		for _, v := range steps {
			switch {
			case v.Kind == domain.StepTidy || !strings.EqualFold(v.Source, at):
			case v.Kind == domain.StepDelete:
				f.Action, f.Reason = ActionDelete, ""
			default:
				f.Action, f.Target, f.Reason = ActionMove, v.Target, ""
				for _, w := range steps { // a name that was only in between
					if w.Kind == domain.StepMove && w.Source == v.Target {
						f.Target = w.Target
					}
				}
			}
		}
	}
	p.Reason = ""
	return s.remember(ctx, item, p, by)
}

// settle finds out where files are that another program took out of the download folders.
func (s *Service) settle(ctx context.Context) error {
	if err := s.store.DropOwnDecisions(ctx); err != nil {
		return err
	}
	open, err := s.store.Decisions(ctx, true, true, 5000)
	if err != nil || len(open) == 0 {
		return err
	}
	items, err := s.store.IntakeItems(ctx, 0)
	if err != nil {
		return err
	}
	folders, err := s.store.Folders(ctx)
	if err != nil {
		return err
	}
	there := map[string]Listed{}
	for i := range items {
		if items[i].State == StateGone {
			continue
		}
		var files []Listed
		_ = json.Unmarshal(items[i].Listing, &files)
		for _, f := range files {
			there[source(&items[i], File{Listed: f})] = f
		}
	}
	var library []*domain.File
	dirs := map[string][]string{} // where videos of an entry were found
	settle := func(d store.SortDecision) error { return s.store.SettleDecision(ctx, d) }
	var rest []store.SortDecision
	near := nearby{s: s, folders: folders}
	video := func(d store.SortDecision) bool { return naming.Video(path.Base(d.Source)) }
	for _, d := range open {
		if f, ok := there[d.Source]; ok {
			if !d.LeftAt.IsZero() && f.Size == d.Size && f.ModTime == d.ModTime { // it was only away for a moment
				d.LeftAt, d.Outcome, d.Found = time.Time{}, OutcomeOpen, ""
				if err := settle(d); err != nil {
					return err
				}
			}
			continue
		}
		if d.LeftAt.IsZero() {
			// It is only gone if its folder could be read.
			if s.problem(d.FolderID) != "" {
				continue
			}
			d.LeftAt, d.Outcome = s.now(), OutcomeSearching
		}
		if !video(d) {
			rest = append(rest, d)
			continue
		}
		if library == nil {
			if library, err = s.libraryFiles(ctx); err != nil {
				return err
			}
		}
		found, err := s.locate(ctx, d, library)
		if err != nil {
			return err
		}
		if found == "" {
			found = near.find(ctx, d)
		}
		if err := guard(func() error { s.judge(&d, found, folders); return nil }); err != nil {
			s.log.Error("a file is left out of the comparison", "decision", d.ID, "err", err)
			continue
		}
		if found != "" {
			dirs[d.Item] = append(dirs[d.Item], path.Dir(found))
			at := d.ModTime
			if stamp, exists, err := s.ops.Stamp(ctx, found); err == nil && exists {
				at = stamp.ModTime // whoever copied it may have given it another time
			}
			if err := s.store.CameFrom(ctx, found, d.Size, at, d.Source); err != nil {
				return err
			}
			if err := s.arrived(ctx, d, found, library, folders); err != nil {
				return err
			}
		}
		if err := settle(d); err != nil {
			return err
		}
	}
	for _, d := range rest {
		found := ""
		for _, dir := range append([]string{path.Dir(d.Target)}, dirs[d.Item]...) {
			if dir == "." || dir == "" {
				continue
			}
			at := dir + "/" + path.Base(d.Source)
			if stamp, exists, err := s.ops.Stamp(ctx, at); err == nil && exists && stamp.Size == d.Size {
				found = at
				break
			}
		}
		if err := guard(func() error { s.judge(&d, found, folders); return nil }); err != nil {
			s.log.Error("a file is left out of the comparison", "decision", d.ID, "err", err)
			continue
		}
		if err := settle(d); err != nil {
			return err
		}
	}
	return nil
}

// arrived tells the inventory about a file another program has put into the library, so that
// nobody has to wait for the next scan.
func (s *Service) arrived(ctx context.Context, d store.SortDecision, found string, library []*domain.File, folders []domain.Folder) error {
	if slices.ContainsFunc(library, func(f *domain.File) bool { return f.Folder+"/"+f.Path == found && f.Size == d.Size && f.Confirmed }) {
		return nil
	}
	stamp, exists, err := s.ops.Stamp(ctx, found)
	if err != nil || !exists || stamp.Size != d.Size {
		return nil //nolint:nilerr // the next scan knows more
	}
	var about domain.StepNote
	if err := json.Unmarshal(d.Title, &about); err != nil {
		return nil //nolint:nilerr // the scan finds out what it is
	}
	switch {
	case !agrees(about, d.Target, found, folders):
		// The next scan reads the new name. What somebody said about the old one is over as well.
		about = domain.StepNote{}
		if err := s.store.ForgetPlace(ctx, d.Source); err != nil {
			return err
		}
	case slices.ContainsFunc(library, func(f *domain.File) bool {
		return (f.Match == domain.FileManual || f.Match == domain.FileIgnored) && fileops.Alike(f.Folder+"/"+f.Path, found)
	}):
		about = domain.StepNote{} // a person has decided
	case about.Guessed:
		about = domain.StepNote{} // a language model is asked, but nothing follows from its answer alone
	}
	return s.files.Changed(ctx, domain.Step{Kind: domain.StepMove, Source: d.Source, Target: found, Stamp: stamp, Note: about})
}

// agrees reports whether another program has taken a file for the same as MediaManager. If it
// has given it another episode or title, only the new name counts: what MediaManager made of
// the old one could otherwise turn it into a version of something else.
func agrees(about domain.StepNote, target, found string, folders []domain.Folder) bool {
	if target != "" && fileops.Alike(target, found) {
		return true
	}
	for _, f := range folders {
		if len(found) <= len(f.Path) || !fileops.Alike(found[:len(f.Path)], f.Path) || found[len(f.Path)] != '/' {
			continue
		}
		n := naming.Parse(f.Role, found[len(f.Path)+1:])
		if n.TMDBID > 0 && n.TMDBID != about.TMDBID {
			return false
		}
		if !naming.Same(n.Title, about.Title) && !naming.Same(n.Title, about.Original) || (n.Year > 0 && about.Year > 0 && n.Year != about.Year) {
			return false
		}
		if about.TitleKind == media.MediaSeries {
			return n.Kind == domain.FileEpisode && n.Season == about.Season && slices.Equal(n.Episodes, about.Episodes)
		}
		return n.Kind == domain.FileMovie
	}
	return false
}

func (s *Service) problem(folder int64) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.problems[folder]
}

func (s *Service) libraryFiles(ctx context.Context) ([]*domain.File, error) {
	all, err := s.store.Files(ctx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(all, func(f *domain.File) bool { return !f.Role.Library() }), nil
}

// locate returns where a video is now: first where MediaManager wanted it, then what the
// inventory knows.
func (s *Service) locate(ctx context.Context, d store.SortDecision, library []*domain.File) (string, error) {
	if d.Target != "" {
		if dir, name := path.Split(d.Target); disk.Valid(d.Target) {
			// Only if the drive answers something is concluded from it.
			if there, err := s.ops.Taken(ctx, d.Target); err == nil && there != "" {
				if stamp, exists, err := s.ops.Stamp(ctx, dir+there); err == nil && exists && stamp.Size == d.Size && fileops.Alike(there, name) {
					return dir + there, nil
				}
			}
		}
	}
	second := ""
	for _, f := range library {
		if f.Size != d.Size {
			continue
		}
		at := f.Folder + "/" + f.Path
		if fileops.Alike(path.Base(f.Path), path.Base(d.Source)) {
			return at, nil
		}
		if f.ModTime.UnixNano() == d.ModTime {
			second = at // another name, the same content
		}
	}
	return second, nil
}

const searchFor = 48 * time.Hour

// judge compares where a file is with where it should have gone.
func (s *Service) judge(d *store.SortDecision, found string, folders []domain.Folder) {
	d.Found = found
	if found == "" {
		d.Outcome = OutcomeGone
		if d.Action != ActionDelete && !s.searched(*d, folders) {
			d.Outcome = OutcomeSearching
		}
		if d.Action == ActionDelete {
			d.Outcome = OutcomeSame
		}
		return
	}
	for _, f := range folders {
		if f.AdminOnly && strings.HasPrefix(strings.ToLower(found), strings.ToLower(f.Path)+"/") {
			d.Concealed = true
		}
	}
	if d.Action != ActionMove {
		d.Outcome = OutcomeKept
		return
	}
	home := func(at string) (string, []string) {
		parts := strings.Split(at, "/")
		for _, f := range folders {
			if n := strings.Count(f.Path, "/") + 1; len(parts) > n && fileops.Alike(strings.Join(parts[:n], "/"), f.Path) {
				return f.Path, parts[n:]
			}
		}
		return "", nil
	}
	wanted, a := home(d.Target)
	folder, b := home(found)
	switch {
	case fileops.Alike(found, d.Target):
		d.Outcome = OutcomeSame
	case fileops.Alike(path.Dir(found), path.Dir(d.Target)):
		d.Outcome = OutcomeName
	case wanted != folder:
		d.Outcome = OutcomeFolder
	case len(a) > 1 && len(b) > 1 && fileops.Alike(a[0], b[0]):
		d.Outcome = OutcomeTitle
	default:
		d.Outcome = OutcomeOther
	}
}

// searched reports whether everywhere was looked since a file left.
func (s *Service) searched(d store.SortDecision, folders []domain.Folder) bool {
	if s.now().Sub(d.LeftAt) > searchFor {
		return true
	}
	return !slices.ContainsFunc(folders, func(f domain.Folder) bool { return f.Role.Library() && !f.ScannedAt.After(d.LeftAt) })
}

// Decision is a remembered decision for display.
type Decision struct {
	store.SortDecision
	Note domain.StepNote
}

// Comparison is the result of the preview mode so far.
type Comparison struct {
	List    []Decision
	Total   int
	Counts  map[string]int // by outcome
	Settled int            // files another program took
	Agreed  int            // of those, as MediaManager would have done
	Sure    int            // settled ones MediaManager would have sorted without asking
	Wrong   int            // of those, somewhere else than MediaManager wanted
	Pages   int
	Number  int
	Outcome string
}

const (
	decisionsPerPage = 50
	mostDecisions    = 20000
)

// Comparison compares what MediaManager would have done with what became of the files.
// Only videos count, everything else follows them.
func (s *Service) Comparison(ctx context.Context, actor domain.Actor, outcome string, page int) (Comparison, error) {
	if !actor.Can(domain.LibraryView) {
		return Comparison{}, domain.ErrForbidden
	}
	all, err := s.store.Decisions(ctx, actor.Administrator(), false, mostDecisions)
	if err != nil {
		return Comparison{}, err
	}
	hidden, err := s.sight(ctx)
	if err != nil {
		return Comparison{}, err
	}
	out := Comparison{Counts: map[string]int{}, Outcome: outcome}
	var list []Decision
	for _, d := range all {
		if !actor.Administrator() && !hidden.decision(d) {
			continue
		}
		v := Decision{SortDecision: d}
		_ = json.Unmarshal(d.Title, &v.Note)
		if naming.Video(path.Base(d.Source)) {
			out.Counts[d.Outcome]++
			if d.Outcome != OutcomeOpen && d.Outcome != OutcomeSearching {
				out.Settled++
				if d.Outcome == OutcomeSame {
					out.Agreed++
				}
				if d.Certain {
					out.Sure++
					if d.Outcome != OutcomeSame {
						out.Wrong++
					}
				}
			}
		}
		if outcome == "" || (outcome == "open" && d.Outcome == OutcomeOpen) || d.Outcome == outcome {
			list = append(list, v)
		}
	}
	out.Total, out.Pages = len(list), max(1, (len(list)+decisionsPerPage-1)/decisionsPerPage)
	out.Number = max(1, min(page, out.Pages))
	from := (out.Number - 1) * decisionsPerPage
	out.List = list[from:min(len(list), from+decisionsPerPage)]
	return out, nil
}

// ClearComparison begins a new comparison.
func (s *Service) ClearComparison(ctx context.Context, actor domain.Actor) error {
	if !actor.Administrator() {
		return domain.ErrForbidden
	}
	return s.store.ClearDecisions(ctx)
}
