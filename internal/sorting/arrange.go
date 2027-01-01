package sorting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/daknoblo/MediaManager/internal/disk"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/quality"
	"github.com/daknoblo/MediaManager/internal/store"
)

// Choice is what a person decided about an entry.
type Choice struct {
	Kind   string `json:"kind,omitempty"`
	TMDBID int64  `json:"tmdbId,omitempty"`
	Title  string `json:"title,omitempty"`
	Year   int    `json:"year,omitempty"`
	Folder int64  `json:"folder,omitempty"`
	Dir    string `json:"dir,omitempty"` // of the title, inside the folder
	By     string `json:"by,omitempty"`
	At     int64  `json:"at,omitempty"` // when, in milliseconds

	Files map[string]FileChoice `json:"files,omitempty"`
}

// FileChoice is what a person decided about one file.
type FileChoice struct {
	Action   string `json:"action,omitempty"`
	Number   bool   `json:"number,omitempty"` // season and episodes replace what the name says
	Season   int    `json:"season,omitempty"`
	Episodes []int  `json:"episodes,omitempty"`
	Clash    string `json:"clash,omitempty"`
}

func proposalOf(item *store.IntakeItem) (p Proposal) {
	_ = json.Unmarshal(item.Proposal, &p)
	return p
}

func choiceOf(item *store.IntakeItem) (c Choice) {
	_ = json.Unmarshal(item.Choice, &c)
	return c
}

const documentary = 99 // genre of TMDB

const (
	longestDir  = 180 // bytes, so that seasons and files still fit
	mostFolders = 20000
)

// reserved are names Windows and with it many network drives keep for themselves.
var reserved = map[string]bool{"con": true, "prn": true, "aux": true, "nul": true, "com1": true, "com2": true, "com3": true, "com4": true, "com5": true, "com6": true, "com7": true, "com8": true, "com9": true,
	"lpt1": true, "lpt2": true, "lpt3": true, "lpt4": true, "lpt5": true, "lpt6": true, "lpt7": true, "lpt8": true, "lpt9": true}

var replaced = strings.NewReplacer(": ", " - ", ":", "-", "/", "-", `\`, "-", `"`, "'", "?", "", "*", "", "<", "", ">", "", "|", "-")

// Directory turns a title into the name of a directory every drive accepts.
func Directory(title string, year int) string {
	name := replaced.Replace(norm.NFC.String(title))
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == unicode.ReplacementChar || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, name)
	name = strings.Trim(strings.Join(strings.Fields(name), " "), " .")
	if name == "" {
		return ""
	}
	if first, _, _ := strings.Cut(name, "."); reserved[strings.ToLower(first)] {
		name = "_" + name
	}
	for len(name) > longestDir {
		r := []rune(name)
		name = strings.TrimRight(string(r[:len(r)-1]), " .")
	}
	if year > 0 {
		name += " (" + strconv.Itoa(year) + ")"
	}
	return name
}

// validDir reports whether a person can use a name for the directory of a title.
func validDir(name string) bool {
	return name != "" && len(name) <= 240 && !strings.ContainsAny(name, `/\:"?*<>|`) && !disk.Hidden(name) && !fileops.Own(name) && disk.Valid(name) &&
		strings.TrimRight(name, " .") == name && !strings.ContainsFunc(name, unicode.IsControl) && !reserved[strings.ToLower(name)]
}

// typedDir reports whether a name somebody typed can be used for a new directory: nothing in it
// is invisible, and no drive keeps it for itself.
func typedDir(name string) bool {
	first, _, _ := strings.Cut(name, ".")
	return validDir(name) && !reserved[strings.ToLower(strings.TrimSpace(first))] && strings.TrimSpace(name) == name && !strings.ContainsFunc(name, func(r rune) bool {
		return unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) || r == unicode.ReplacementChar || r == '\u3164' || (unicode.IsSpace(r) && r != ' ')
	})
}

