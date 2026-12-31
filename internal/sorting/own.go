package sorting

import (
	"context"
	"errors"
	"path"
	"slices"
	"strings"

	"github.com/daknoblo/MediaManager/internal/disk"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/naming"
)

var (
	// ErrTaken reports that something is in the way. Nothing is ever replaced for a new name.
	ErrTaken = errors.New("there is a file of this name")
	// ErrMixed reports a directory that holds files of other titles as well.
	ErrMixed = errors.New("the directory belongs to several titles")
)

// Naming is what a person says about downloads TMDB does not know.
type Naming struct {
	inventory.Named
	Folder int64 // where it belongs
	// Season and Episodes are only for a single video, if its name does not say them.
	Season   int
	Episodes []int
	// Also are further entries that belong to the same title.
	Also []int64
}

const mostAlso = 100

// Name gives entries a title TMDB does not know. Nothing is moved: afterwards the entry shows
// where its files would go.
func (s *Service) Name(ctx context.Context, actor domain.Actor, id int64, n Naming) error {
	if !actor.Can(domain.Sort) {
		return domain.ErrForbidden
	}
	named, err := n.Clean()
	if err != nil {
		return err
	}
	n.Named = named
	if len(n.Also) > mostAlso || (len(n.Episodes) > 0 && !validNumbers(FileChoice{Season: n.Season, Episodes: n.Episodes})) {
		return ErrInvalid
	}
	folders, err := s.targets(ctx, actor)
	if err != nil {
		return err
	}
	at := slices.IndexFunc(folders, func(f domain.Folder) bool { return f.ID == n.Folder })
	if at < 0 {
		return ErrInvalid
	}
	dir, err := s.existing(ctx, folders[at], n.Name, n.Year)
	if err != nil {
		return err
	}
	if dir != "" {
		// Whoever chose a directory from the list means its title.
		if name, year := naming.Title(dir); naming.Key(name) != "" && fileops.Alike(dir, n.Name) {
			if n.Name = name; n.Year == 0 {
				n.Year = year
			}
		}
	}
	if dir == "" && !typedDir(Directory(n.Name, n.Year)) {
		return ErrInvalid
	}
	ids := append([]int64{id}, slices.DeleteFunc(slices.Clone(n.Also), func(v int64) bool { return v == id })...)
	slices.Sort(ids[1:])
	ids = slices.Compact(ids)
	type video struct {
		entry int64
		name  string
		file  File
	}
	var videos []video
	hidden, err := s.sight(ctx)
	if err != nil {
		return err
	}
	concealed := folders[at].AdminOnly
	for _, id := range ids {
		item, err := s.visible(ctx, actor, id)
		if err != nil {
			return err
		}
		concealed = concealed || item.AdminOnly || hidden.secret(&item)
		if item.State == StateWorking || item.State == StateGone {
			return ErrBusy
		}
		p := proposalOf(&item)
		list := p.videos()
		if len(list) == 0 {
			for i := range p.Files {
				if p.Files[i].Kind == KindExtra {
					list = append(list, &p.Files[i])
				}
			}
		}
		if len(list) == 0 {
			return ErrInvalid
		}
		for _, f := range list {
			videos = append(videos, video{id, inFolder(&item, *f), *f})
		}
	}
	slices.SortStableFunc(videos, func(a, b video) int { return naming.Compare(a.name, b.name) })
	if n.Docs && n.Kind == media.MediaMovie && (len(videos) > 1 || len(n.Episodes) > 0 || slices.ContainsFunc(videos, func(v video) bool { return len(v.file.Name.Episodes) > 0 })) {
		n.Kind = media.MediaSeries // a documentary in several parts
	}
	if n.Kind == media.MediaMovie && len(ids) > 1 {
		return ErrInvalid
	}
	t, err := s.files.Name(ctx, actor, n.Named, concealed)
	if err != nil {
		return err
	}
	if dir != "" {
		if other, err := s.store.Occupied(ctx, n.Folder, dir, t.Kind, t.TMDBID); err != nil {
			return err
		} else if other {
			return ErrMixed
		}
	}
	choices := map[int64]*Choice{}
	for _, id := range ids {
		choices[id] = &Choice{Kind: t.Kind, TMDBID: t.TMDBID, Title: t.Name, Year: t.Year, Folder: n.Folder, Dir: dir, By: actor.Label, Files: map[string]FileChoice{}}
	}
	if t.Kind == media.MediaSeries {
		taken, err := s.files.Numbers(ctx, actor, *t)
		if err != nil {
			return err
		}
		give := func(v video, season int, episodes []int) {
			choices[v.entry].Files[v.file.Path] = FileChoice{Number: true, Season: season, Episodes: episodes}
			for _, e := range episodes {
				taken[[2]int{season, e}] = true
			}
		}
		if len(n.Episodes) > 0 {
			if len(videos) != 1 {
				return ErrInvalid
			}
			give(videos[0], n.Season, n.Episodes)
			videos = nil
		}
		for _, v := range videos {
			if season, episodes, ok := inventory.Spoken(v.file.Name); ok {
				give(v, season, episodes)
			}
		}
		for _, v := range videos {
			if _, _, ok := inventory.Spoken(v.file.Name); !ok {
				at := inventory.Next(taken)
				give(v, at[0], []int{at[1]})
			}
		}
	}
	for _, id := range ids {
		if err := s.change(ctx, actor, id, func(c *Choice) { *c = *choices[id] }); err != nil {
			return err
		}
	}
	return nil
}

