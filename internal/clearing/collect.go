package clearing

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/text/unicode/norm"

	"github.com/daknoblo/MediaManager/internal/disk"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/sorting"
)

// collection is everything a plan deletes, in the order it goes.
type collection struct {
	list    []domain.Step
	removal Removal
}

func (c *collection) steps() []domain.Step { return slices.Clone(c.list) }

// reader remembers directories, because those of a library without a directory for each title
// are long.
type reader struct {
	disk *disk.Disk
	seen map[string]disk.Listing
}

func (r *reader) list(ctx context.Context, at string) (disk.Listing, error) {
	if l, ok := r.seen[at]; ok {
		return l, nil
	}
	l, err := r.disk.List(ctx, at)
	if err != nil {
		return l, err
	}
	r.seen[at] = l
	return l, nil
}

// drive translates what is wrong with a directory. Whatever it is, nothing may be concluded
// from it.
func drive(ctx context.Context, err error) error {
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, disk.ErrMissing), errors.Is(err, disk.ErrRoot):
		return errors.Join(ErrChanged, err)
	}
	return errors.Join(ErrUnread, err)
}

func spelled(at string) string { return strings.ToLower(norm.NFC.String(at)) }

// collect finds the files that certainly belong to titles, and says what stays.
func (s *Service) collect(ctx context.Context, actor domain.Actor, targets []Target) (*collection, error) {
	folders, err := s.Store.Folders(ctx)
	if err != nil {
		return nil, err
	}
	known, err := s.Files.Known(ctx, actor)
	if err != nil {
		return nil, err
	}
	names, err := s.Store.OtherNames(ctx)
	if err != nil {
		return nil, err
	}
	homes, twice, taken := map[int64]domain.Folder{}, map[string]int{}, map[string]bool{}
	for _, f := range folders {
		homes[f.ID] = f
	}
	for _, f := range known {
		twice[spelled(f.Folder+"/"+f.Path)]++
		taken[f.Folder+"/"+f.Path] = f.Match.Assigned()
	}
	c, r := &collection{}, &reader{s.Disk, map[string]disk.Listing{}}
	for _, t := range targets {
		title := Title{Target: t}
		var videos []*domain.File
		for _, f := range known {
			if !f.Match.Assigned() || f.TitleKind != t.Kind || f.TMDBID != t.TMDBID || !f.Name.Kind.Main() {
				continue
			}
			title.Name, title.Year = f.TitleName, f.TitleYear
			if t.Season != media.AllOf && f.Season != t.Season {
				continue
			}
			at := f.Folder + "/" + f.Path
			dirSeason, seasonal := naming.Season(path.Base(path.Dir(f.Path)))
			certain, err := s.Files.Certain(ctx, f, names[t.Key()])
			if err != nil {
				return nil, fmt.Errorf("%w: %w", ErrSlow, err)
			}
			switch home := homes[f.FolderID]; {
			case f.Role == domain.RoleDownload:
				c.removal.leave(at, LeftDownload, f.ID)
			case !f.Role.Library():
			case home.Problem != "" || home.ScannedAt.IsZero():
				return nil, ErrUnread
			case !f.Confirmed:
				c.removal.leave(at, LeftUnconfirmed, f.ID)
			case twice[spelled(at)] > 1:
				c.removal.leave(at, LeftTwice, f.ID)
			case t.Season != media.AllOf && naming.Shared(f.Path, f.Season):
				c.removal.leave(at, LeftShared, f.ID)
			case t.Season != media.AllOf && seasonal && dirSeason != f.Season && f.Match != domain.FileManual,
				!certain:
				c.removal.leave(at, LeftUnsure, f.ID)
			default:
				videos = append(videos, f)
			}
		}
		if len(videos) == 0 {
			continue
		}
		if err := s.gather(ctx, r, c, &title, videos, names[t.Key()], taken); err != nil {
			return nil, err
		}
		c.removal.Titles = append(c.removal.Titles, title)
	}
	if len(c.list) == 0 || len(c.removal.Titles) < len(targets) {
		return nil, ErrNothing
	}
	c.removal.Phrase = phrase(c.removal.Titles)
	return c, nil
}

// phrase is what has to be typed: the title if it is a series or large, and the number of files
// if there are several titles.
func phrase(titles []Title) string {
	if len(titles) > 1 {
		n := 0
		for _, t := range titles {
			n += t.Files
		}
		return strconv.Itoa(n)
	}
	t := titles[0]
	if (t.Kind == media.MediaSeries && t.Season == media.AllOf) || t.Files > typedFiles || t.Bytes > typedBytes {
		return t.Name
	}
	return ""
}

func (c *collection) add(t *Title, s domain.Step) int {
	t.Files++
	t.Bytes += s.Stamp.Size
	c.list = append(c.list, s)
	return len(c.list) - 1
}