// targets returns the media folders somebody may sort into.
func (s *Service) targets(ctx context.Context, actor domain.Actor) ([]domain.Folder, error) {
	folders, err := s.store.Folders(ctx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(folders, func(f domain.Folder) bool {
		return !f.Role.Library() || (f.AdminOnly && !actor.Administrator())
	}), nil
}

// firstDir splits the directory of the title from the path of a file in its folder.
func firstDir(at string) (string, bool) {
	dir, _, nested := strings.Cut(at, "/")
	return dir, nested
}

// folderFor chooses the media folder for a title: the one that has it already, or the
// only one for its kind.
func folderFor(folders []domain.Folder, item *store.IntakeItem, f *File, genres []media.Genre, have []*domain.File) (*domain.Folder, bool) {
	count := map[int64]int{}
	for _, h := range have {
		count[h.FolderID]++
	}
	var best *domain.Folder
	for i := range folders {
		if n := count[folders[i].ID]; n > 0 && (best == nil || n > count[best.ID]) {
			best = &folders[i]
		}
	}
	if best != nil {
		return best, true
	}
	of := func(role domain.FolderRole) []*domain.Folder {
		var out []*domain.Folder
		for i := range folders {
			// What everybody may know does not end up where nobody sees it by itself.
			if folders[i].Role == role && folders[i].AdminOnly == item.AdminOnly {
				out = append(out, &folders[i])
			}
		}
		if len(out) == 0 && item.AdminOnly {
			for i := range folders {
				if folders[i].Role == role {
					out = append(out, &folders[i])
				}
			}
		}
		return out
	}
	role := domain.RoleMovies
	if f.TitleKind == media.MediaSeries {
		role = domain.RoleSeries
	}
	var list []*domain.Folder
	if slices.ContainsFunc(genres, func(g media.Genre) bool { return g.ID == documentary }) {
		list = of(domain.RoleDocs)
	}
	if len(list) == 0 {
		list = of(role)
	}
	if len(list) == 0 {
		return nil, false
	}
	return list[0], len(list) == 1
}

// arrange decides where the videos of an entry go and what is in their way, with what the
// actor may know.
func (s *Service) arrange(ctx context.Context, actor domain.Actor, item *store.IntakeItem, p *Proposal, choice Choice) error {
	folders, err := s.targets(ctx, actor)
	if err != nil {
		return err
	}
	p.Folder, p.Dir, p.Fresh = 0, "", false
	p.Concealed = item.AdminOnly
	if choice.Folder > 0 {
		// The entry is looked at with the eyes of everybody, who do not see such a folder.
		chosen, err := s.store.Folder(ctx, choice.Folder)
		if err != nil {
			return err
		}
		p.Concealed = p.Concealed || (chosen != nil && chosen.AdminOnly)
	}
	seen := map[string]*File{}
	places := map[string]string{} // of titles and seasons that were found before
	for _, f := range p.videos() {
		f.Target, f.Clashes, f.Clash, f.Action, f.Verdict = "", nil, false, ActionKeep, ""
		if !f.Known() || (f.TitleKind == media.MediaSeries && len(f.Episodes) == 0) {
			continue
		}
		of, err := s.files.OfTitle(ctx, actor, f.TitleKind, f.TMDBID)
		if err != nil {
			return err
		}
		var have []*domain.File
		for _, r := range of.Rows {
			if r.Role.Library() && r.Name.Kind.Main() {
				have = append(have, r.File)
				p.Concealed = p.Concealed || r.AdminOnly
			}
		}
		var genres []media.Genre
		if t, err := s.titles.Lookup(ctx, f.TitleKind, f.TMDBID); err != nil {
			return err
		} else if t != nil {
			if genres = t.Genres; t.Docs {
				genres = []media.Genre{{ID: documentary}}
			}
		}
		folder, sure := folderFor(folders, item, f, genres, have)
		if choice.Folder > 0 {
			folder, sure = nil, true
			for i := range folders {
				if folders[i].ID == choice.Folder {
					folder = &folders[i]
				}
			}
		}
		if folder == nil {
			f.Reason, f.Confidence = WhyFolder, 0
			continue
		}
		if !sure {
			f.Reason, f.Confidence = WhyFolder, min(f.Confidence, noYear)
		}
		p.Concealed = p.Concealed || folder.AdminOnly
		dir, fresh, err := s.directory(ctx, *folder, f, have, choice, places)
		var failed *diskError
		if errors.As(err, &failed) && !failed.broken() {
			dir, err = "", nil // only this directory is the problem, a person has to look
		}
		if err != nil {
			return err
		}
		if dir == "" {
			f.Reason, f.Confidence = WhyFolder, 0
			continue
		}
		if f.Own() {
			// Each title has a directory of its own, and nobody but a person knows this one.
			at, _ := firstDir(dir + "/")
			other, err := s.store.Occupied(ctx, folder.ID, at, f.TitleKind, f.TMDBID)
			if err != nil {
				return err
			}
			if other {
				if p.Folder == 0 {
					p.Folder, p.Dir = folder.ID, at
				}
				f.Reason, f.Confidence = WhyShared, 0
				continue
			}
		}
		if p.Folder == 0 {
			p.Folder, p.Fresh = folder.ID, fresh
			p.Dir, _ = firstDir(dir + "/")
		}
		f.Action, f.Target = ActionMove, folder.Path+"/"+dir+"/"+base(item, *f)
		err = s.clashes(ctx, item, f, naming.Parse(folder.Role, dir+"/"+base(item, *f)), have)
		if errors.As(err, &failed) && !failed.broken() {
			f.Action, f.Target, f.Clashes, f.Clash, f.Verdict = ActionKeep, "", nil, false, ""
			f.Reason, f.Confidence = WhyFolder, 0
			continue
		}
		if err != nil {
			return err
		}
		keys := []string{f.TitleKind + strconv.FormatInt(f.TMDBID, 10) + f.Name.Edition + "part" + strconv.Itoa(f.Name.Part), strings.ToLower(f.Target)}
		if f.TitleKind == media.MediaSeries {
			keys = keys[1:]
			for _, n := range f.Episodes {
				keys = append(keys, fmt.Sprintf("%d s%de%d %s %d", f.TMDBID, f.Season, n, f.Name.Edition, f.Name.Part))
			}
		}
		for _, k := range keys {
			if o := seen[k]; o != nil {
				f.Reason, f.Confidence = WhyTwice, 0
				o.Reason, o.Confidence = WhyTwice, 0
			}
			seen[k] = f
		}
	}
	return nil
}

// directory returns where in a folder a file goes, with directories that are there if
// they mean the same.
func (s *Service) directory(ctx context.Context, folder domain.Folder, f *File, have []*domain.File, choice Choice, places map[string]string) (dir string, fresh bool, err error) {
	have = slices.DeleteFunc(slices.Clone(have), func(h *domain.File) bool { return h.FolderID != folder.ID })
	title := choice.Dir
	if title != "" {
		// A directory that only differs in the case or form of its letters is the same.
		names, _, err := s.disk.Folders(ctx, folder.Path, mostFolders)
		if err != nil {
			return "", false, &diskError{codeOf(err)}
		}
		if i := slices.IndexFunc(names, func(n string) bool { return fileops.Alike(n, title) }); i >= 0 {
			title = names[i]
		}
	}
	if title == "" {
		for _, h := range have {
			at, nested := firstDir(h.Path)
			if !nested || (title != "" && title != at) {
				title = ""
				break
			}
			title = at
		}
	}
	key := fmt.Sprint(folder.ID, " ", f.TitleKind, " ", f.TMDBID)
	if title == "" {
		title = places[key]
	}
	if title == "" {
		names, _, err := s.disk.Folders(ctx, folder.Path, mostFolders)
		if err != nil {
			return "", false, &diskError{codeOf(err)}
		}
		wanted := Directory(f.Title, f.Year)
		var alike []string
		for _, n := range names {
			if fileops.Alike(n, wanted) {
				alike = []string{n}
				break
			}
			if name, year := naming.Title(n); naming.Same(name, f.Title) && (year == f.Year || (year == 0 && f.TitleKind == media.MediaSeries)) {
				alike = append(alike, n)
			}
		}
		if title = wanted; len(alike) == 1 {
			title = alike[0]
		}
	}
	if !validDir(title) {
		return "", false, nil
	}
	places[key] = title
	inside, _, err := s.disk.Folders(ctx, folder.Path+"/"+title, mostFolders)
	if errors.Is(err, disk.ErrMissing) {
		fresh, err = true, nil
	}
	if err != nil {
		return "", false, &diskError{codeOf(err)}
	}
	if f.TitleKind != media.MediaSeries {
		return title, fresh, nil
	}
	return title + "/" + seasonDir(inside, f.Season), fresh, nil
}

// seasonDir returns the directory of a season among those of a series, or how a new one is
// called.
func seasonDir(inside []string, season int) string {
	for _, n := range inside {
		if number, ok := naming.Season(n); ok && number == season {
			return n
		}
	}
	return fmt.Sprintf("Season %02d", season)
}

// clashes finds what the library has of the same content. A file of the same name counts
// as well, whatever it is.
func (s *Service) clashes(ctx context.Context, item *store.IntakeItem, f *File, there domain.FileName, have []*domain.File) error {
	fresh := &domain.File{Size: f.Size, Name: f.Name, Tech: f.Tech, Probe: f.Probe, Runtime: f.Runtime, Confirmed: true, TitleKind: f.TitleKind, TMDBID: f.TMDBID, Season: f.Season, Episodes: f.Episodes}
	foreign := naming.Foreign(inFolder(item, *f), f.Year, f.Title, f.Original)
	named, halves := false, inventory.HalvesOf(have)
	// Another title beside a year in the name of the download is no short name of a release. And
	// what the library would not be certain about once it is there is uncertain now. The doubt
	// goes with the file.
	f.Unsure = f.Unsure || (f.Name.AltYear > 0 && naming.SaysOther(f.Path, f.Name, nil, f.Title, f.Original)) ||
		naming.SaysOther(f.Target, there, []string{inFolder(item, *f)}, f.Title, f.Original)
	other := !f.ByPerson && f.Unsure
	for _, h := range have {
		if !sameContent(fresh, h) {
			continue
		}
		c := Clash{File: h, Path: h.Folder + "/" + h.Path, Replaceable: h.Confirmed && inventory.Instead(fresh, h) && coversAll(fresh, h), Covers: h.Confirmed && !halves[h] && inventory.Instead(h, fresh) && coversAll(h, fresh)}
		if c.OtherYear = naming.Apart([]string{inFolder(item, *f), f.Target}, inventory.Places(h)) || foreign != inventory.Foreign(h); c.OtherYear {
			c.Replaceable, c.Covers = false, false
		}
		if c.Misplaced = other || naming.Misplaced(h) || naming.Otherwise(h) != ""; c.Misplaced {
			c.Replaceable, c.Covers = false, false
		}
		if media.Own(f.TMDBID) {
			c.Replaceable, c.Covers = false, false // nobody knows what a complete one is like
		}
		c.SameName = fileops.Alike(c.Path, f.Target)
		named = named || c.SameName
		var err error
		if c.Comparison, err = s.files.Compare(ctx, fresh, h); err != nil {
			return err
		}
		f.Clashes = append(f.Clashes, c)
	}
	if !named {
		dir, _ := path.Split(f.Target)
		taken, err := s.ops.Taken(ctx, f.Target)
		if err != nil {
			return &diskError{codeOf(err)}
		}
		if taken != "" {
			f.Clashes = append(f.Clashes, Clash{Path: dir + taken, SameName: true, Comparison: inventory.Comparison{Verdict: inventory.VerdictUnknown, Blocked: quality.BlockedUnread}})
		}
	}
	f.Clash = len(f.Clashes) > 0
	var verdicts []string
	for _, c := range f.Clashes {
		verdicts = append(verdicts, c.Verdict)
	}
	f.Verdict = quality.Together(verdicts...)
	return nil
}

// sameContent reports whether a new file has something a file of the library has too:
// the same movie in the same cut, or one of its episodes. The number of an episode alone
// means nothing, it is always one of a certain series.
func sameContent(fresh, old *domain.File) bool {
	if fresh.TitleKind != old.TitleKind || fresh.TMDBID != old.TMDBID || fresh.Name.Edition != inventory.Cut(old) {
		return false
	}
	if fresh.Name.Part > 0 && old.Name.Part > 0 && fresh.Name.Part != old.Name.Part {
		return false
	}
	if fresh.TitleKind == media.MediaMovie {
		return true
	}
	return fresh.Season == old.Season && slices.ContainsFunc(fresh.Episodes, func(n int) bool { return slices.Contains(old.Episodes, n) })
}

// coversAll reports whether nothing would be missing without the second file.
func coversAll(fresh, old *domain.File) bool {
	if fresh.Name.Part != old.Name.Part || fresh.Name.MaybePart != old.Name.MaybePart {
		return false
	}
	return !slices.ContainsFunc(old.Episodes, func(n int) bool { return !slices.Contains(fresh.Episodes, n) })
}