// existing returns the directory of a media folder that is meant by a title, or nothing.
func (s *Service) existing(ctx context.Context, folder domain.Folder, title string, year int) (string, error) {
	names, _, err := s.disk.Folders(ctx, folder.Path, mostFolders)
	if err != nil {
		return "", err
	}
	wanted := Directory(title, year)
	for _, n := range names {
		if fileops.Alike(n, strings.TrimSpace(title)) || fileops.Alike(n, wanted) {
			return n, nil
		}
	}
	return "", nil
}

const mostSuggested = 20

// Directories suggests directories of a media folder while somebody types.
func (s *Service) Directories(ctx context.Context, actor domain.Actor, folder int64, typed string) ([]string, error) {
	if !actor.Can(domain.Sort) {
		return nil, domain.ErrForbidden
	}
	folders, err := s.targets(ctx, actor)
	if err != nil {
		return nil, err
	}
	at := slices.IndexFunc(folders, func(f domain.Folder) bool { return f.ID == folder })
	needle := naming.Key(typed)
	if at < 0 || needle == "" || len(typed) > 400 {
		return nil, nil
	}
	names, _, err := s.disk.Folders(ctx, folders[at].Path, mostFolders)
	if err != nil {
		return nil, err
	}
	var first, second []string
	for _, n := range names {
		switch key := naming.Key(n); {
		case strings.HasPrefix(key, needle):
			first = append(first, n)
		case strings.Contains(key, needle):
			second = append(second, n)
		}
	}
	first = append(first, second...)
	return first[:min(len(first), mostSuggested)], nil
}

// Neighbour is another entry nobody knows the title of.
type Neighbour struct {
	Entry
	// Alike is set if only a number tells its name from that of the entry.
	Alike bool
}

// Neighbours returns further entries a person can name together with one, those with a similar
// name first.
func (s *Service) Neighbours(ctx context.Context, actor domain.Actor, about Entry) ([]Neighbour, error) {
	list, err := s.List(ctx, actor, ShowReview, 1, 1<<20)
	if err != nil {
		return nil, err
	}
	stem := func(name string) string {
		return strings.Join(strings.Fields(strings.Map(func(r rune) rune {
			if r >= '0' && r <= '9' {
				return ' '
			}
			return r
		}, naming.Key(strings.TrimSuffix(name, path.Ext(name))))), " ")
	}
	mine := stem(about.Name)
	var out []Neighbour
	for _, e := range list.Entries {
		if e.ID == about.ID || e.FolderID != about.FolderID || e.Main() == nil || e.Main().Known() {
			continue
		}
		out = append(out, Neighbour{e, similar(mine, stem(e.Name))})
	}
	slices.SortStableFunc(out, func(a, b Neighbour) int {
		if a.Alike != b.Alike {
			if a.Alike {
				return -1
			}
			return 1
		}
		return naming.Compare(a.Name, b.Name)
	})
	return out[:min(len(out), 40)], nil
}

// similar reports whether two names begin with the same words, enough of them to mean something.
func similar(a, b string) bool {
	x, y := strings.Fields(a), strings.Fields(b)
	n := 0
	for n < len(x) && n < len(y) && x[n] == y[n] {
		n++
	}
	return n > 0 && len(strings.Join(x[:n], "")) >= 6 && 2*n >= min(len(x), len(y))
}