// gather adds the videos of a title with what belongs to each, then what belongs to a directory
// that only has this title, and last the directories if they are empty by then.
func (s *Service) gather(ctx context.Context, r *reader, c *collection, title *Title, videos []*domain.File, names []string, taken map[string]bool) error {
	ours := map[string]bool{} // places below the root that are part of the plan
	for _, f := range videos {
		ours[f.Folder+"/"+f.Path] = true
	}
	roots, order := map[string]int{}, []string{} // directories of the title, with its last video
	for _, f := range videos {
		at := f.Folder + "/" + f.Path
		dir, name := path.Dir(at), path.Base(at)
		l, err := r.list(ctx, dir)
		if err != nil {
			return drive(ctx, err)
		}
		if !slices.ContainsFunc(l.Files, func(e disk.Entry) bool {
			return e.Name == name && e.Size == f.Size && e.ModTime.UnixNano() == f.ModTime.UnixNano()
		}) {
			return ErrChanged // since the last scan
		}
		title.Videos++
		n := c.add(title, domain.Step{Kind: domain.StepDelete, Source: at, Stamp: domain.Stamp{Size: f.Size, ModTime: f.ModTime.UnixNano()}, Needs: -1,
			Note: domain.StepNote{TitleKind: f.TitleKind, TMDBID: f.TMDBID, Title: f.TitleName, Original: f.TitleOriginal, Year: f.TitleYear, Season: f.Season, Episodes: f.Episodes}})
		for _, e := range l.Files {
			beside := dir + "/" + e.Name
			if ours[beside] || !belongs(e.Name, name) || naming.Parse(f.Role, strings.TrimPrefix(beside, f.Folder+"/")).Kind.Main() && naming.Video(e.Name) {
				continue
			}
			// The longer name of another video can begin in the same way.
			other := slices.ContainsFunc(l.Files, func(o disk.Entry) bool {
				return (naming.Content(o.Name) || o.Size > largeUnknown) && o.Name != name && o.Name != e.Name && !ours[dir+"/"+o.Name] && belongs(e.Name, o.Name)
			})
			switch {
			case other, taken[beside]:
				c.removal.leave(beside, LeftOther, 0)
			case naming.Companion(e.Name, name):
				ours[beside] = true
				c.add(title, domain.Step{Kind: domain.StepDelete, Source: beside, Stamp: domain.Stamp{Size: e.Size, ModTime: e.ModTime.UnixNano()}, Needs: n})
			case !slices.ContainsFunc(videos, func(o *domain.File) bool { return naming.Companion(beside, o.Folder+"/"+o.Path) }):
				c.removal.leave(beside, LeftUnknown, 0)
			}
		}
		if root := rootOf(f, title.Target, names); root != "" {
			if _, there := roots[root]; !there {
				order = append(order, root)
			}
			roots[root] = n
		}
	}
	c.removal.Left = slices.DeleteFunc(c.removal.Left, func(l Left) bool { return ours[l.Path] })
	for _, root := range order {
		if err := s.around(ctx, c, title, root, roots[root], ours, taken); err != nil {
			return err
		}
	}
	return nil
}

// rootOf returns the directory that belongs to what is deleted, below the root of all folders, or
// nothing if the file lies with others or nobody can be sure. For a season it is that of the
// season.
func rootOf(f *domain.File, t Target, names []string) string {
	dir := naming.Place(t.Kind, f.Path)
	if dir == "" || naming.Elsewhere(f.Path, "", t.Kind, t.TMDBID, f.TitleYear, append([]string{f.TitleName, f.TitleOriginal}, names...)...) {
		return ""
	}
	if t.Season != media.AllOf {
		if dir = path.Dir(f.Path); dir == naming.Place(t.Kind, f.Path) {
			return ""
		}
		if n, ok := naming.Season(path.Base(dir)); !ok || n != t.Season {
			return ""
		}
	}
	return f.Folder + "/" + dir
}

// belongs is naming.Belongs for names that are written with composed letters or without.
func belongs(file, video string) bool {
	return naming.Belongs(norm.NFC.String(file), norm.NFC.String(video))
}

const (
	largeUnknown = 200_000_000   // can be a movie, whatever it is called
	largestExtra = 2_000_000_000 // what is larger is hardly an extra
)

