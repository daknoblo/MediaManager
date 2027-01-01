package web

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/daknoblo/MediaManager/internal/chain"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/sorting"
)

// KindDocs is the choice for a documentary, which can have one part or several.
const KindDocs = "docs"

// ownKinds are the kinds of titles a person can name.
var ownKinds = []string{"movie", "tv", KindDocs}

// ownForm is what the form for a title TMDB does not know is filled in with.
type ownForm struct {
	action  string
	kind    string // one of ownKinds
	title   string
	year    int
	folders []domain.Folder // empty if the files stay where they are
	folder  int64
	// single is set if season and episodes can be said, for one file only.
	single   bool
	season   int
	episodes []int
}

func ownKind(kind string, docs bool) string {
	if docs {
		return KindDocs
	}
	return kindParam(kind)
}

// ownForm suggests what the names say, or a language model if it was asked.
func (d IntakeItemData) ownForm() ownForm {
	e := d.Detail
	f := ownForm{action: d.address("/name"), kind: ownKind(d.kind(), false), title: d.query(), folders: e.Folders, folder: e.Proposal.Folder, single: e.Videos() == 1, season: 1}
	main := e.Main()
	if main == nil {
		return f
	}
	f.year = main.Name.Year
	if d.Query == "" && !main.Known() {
		var names []string
		for _, v := range e.Files {
			if v.Kind == main.Kind {
				names = append(names, v.Name.Title)
			}
		}
		f.title = commonTitle(names)
		if naming.Key(f.title) == "" {
			f.title, _ = naming.Title(e.Name)
		}
	}
	if f.single {
		if season, episodes, ok := inventory.Spoken(main.Name); ok {
			f.season, f.episodes = season, episodes
		}
	}
	if e.Videos() > 1 && f.kind == "movie" {
		f.kind = KindDocs
	}
	role := domain.RoleMovies
	if f.kind == "tv" {
		role = domain.RoleSeries
	}
	switch {
	case media.Own(e.Choice.TMDBID):
		f.title, f.year = e.Choice.Title, e.Choice.Year
		f.folder = e.Choice.Folder
		if i := slices.IndexFunc(e.Folders, func(v domain.Folder) bool { return v.ID == f.folder }); i >= 0 && e.Folders[i].Role == domain.RoleDocs {
			f.kind = KindDocs
		}
	case e.AI != nil && e.AI.Title != "" && e.AI.TMDBID == 0:
		f.title, f.year, f.kind = e.AI.Title, e.AI.Year, ownKind(e.AI.Kind, e.AI.Docs)
		if e.AI.Folder > 0 {
			f.folder = e.AI.Folder
		}
	}
	if f.kind == KindDocs {
		role = domain.RoleDocs
	}
	if !slices.ContainsFunc(e.Folders, func(v domain.Folder) bool { return v.ID == f.folder }) {
		// One everybody can see comes first.
		for _, hidden := range []bool{e.AdminOnly, !e.AdminOnly} {
			if i := slices.IndexFunc(e.Folders, func(v domain.Folder) bool { return v.Role == role && v.AdminOnly == hidden }); i >= 0 {
				f.folder = e.Folders[i].ID
				break
			}
		}
	}
	return f
}

// partWords say that a number follows, or what it counts.
var partWords = []string{"teil", "part", "folge", "episode", "ep", "e", "pt", "nr", "no", "cd", "disc", "vol", "volume", "band"}

// commonTitle is what the names of all files of a title begin with. A single one is only
// freed of the signs between its words.
func commonTitle(names []string) string {
	var common []string
	for i, n := range names {
		if !strings.Contains(strings.TrimSpace(n), " ") {
			n = strings.NewReplacer("-", " ", "_", " ", ".", " ").Replace(n)
		}
		words := strings.Fields(n)
		if i == 0 {
			common = words
			continue
		}
		same := 0
		for same < len(words) && same < len(common) && strings.EqualFold(words[same], common[same]) {
			same++
		}
		common = common[:same]
	}
	for len(names) > 1 && len(common) > 1 && slices.Contains(partWords, strings.ToLower(strings.Trim(common[len(common)-1], ".-–:#"))) {
		common = common[:len(common)-1]
	}
	return strings.Trim(strings.Join(common, " "), " -–,.:")
}

// ownForm suggests a title for a file that is in the library already.
func (d ChooseTitleData) ownForm() ownForm {
	c := d.Choice
	f := ownForm{action: filePath(c.File.ID) + "/name", kind: ownKind(c.Kind, c.File.Role == domain.RoleDocs), title: c.Query, year: c.File.Name.Year, single: true, season: 1}
	if season, episodes, ok := inventory.Spoken(c.File.Name); ok {
		f.season, f.episodes = season, episodes
	}
	if name, year := naming.Title(c.Dir); naming.Key(name) != "" && (c.Beside > 1 || f.title == "" || strings.HasPrefix(naming.Key(f.title), naming.Key(name)+" ")) {
		f.title, f.year = name, year // several files in one directory: it names what they have in common
	}
	if media.Own(c.File.TMDBID) {
		f.title, f.year = c.File.TitleName, c.File.TitleYear
	}
	return f
}

func ownYear(year int) string {
	if year <= 0 {
		return ""
	}
	return strconv.Itoa(year)
}

// OwnTitleData is the model of the page of a title TMDB does not know.
type OwnTitleData struct {
	Layout   Layout
	Title    media.Title
	Files    inventory.TitleFiles // only for accounts that may see the library
	Watch    []media.Reference
	History  []chain.Event
	Kind     string
	Query    string
	Searched bool
	Results  []inventory.Candidate
	Feedback Feedback
	Loaded   Feedback // about searches and downloads
	Loading  bool     // somebody can search for releases here
	Term     string   // what somebody has chosen to search for it by
	Progress TitleProgressData
	Removal  TitleRemoval
}

func (d OwnTitleData) path() string { return media.TitlePath(d.Title.Kind, d.Title.TMDBID) }

// watch is where the title can be watched. Everybody may know that, but not on how many
// servers and in which libraries it is.
func (d OwnTitleData) watch() *media.Reference {
	for _, stale := range []bool{false, true} {
		for i, r := range d.Watch {
			if r.URL != "" && r.Stale == stale {
				return &d.Watch[i]
			}
		}
	}
	return nil
}

// renamed says what would get another directory after a title was connected.
func renamed(m *sorting.Move) string {
	if m == nil || len(m.From) == 0 {
		return ""
	}
	return m.From[0]
}

// confirmPath and confirmValue say once more which title a file is.
func confirmPath(f *domain.File) string {
	if media.Own(f.TMDBID) {
		return "/name"
	}
	return "/assign"
}

func confirmValue(f *domain.File) string {
	if media.Own(f.TMDBID) {
		return f.TitleName
	}
	return kindParam(f.TitleKind) + ":" + strconv.FormatInt(f.TMDBID, 10)
}

// alsoValue names a further entry with its state and the targets that are shown.
func alsoValue(e sorting.Entry) string {
	raw, _ := json.Marshal(Also{e.ID, e.Signature, e.Targets()})
	return string(raw)
}

// Also is a further entry of the same title that is sorted together with another one.
type Also struct {
	ID        int64             `json:"id"`
	Signature string            `json:"signature"`
	Shown     map[string]string `json:"shown"`
}