// Together returns the entries that were given the same own title and wait to be sorted, with
// where they go.
func (s *Service) Together(ctx context.Context, actor domain.Actor, about Detail) ([]Entry, error) {
	if !media.Own(about.Choice.TMDBID) {
		return nil, nil
	}
	list, err := s.List(ctx, actor, ShowReview, 1, 1<<20)
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, e := range list.Entries {
		if e.ID == about.ID || len(out) >= mostAlso {
			continue
		}
		if c := choiceOf(&e.IntakeItem); c.TMDBID == about.Choice.TMDBID {
			out = append(out, e)
		}
	}
	return out, nil
}

// Move is a new place for the files of a title that was connected with one of TMDB.
type Move struct {
	From []string // directories below the root
	To   string   // name of the directory
}

// Misnamed tells whether files of a title still lie where they were put under the name a person
// had given it.
func (s *Service) Misnamed(ctx context.Context, actor domain.Actor, kind string, id int64) (*Move, error) {
	m, _, err := s.misnamed(ctx, actor, kind, id)
	return m, err
}

type placedFiles struct {
	folder, dir string // the directory below the folder, empty for a single file that lies with others
	files       []*domain.File
}

func (s *Service) misnamed(ctx context.Context, actor domain.Actor, kind string, id int64) (*Move, []placedFiles, error) {
	if !actor.Can(domain.Sort) || media.Own(id) {
		return nil, nil, nil
	}
	places, err := s.store.LinkedPlaces(ctx, kind, id)
	if err != nil || len(places) == 0 {
		return nil, nil, err
	}
	t, err := s.titles.Lookup(ctx, kind, id)
	if err != nil || t == nil {
		return nil, nil, err
	}
	of, err := s.files.OfTitle(ctx, actor, kind, id)
	if err != nil {
		return nil, nil, err
	}
	out := &Move{To: Directory(t.Name, t.Year)}
	if !validDir(out.To) {
		return nil, nil, nil
	}
	index := map[string]int{}
	var list []placedFiles
	for _, r := range of.Rows {
		if !r.Role.Library() {
			continue
		}
		dir := naming.Place(kind, r.Path)
		if dir != "" && fileops.Alike(path.Base(dir), out.To) {
			continue
		}
		is := func(at string) bool {
			return slices.ContainsFunc(places, func(p string) bool { return fileops.Alike(p, at) })
		}
		at := r.Folder + "/" + dir
		if dir == "" || !is(at) {
			// Only the file belongs to the title and not everything around it.
			if at, dir = r.Folder+"/"+r.Path, ""; !is(at) {
				continue
			}
		}
		i, ok := index[at]
		if !ok {
			i = len(list)
			index[at], list = i, append(list, placedFiles{folder: r.Folder, dir: dir})
			out.From = append(out.From, at)
		}
		list[i].files = append(list[i].files, r.File)
	}
	if len(list) == 0 {
		return nil, nil, nil
	}
	return out, list, nil
}