// around looks at everything else in a directory of the title. Trailers, extras and pictures
// that describe it only go if nothing stays there that could be a movie or an episode. Only what
// lies in a directory for extras and is nothing else for the inventory is an extra: names alone
// can be those of other titles.
func (s *Service) around(ctx context.Context, c *collection, title *Title, root string, last int, ours, taken map[string]bool) error {
	alone := true
	var also, dirs []string
	stamps := map[string]domain.Stamp{}
	largest := int64(0)
	for _, v := range c.list {
		if v.Kind == domain.StepDelete && v.Needs < 0 && strings.HasPrefix(v.Source, root+"/") {
			largest = max(largest, v.Stamp.Size)
		}
	}
	err := s.Disk.Walk(ctx, root, nil, func(l disk.Listing) error {
		if l.Err != nil {
			alone = false
			c.removal.leave(l.Path, LeftUnread, 0)
			return nil
		}
		dirs = append(dirs, l.Path)
		for _, name := range l.Doubtful {
			alone = false
			c.removal.leave(l.Path+"/"+name, LeftUnread, 0)
		}
		for _, name := range l.Others {
			if naming.Content(name) {
				alone = false // a link to a movie, which can need the pictures here
			}
			c.removal.leave(l.Path+"/"+name, LeftUnknown, 0)
		}
		for _, name := range l.Folders {
			if disk.Hidden(name) {
				c.removal.leave(l.Path+"/"+name, LeftUnknown, 0)
			}
		}
		for _, e := range l.Files {
			at := l.Path + "/" + e.Name
			extra := naming.Bonus(strings.TrimPrefix(at, root+"/")) && !taken[at] && e.Size <= min(largest/2, largestExtra)
			_, seasonal := naming.Season(path.Base(l.Path))
			describes := naming.Artwork(e.Name) && (l.Path == root || (path.Dir(l.Path) == root && seasonal))
			switch {
			case ours[at]:
			case fileops.Own(e.Name):
				return ErrBusy // a change is going on there, or one was interrupted
			case naming.Content(e.Name) && !extra, e.Size > largeUnknown && !extra:
				alone = false
				c.removal.leave(at, LeftOther, 0)
			case extra || describes:
				also = append(also, at)
				stamps[at] = domain.Stamp{Size: e.Size, ModTime: e.ModTime.UnixNano()}
			default:
				c.removal.leave(at, LeftUnknown, 0)
			}
		}
		return nil
	})
	if errors.Is(err, ErrBusy) {
		return err
	}
	if err != nil {
		return drive(ctx, err)
	}
	// A picture of the whole title stays as long as anything needs it.
	slices.SortStableFunc(also, func(a, b string) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), strings.Compare(a, b))
	})
	for _, at := range also {
		if !alone {
			c.removal.leave(at, LeftOther, 0)
			continue
		}
		ours[at] = true
		c.add(title, domain.Step{Kind: domain.StepDelete, Source: at, Stamp: stamps[at], Needs: last})
	}
	c.removal.Left = slices.DeleteFunc(c.removal.Left, func(l Left) bool { return ours[l.Path] })
	// The deepest first, each only if nothing is left in it.
	slices.SortStableFunc(dirs, func(a, b string) int { return cmp.Compare(strings.Count(b, "/"), strings.Count(a, "/")) })
	for _, dir := range dirs {
		if slices.ContainsFunc(c.list, func(v domain.Step) bool { return v.Kind == domain.StepDelete && strings.HasPrefix(v.Source, dir+"/") }) {
			c.list = append(c.list, domain.Step{Kind: domain.StepTidy, Source: dir, Needs: -1})
		}
	}
	return nil
}

// rank puts videos before what describes them.
func rank(at string) int {
	if naming.Video(path.Base(at)) {
		return 0
	}
	return 1
}

// busy reports whether something is going on with one of the titles: it is loaded or sorted,
// its library is being read, or another plan has to do with the same files.
func (s *Service) busy(ctx context.Context, targets []Target, steps []domain.Step, plan string) error {
	system := domain.SystemActor()
	if p := s.Files.Progress(system); p != nil && slices.ContainsFunc(steps, func(v domain.Step) bool { return strings.HasPrefix(v.Source, p.Folder.Path+"/") }) {
		return ErrBusy
	}
	tracks, err := s.Sorting.Tracks(ctx, system)
	if err != nil {
		return err
	}
	moving := []string{sorting.StateWaiting, sorting.StateCertain, sorting.StateWorking}
	for _, t := range targets {
		if slices.ContainsFunc(tracks.List, func(v sorting.Track) bool {
			return v.Title.Kind == t.Kind && v.Title.TMDBID == t.TMDBID && slices.Contains(moving, v.State)
		}) {
			return ErrBusy
		}
		trail, err := s.Acquisition.Trail(ctx, system, t.Kind, t.TMDBID)
		if err != nil {
			return err
		}
		for _, d := range trail.Downloads {
			if d.State.Active() {
				return ErrBusy
			}
		}
	}
	places, err := s.Store.Underway(ctx, plan)
	if err != nil {
		return err
	}
	for _, at := range places {
		for _, v := range steps {
			if fileops.Alike(at, v.Source) || strings.HasPrefix(spelled(at), spelled(v.Source)+"/") {
				return ErrBusy
			}
		}
	}
	return nil
}