// Rehome shows what giving such files a directory with the name of the title would do. The
// names of the files stay, and nothing that is there is touched. Somebody has to confirm it.
func (s *Service) Rehome(ctx context.Context, actor domain.Actor, kind string, id int64) (domain.Plan, string, error) {
	if !actor.Can(domain.Sort) {
		return domain.Plan{}, "", domain.ErrForbidden
	}
	move, list, err := s.misnamed(ctx, actor, kind, id)
	if err != nil {
		return domain.Plan{}, "", err
	}
	if move == nil {
		return domain.Plan{}, "", domain.ErrNotFound
	}
	all, err := s.store.Files(ctx)
	if err != nil {
		return domain.Plan{}, "", err
	}
	var steps []domain.Step
	add := func(from, to string, l Listed) error {
		taken, err := s.ops.Taken(ctx, to)
		if err != nil {
			return err
		}
		if taken != "" || slices.ContainsFunc(steps, func(v domain.Step) bool { return fileops.Alike(v.Target, to) }) {
			return ErrTaken
		}
		v := domain.Step{Kind: domain.StepMove, Source: from, Target: to, Stamp: stampOf(l), Needs: -1}
		if i := slices.IndexFunc(all, func(f *domain.File) bool { return f.Folder+"/"+f.Path == from }); i >= 0 && all[i].Match.Assigned() {
			// Another directory makes nothing more certain than it was.
			v.Note = noteOfFile(all[i])
			// The next scan must not take the new name of the directory for a proof.
			v.Note.Unsure = inventory.Misplaced(all[i])
			v.Note.ByPerson = v.Note.Unsure || all[i].Match == domain.FileManual
		}
		steps = append(steps, v)
		return nil
	}
	for _, p := range list {
		names, _, err := s.disk.Folders(ctx, path.Join(p.folder, path.Dir(p.dir)), mostFolders)
		if err != nil {
			return domain.Plan{}, "", err
		}
		name := move.To
		if i := slices.IndexFunc(names, func(n string) bool { return fileops.Alike(n, name) }); i >= 0 {
			name = names[i]
		}
		to := path.Join(p.folder, path.Dir(p.dir), name)
		// Videos of other titles neither come along nor get a neighbour. Those on the drive count
		// as well, not only those a scan has found.
		foreign := func(dir string) (bool, error) {
			files, err := s.contents(ctx, dir)
			if errors.Is(err, disk.ErrMissing) {
				return false, nil
			}
			if err != nil {
				return false, errors.Join(ErrChanged, err)
			}
			return slices.ContainsFunc(files, func(l Listed) bool {
				at := dir + "/" + l.Path
				if !naming.Video(path.Base(at)) || !naming.Parse(domain.RoleMovies, strings.TrimPrefix(at, p.folder+"/")).Kind.Main() {
					return false
				}
				i := slices.IndexFunc(all, func(f *domain.File) bool { return fileops.Alike(f.Folder+"/"+f.Path, at) })
				return i < 0 || !all[i].Match.Assigned() || all[i].TitleKind != kind || all[i].TMDBID != id
			}), nil
		}
		if other, err := foreign(to); err != nil {
			return domain.Plan{}, "", err
		} else if other {
			return domain.Plan{}, "", ErrMixed
		}
		if p.dir == "" {
			// A file that lies with others only takes what belongs to it.
			for _, f := range p.files {
				at, into := f.Folder+"/"+f.Path, to
				if kind == media.MediaSeries {
					inside, _, err := s.disk.Folders(ctx, to, mostFolders)
					if err != nil && !errors.Is(err, disk.ErrMissing) {
						return domain.Plan{}, "", err
					}
					into += "/" + seasonDir(inside, f.Season)
				}
				if err := add(at, into+"/"+path.Base(at), Listed{Size: f.Size, ModTime: f.ModTime.UnixNano()}); err != nil {
					return domain.Plan{}, "", err
				}
				sidecars, err := s.beside(ctx, at)
				if err != nil {
					return domain.Plan{}, "", err
				}
				for _, b := range sidecars {
					if err := add(b.Source, into+"/"+path.Base(b.Source), Listed{Size: b.Stamp.Size, ModTime: b.Stamp.ModTime}); err != nil {
						return domain.Plan{}, "", err
					}
				}
			}
			continue
		}
		from := p.folder + "/" + p.dir
		if other, err := foreign(from); err != nil {
			return domain.Plan{}, "", err
		} else if other {
			return domain.Plan{}, "", ErrMixed
		}
		files, err := s.contents(ctx, from)
		if err != nil {
			return domain.Plan{}, "", errors.Join(ErrChanged, err)
		}
		dirs := map[string]bool{from: true}
		for _, l := range files {
			if err := add(from+"/"+l.Path, to+"/"+l.Path, l); err != nil {
				return domain.Plan{}, "", err
			}
			for d := path.Dir(from + "/" + l.Path); len(d) > len(from); d = path.Dir(d) {
				dirs[d] = true
			}
		}
		// The deepest directories first, each only if it is empty by then.
		var empty []string
		for d := range dirs {
			empty = append(empty, d)
		}
		slices.SortFunc(empty, func(a, b string) int {
			if n := strings.Count(b, "/") - strings.Count(a, "/"); n != 0 {
				return n
			}
			return strings.Compare(a, b)
		})
		for _, d := range empty {
			steps = append(steps, domain.Step{Kind: domain.StepTidy, Source: d, Needs: -1})
		}
	}
	if len(steps) == 0 {
		return domain.Plan{}, "", ErrInvalid
	}
	p, reason, err := s.ops.Propose(ctx, actor, domain.PlanSort, domain.RefTitle+strings.TrimPrefix(media.TitlePath(kind, id), "/title/"), steps)
	return p, reason, planError(err)
}

// Targets says where the videos of an entry would go, in a form that can be sent back.
func (e Entry) Targets() map[string]string {
	out := map[string]string{}
	for _, f := range e.Files {
		if f.Target != "" {
			out[f.Path] = f.Target
		}
	}
	return out
}
