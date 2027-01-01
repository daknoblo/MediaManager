//go:build unix

package inventory

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/ai"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/connectors/tmdb"
	"github.com/daknoblo/MediaManager/internal/disk"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/foundry"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/probe"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/store/storetest"
	"github.com/daknoblo/MediaManager/internal/tasks"
	"github.com/daknoblo/MediaManager/internal/titles"
)

// invented are the titles TMDB knows in these tests.
var invented = []tmdb.MediaResult{
	{ID: 1, Title: "The Cartographer", ReleaseDate: "2011-02-01", VoteCount: 900},
	{ID: 2, Title: "Glasshouse", ReleaseDate: "1998-01-01", VoteCount: 500},
	{ID: 3, Title: "Glasshouse", ReleaseDate: "2020-01-01", VoteCount: 400},
	{ID: 4, Title: "Pale Horizon", ReleaseDate: "2001-05-05", VoteCount: 300},
	{ID: 5, Title: "Sternenrand: Part Two", OriginalTitle: "Sternenrand: Part Two", ReleaseDate: "2024-03-01", VoteCount: 3000},
	{ID: 6, Title: "Sternenrand", ReleaseDate: "2021-03-01", VoteCount: 3000},
	{ID: 7, Title: "2001: Voyage To Nowhere", ReleaseDate: "1968-03-01", VoteCount: 3000},
	{ID: 8, Title: "Another Lantern", ReleaseDate: "1980-03-01", VoteCount: 30},
	{ID: 9, Title: "Lantern (restored)", OriginalTitle: "Lantern (restored)", ReleaseDate: "2009-03-01", VoteCount: 30},
	{ID: 14, Title: "Hafen der Zukunft", OriginalTitle: "Quarry 2000", ReleaseDate: "1975-03-01", VoteCount: 30},
	{ID: 15, Name: "Neon Harbour", FirstAirDate: "2010-04-01", VoteCount: 30},
	{ID: 16, Title: "Kalkstein", OriginalTitle: "Kalkstein", ReleaseDate: "1975-03-01", VoteCount: 30},
	{ID: 17, Title: "Limestone", OriginalTitle: "Limestone", ReleaseDate: "2000-03-01", VoteCount: 30},
	{ID: 18, Name: "Amber Row", FirstAirDate: "2010-04-01", VoteCount: 30},
	{ID: 19, Name: "Amber Row", FirstAirDate: "2015-04-01", VoteCount: 30}, // one season
	{ID: 13, Name: "Neon Harbour", FirstAirDate: "1987-04-01", VoteCount: 30},
	{ID: 11, Name: "Neon Harbour", FirstAirDate: "2015-04-01", VoteCount: 800},
	{ID: 12, Name: "Eiswelten", FirstAirDate: "2019-04-01", VoteCount: 80},
}

type fakeTMDB struct {
	mu      sync.Mutex
	queries []string
	fail    error
}

func (f *fakeTMDB) SearchAll(ctx context.Context, kind, query string, _ int) ([]tmdb.MediaResult, bool, error) {
	all, err := f.SearchTitles(ctx, kind, query)
	return all, true, err
}

func (f *fakeTMDB) SearchTitles(_ context.Context, kind, query string) ([]tmdb.MediaResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queries = append(f.queries, query)
	if f.fail != nil {
		return nil, f.fail
	}
	var out []tmdb.MediaResult
	first := strings.ToLower(strings.Fields(query + " x")[0])
	for _, r := range invented {
		if (kind == media.Series) == (r.Name != "") && strings.Contains(strings.ToLower(r.DisplayTitle()), first) {
			out = append(out, r)
		}
	}
	return out, nil
}

// details answers requests for the details of a title.
type details struct{}

func (details) RoundTrip(r *http.Request) (*http.Response, error) {
	m := regexp.MustCompile(`^/3/(movie|tv)/([0-9]+)$`).FindStringSubmatch(r.URL.Path)
	body, code := `{}`, http.StatusNotFound
	if m != nil {
		for _, t := range invented {
			if strconv.FormatInt(t.ID, 10) == m[2] {
				code = http.StatusOK
				body = fmt.Sprintf(`{"id":%d,"title":%q,"original_title":%q,"name":%q,"release_date":%q,"first_air_date":%q,"runtime":100,"status":"Ended","seasons":%s}`, t.ID, t.Title, t.OriginalTitle, t.Name, t.ReleaseDate, t.FirstAirDate, map[bool]string{true: `[{"season_number":1,"episode_count":9}]`, false: "[]"}[t.ID == 19])
			}
		}
	}
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}, Request: r}, nil
}

// fakeProbe reads the technical data from the content of a file: lines, codec,
// minutes and languages.
type fakeProbe struct {
	mu    sync.Mutex
	files int
	fail  error
	hold  func()
}

func (*fakeProbe) Available() bool { return true }

func (p *fakeProbe) Probe(_ context.Context, f *os.File) (domain.Technical, error) {
	if p.hold != nil {
		p.hold()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail != nil {
		return domain.Technical{}, p.fail
	}
	p.files++
	raw := make([]byte, 100)
	n, _ := f.ReadAt(raw, 0)
	lines, minutes, codec, languages := 1080, 100, "h264", "de"
	_, _ = fmt.Sscan(string(raw[:n]), &lines, &minutes, &codec, &languages)
	tech := domain.Technical{Height: lines, Width: lines * 16 / 9, Duration: float64(minutes * 60), Codec: codec, Range: domain.RangeSDR}
	for l := range strings.SplitSeq(languages, ",") {
		tech.Audio = append(tech.Audio, domain.Track{Language: l, Channels: 2, Codec: "ac3"})
	}
	return tech, nil
}

func (p *fakeProbe) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := p.files
	p.files = 0
	return n
}

type fixture struct {
	*Service
	t       *testing.T
	st      *store.Store
	cfg     *config.Manager
	lib     *library.Service
	root    string
	tmdb    *fakeTMDB
	prober  *fakeProbe
	logs    *bytes.Buffer
	changes int
	admin   domain.Actor
	viewer  domain.Actor // may see the library
	sorter  domain.Actor // may also scan and assign
	member  domain.Actor // neither
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	cfg, err := config.Load(storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cfg.Close() })
	settings := cfg.Get()
	settings.TMDB = config.TMDBSettings{APIKey: "fixture", Language: "de-DE", Region: "DE"}
	settings.Scan.TMDBRateLimitRPS = 50 // nobody is asked
	settings.Scan.TMDBRateLimitRPS = 50
	if err := cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storetest.At(t, t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	old := http.DefaultTransport
	http.DefaultTransport = details{}
	t.Cleanup(func() { http.DefaultTransport = old })

	f := &fixture{t: t, st: st, cfg: cfg, root: t.TempDir(), tmdb: &fakeTMDB{}, prober: &fakeProbe{}, logs: &bytes.Buffer{}}
	log := slog.New(slog.NewTextHandler(f.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	model := titles.New(cfg, st, log)
	f.lib = library.New(cfg, st, model, log)
	d := disk.New(f.root)
	d.Limit, d.Retries = 5*time.Second, []time.Duration{time.Millisecond}
	f.Service = New(cfg, st, d, f.prober, model, f.lib, ai.New(cfg, foundry.Identity{}, log), tasks.New(st, cfg.Gate(), log), log, func() { f.changes++ })
	f.lib.WithFiles(f.Service)
	f.finders = func(config.Settings) []finder { return []finder{f.tmdb} }

	actor := func(email string, permissions ...domain.Permission) domain.Actor {
		role := domain.RoleUser
		if email == "admin@example.com" {
			role = domain.RoleAdmin
		}
		return domain.UserActor(domain.User{ID: int64(len(email)), Email: email, Role: role, Modules: permissions})
	}
	f.admin = actor("admin@example.com")
	f.viewer = actor("viewer@example.com", domain.LibraryView)
	f.sorter = actor("sorter1@example.com", domain.LibraryView, domain.Sort)
	f.member = actor("m@example.com")
	return f
}

// put creates a file. size is in invented megabytes, the text describes the video.
func (f *fixture) put(name string, size int, text string) {
	f.t.Helper()
	path := filepath.Join(f.root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, append([]byte(text+"\n"), bytes.Repeat([]byte{0}, size)...), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) remove(name string) {
	f.t.Helper()
	if err := os.RemoveAll(filepath.Join(f.root, name)); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) folder(path string, role domain.FolderRole, hidden bool) int64 {
	f.t.Helper()
	id, err := f.AddFolder(f.t.Context(), f.admin, path, role, hidden)
	if err != nil {
		f.t.Fatal(err)
	}
	return id
}

func (f *fixture) read(id int64) {
	f.t.Helper()
	if err := f.scan(f.t.Context(), scanPayload{Folder: id}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) state(id int64) FolderState {
	f.t.Helper()
	list, err := f.Folders(f.t.Context(), f.admin)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, s := range list.Folders {
		if s.ID == id {
			return s
		}
	}
	f.t.Fatal("folder is missing")
	return FolderState{}
}

func (f *fixture) list(who domain.Actor, q FileQuery) FileList {
	f.t.Helper()
	l, err := f.Files(f.t.Context(), who, q)
	if err != nil {
		f.t.Fatal(err)
	}
	return l
}

func (f *fixture) find(name string) Row {
	f.t.Helper()
	for _, r := range f.list(f.admin, FileQuery{Query: name}).Rows {
		if strings.HasSuffix(r.Folder+"/"+r.Path, name) {
			return r
		}
	}
	f.t.Fatalf("%s is missing", name)
	return Row{}
}

// snapshot describes everything below the root, to prove that nothing changed.
func (f *fixture) snapshot() string {
	f.t.Helper()
	var out strings.Builder
	err := filepath.Walk(f.root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		fmt.Fprintln(&out, path, info.Mode(), info.Size(), info.ModTime().UnixNano())
		return nil
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return out.String()
}

func TestScanFindsTitlesVersionsAndSavings(t *testing.T) {
	f := newFixture(t)
	f.put("Filme/The Cartographer (2011)/The.Cartographer.2011.1080p.BluRay.x264.mkv", 9000, "1080 100 h264 de,en")
	f.put("Filme/The Cartographer (2011)/The.Cartographer.2011.1080p.WEB.x265.mkv", 4000, "1080 100 hevc de,en")
	f.put("Filme/The Cartographer (2011)/The.Cartographer.2011.Directors.Cut.1080p.mkv", 9500, "1080 130 h264 de")
	f.put("Filme/The Cartographer (2011)/Sample/cartographer-sample.mkv", 50, "1080 1 h264 de")
	f.put("Filme/The Cartographer (2011)/The Cartographer-trailer.mp4", 60, "1080 2 h264 de")
	f.put("Filme/Pale Horizon (2001)/Pale.Horizon.2001.CD1.avi", 700, "480 60 mpeg4 de")
	f.put("Filme/Pale Horizon (2001)/Pale.Horizon.2001.CD2.avi", 690, "480 58 mpeg4 de")
	f.put("Filme/Sternenrand Part 2.mkv", 5000, "1080 150 hevc de")
	f.put("Filme/Glasshouse.mkv", 1000, "720 90 h264 de")
	f.put("Filme/Nirgendwo (1987).mkv", 1000, "720 90 h264 de")
	f.put("Serien/Neon Harbour/Season 1/Neon.Harbour.S01E01.720p.mkv", 900, "720 45 h264 de")
	f.put("Serien/Neon Harbour/Season 1/Neon.Harbour.S01E01.1080p.mkv", 1500, "1080 45 hevc de")
	f.put("Serien/Neon Harbour/Season 1/Neon.Harbour.S01E01E02.1080p.mkv", 3000, "1080 90 hevc de")
	f.put("Serien/Neon Harbour/Specials/Neon.Harbour.S00E01.mkv", 300, "1080 20 hevc de")
	f.put("Serien/Neon Harbour/Making of.mkv", 300, "1080 20 hevc de")
	before := f.snapshot()

	movies, series := f.folder("Filme", domain.RoleMovies, false), f.folder("Serien", domain.RoleSeries, false)
	f.read(movies)
	f.read(series)
	if after := f.snapshot(); after != before {
		t.Fatalf("media files changed:\n%s\n%s", before, after)
	}

	list, err := f.Versions(t.Context(), f.viewer, 1)
	if err != nil || len(list.Groups) != 2 {
		t.Fatalf("%+v, %v", list.Groups, err)
	}
	movie, episode := list.Groups[0], list.Groups[1]
	for id, want := range map[int64]int{1: 1, 2: 0, 11: 0} {
		if only, err := f.VersionsOf(t.Context(), f.viewer, media.MediaMovie, id, 1); err != nil || len(only.Groups) != want {
			t.Errorf("movie %d: %d groups, %v", id, len(only.Groups), err)
		}
	}
	if movie.TMDBID != 1 || len(movie.Files) != 2 || movie.Keep == nil || !strings.Contains(movie.Keep.Path, "x265") || movie.Saving < 9000 || movie.Saving > 9100 {
		t.Errorf("movie: %+v", movie)
	}
	if episode.TMDBID != 11 || episode.Season != 1 || !slices.Equal(episode.Episodes, []int{1}) || len(episode.Files) != 2 || episode.Keep != nil || episode.Blocked != BlockedTitle {
		t.Errorf("there are several series of this name, and nothing says which: %+v", episode)
	}
	known := media.Item{ID: "s", Name: "Neon Harbour", Type: media.Series, ProductionYear: 2015, ProviderIDs: map[string]string{"Tmdb": "11"}}
	f.server(known)
	f.read(series)
	if list, err = f.Versions(t.Context(), f.viewer, 1); err != nil || list.Groups[1].Keep != nil {
		t.Errorf("that the server has one of this name says nothing about these files: %+v, %v", list.Groups[1], err)
	}
	one, first := 1, 1
	known.Episodes = []media.Item{
		{ParentIndexNumber: &one, IndexNumber: &first, Path: "/media/Serien/Neon Harbour/Season 1/Neon.Harbour.S01E01.720p.mkv"},
		{ParentIndexNumber: &one, IndexNumber: &first, Path: "/media/Serien/Neon Harbour/Season 1/Neon.Harbour.S01E01.1080p.mkv"}}
	f.server(known)
	f.read(series)
	list, err = f.Versions(t.Context(), f.viewer, 1)
	if err != nil || len(list.Groups) != 2 {
		t.Fatalf("%+v, %v", list.Groups, err)
	}
	if episode = list.Groups[1]; episode.Keep == nil || !strings.Contains(episode.Keep.Path, "1080p") {
		t.Errorf("the media server knows which one it is: %+v", episode)
	}
	for name, want := range map[string]string{"cartographer-sample.mkv": AsideExtra, "The Cartographer-trailer.mp4": AsideExtra, "Pale.Horizon.2001.CD1.avi": AsidePart, "Sternenrand Part 2.mkv": "", "Directors.Cut.1080p.mkv": ""} {
		if r := f.find(name); r.Aside != want {
			t.Errorf("%s: %q, want %q", name, r.Aside, want)
		}
	}
	if r := f.find("Sternenrand Part 2.mkv"); r.TMDBID != 5 {
		t.Errorf("a sequel is taken for the first part: %+v", r.File)
	}
	if r := f.find("Glasshouse.mkv"); r.Match != domain.FileReview || r.Reason != domain.DoubtAmbiguous {
		t.Errorf("two movies share the name: %s, %s", r.Match, r.Reason)
	}
	if r := f.find("Nirgendwo (1987).mkv"); r.Match != domain.FileReview || r.Reason != domain.DoubtUnknown {
		t.Errorf("%s, %s", r.Match, r.Reason)
	}
	if r := f.find("S00E01.mkv"); r.TMDBID != 11 || r.Season != 0 || r.Runtime == 0 && r.Poster != "" {
		t.Errorf("special: %+v", r.File)
	}
	if r := f.find("Making of.mkv"); r.Name.Kind != domain.FileExtra && r.Reason != domain.DoubtEpisode {
		t.Errorf("%+v", r.File)
	}

	// The library counts what is on the disk, and the gap search is told once.
	owned, err := f.lib.Owned(t.Context())
	if err != nil || !owned["movie:1"] || !owned["series:11"] || owned["movie:2"] {
		t.Errorf("%v, %v", owned, err)
	}
	if p, err := f.lib.Presence(t.Context(), media.MediaSeries, 11); err != nil || p.Episodes[1] != 2 || p.Episodes[0] != 1 {
		t.Errorf("%+v, %v", p, err)
	}
	changes := f.changes
	f.prober.count()
	f.tmdb.queries = nil
	f.read(movies)
	if f.changes != changes || f.prober.count() != 0 || len(f.tmdb.queries) != 0 {
		t.Errorf("a second scan repeats work: %d changes, %v", f.changes-changes, f.tmdb.queries)
	}
	// Only the changed file is examined again.
	f.put("Filme/Glasshouse.mkv", 1200, "1080 90 h264 de")
	f.read(movies)
	if n := f.prober.count(); n != 1 || f.find("Glasshouse.mkv").Tech.Height != 1080 {
		t.Errorf("%d files examined", n)
	}
	// A moved one is not.
	if err := os.Rename(filepath.Join(f.root, "Filme/Glasshouse.mkv"), filepath.Join(f.root, "Filme/Pale Horizon (2001)/Glasshouse.mkv")); err != nil {
		t.Fatal(err)
	}
	f.read(movies)
	if n := f.prober.count(); n != 0 || f.find("(2001)/Glasshouse.mkv").Tech.Height != 1080 || f.list(f.admin, FileQuery{Query: "Glasshouse"}).Total != 1 {
		t.Errorf("%d files examined after moving one", n)
	}
	if strings.Contains(f.logs.String(), "Cartographer") || strings.Contains(f.logs.String(), "Filme") {
		t.Errorf("names in the log:\n%s", f.logs)
	}
}

// Whatever is wrong with a folder, its files must not count as gone.
func TestAFolderThatCannotBeReadKeepsItsFiles(t *testing.T) {
	many := func(f *fixture) {
		for i := range 30 {
			f.put(fmt.Sprintf("Filme/Titel %02d (2001)/Titel %02d (2001).mkv", i, i), 10, "")
		}
	}
	for name, test := range map[string]struct {
		breaks  func(t *testing.T, f *fixture)
		problem string
		fails   bool
		gone    int
	}{
		"root not mounted": {func(t *testing.T, f *fixture) {
			if err := os.Rename(f.root, f.root+".away"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(f.root + ".away") })
		}, domain.ProblemRoot, true, 0},
		"drive not mounted below the root": {func(_ *testing.T, f *fixture) { f.remove("Filme") }, domain.ProblemMissing, true, 0},
		"folder empty": {func(t *testing.T, f *fixture) {
			f.remove("Filme")
			if err := os.Mkdir(filepath.Join(f.root, "Filme"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, domain.ProblemEmpty, false, 0},
		"everything gone but some leftover": {func(_ *testing.T, f *fixture) {
			f.remove("Filme")
			f.put("Filme/readme.txt", 1, "")
		}, domain.ProblemEmpty, false, 0},
		"most of it gone": {func(_ *testing.T, f *fixture) {
			for i := range 20 {
				f.remove(fmt.Sprintf("Filme/Titel %02d (2001)", i))
			}
		}, domain.ProblemVanished, false, 0},
		"no permission": {func(t *testing.T, f *fixture) {
			f.disk.Fault = func(op, path string) error {
				if op == "enter" && path == "Filme" {
					return os.ErrPermission
				}
				return nil
			}
		}, domain.ProblemDenied, true, 0},
		"one directory not readable": {func(_ *testing.T, f *fixture) {
			f.disk.Fault = func(op, path string) error {
				if strings.Contains(path, "Titel 07") {
					return syscall.EIO
				}
				return nil
			}
			f.remove("Filme/Titel 08 (2001)") // this one really is gone
		}, domain.ProblemPartial, false, 1},
		"connection lost on the way": {func(_ *testing.T, f *fixture) {
			f.disk.Fault = func(op, path string) error {
				if path > "Filme/Titel 10" {
					return syscall.EHOSTDOWN
				}
				return nil
			}
		}, domain.ProblemIO, true, 0},
		"drive hangs": {func(_ *testing.T, f *fixture) {
			f.disk.Limit = 50 * time.Millisecond
			f.disk.Fault = func(op, path string) error {
				if path > "Filme/Titel 10" {
					time.Sleep(300 * time.Millisecond)
				}
				return nil
			}
		}, domain.ProblemTimeout, true, 0},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			many(f)
			id := f.folder("Filme", domain.RoleMovies, false)
			f.read(id)
			scanned := f.state(id).ScannedAt
			if n := f.list(f.admin, FileQuery{}).Total; n != 30 || scanned.IsZero() {
				t.Fatalf("%d files", n)
			}
			test.breaks(t, f)
			err := f.scan(t.Context(), scanPayload{Folder: id})
			if (err != nil) != test.fails {
				t.Fatalf("%v", err)
			}
			if err != nil && strings.Contains(err.Error(), "Filme") {
				t.Errorf("the error names the folder: %v", err)
			}
			state := f.state(id)
			if state.Problem != test.problem || !state.ScannedAt.Equal(scanned) || !state.AttemptedAt.After(scanned) {
				t.Errorf("problem %q, scanned %v", state.Problem, state.ScannedAt)
			}
			if n := f.list(f.admin, FileQuery{}).Total; n != 30-test.gone {
				t.Errorf("%d files are left", n)
			}
			// Once the folder is back, everything is as before without examining it.
			f.disk.Fault, f.disk.Limit = nil, 5*time.Second
			if _, err := os.Stat(f.root + ".away"); err == nil {
				if err := os.Rename(f.root+".away", f.root); err != nil {
					t.Fatal(err)
				}
			}
			f.prober.count()
			if test.problem == domain.ProblemPartial || test.problem == domain.ProblemIO || test.problem == domain.ProblemTimeout || test.problem == domain.ProblemDenied || test.problem == domain.ProblemRoot {
				f.read(id)
				if state := f.state(id); state.Problem != "" || state.Unconfirmed != 0 || f.prober.count() != 0 {
					t.Errorf("after the folder came back: %+v", state)
				}
			}
		})
	}
}

func TestDeletedFilesDisappearAndAPersonCanConfirmTheRest(t *testing.T) {
	f := newFixture(t)
	for i := range 6 {
		f.put(fmt.Sprintf("Filme/Titel %d (2001)/Titel %d (2001).mkv", i, i), 10, "")
	}
	id := f.folder("Filme", domain.RoleMovies, false)
	f.read(id)
	f.remove("Filme/Titel 0 (2001)")
	f.remove("Filme/Titel 1 (2001)/Titel 1 (2001).mkv") // leaves an empty directory behind
	f.read(id)
	if state := f.state(id); state.Files != 4 || state.Problem != "" {
		t.Fatalf("%+v", state)
	}
	for i := range 6 {
		f.remove(fmt.Sprintf("Filme/Titel %d (2001)", i))
	}
	f.read(id)
	if state := f.state(id); state.Files != 4 || state.Unconfirmed != 4 || state.Problem != domain.ProblemEmpty {
		t.Fatalf("%+v", state)
	}
	if n := f.list(f.admin, FileQuery{Show: ShowMissing}).Total; n != 4 {
		t.Fatalf("%d", n)
	}
	if _, err := f.AcceptMissing(t.Context(), f.sorter, id); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("%v", err)
	}
	if n, err := f.AcceptMissing(t.Context(), f.admin, id); err != nil || n != 4 {
		t.Fatalf("%d, %v", n, err)
	}
	if state := f.state(id); state.Files != 0 || state.Problem != "" {
		t.Fatalf("%+v", state)
	}
	if owned, err := f.lib.Owned(t.Context()); err != nil || len(owned) != 0 {
		t.Fatalf("%v, %v", owned, err)
	}
}

func TestAnInterruptedScanGoesOnWhereItStopped(t *testing.T) {
	f := newFixture(t)
	for i := range 12 {
		f.put(fmt.Sprintf("Filme/Titel %02d (2001).mkv", i), 10, "")
	}
	id := f.folder("Filme", domain.RoleMovies, false)
	ctx, cancel := context.WithCancel(t.Context())
	seen := 0
	var mu sync.Mutex
	f.prober.hold = func() {
		mu.Lock()
		defer mu.Unlock()
		if seen++; seen == 5 {
			if p := f.Progress(f.viewer); p == nil || p.Phase != PhaseProbe || p.Total != 12 || p.Done == 0 {
				t.Errorf("progress: %+v", p)
			}
			cancel()
		}
	}
	if err := f.scan(ctx, scanPayload{Folder: id}); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
	if f.Progress(f.admin) != nil {
		t.Error("an ended scan still shows progress")
	}
	first := f.prober.count()
	f.prober.hold = nil
	f.read(id)
	if second := f.prober.count(); first == 0 || second == 0 || first+second > 12+probeWorkers {
		t.Errorf("examined %d, then %d of 12 files", first, second)
	}
	if n := f.list(f.admin, FileQuery{Show: ShowPending}).Total; n != 0 {
		t.Errorf("%d files are left", n)
	}
}

func TestABrokenConnectionIsNotHeldAgainstTheFiles(t *testing.T) {
	f := newFixture(t)
	for i := range 20 {
		f.put(fmt.Sprintf("Filme/Titel %02d (2001).mkv", i), 10, "")
	}
	id := f.folder("Filme", domain.RoleMovies, false)
	// The tool reports the same for a damaged file and for a lost connection.
	f.prober.fail = probe.ErrInvalid
	f.disk.Fault = func(op, _ string) error {
		if op == "read" {
			return syscall.EIO
		}
		return nil
	}
	if err := f.scan(t.Context(), scanPayload{Folder: id}); err == nil {
		t.Fatal("the scan goes on although nothing can be read")
	}
	if l := f.list(f.admin, FileQuery{}); l.Total != 20 || l.Totals.Pending != 20 {
		t.Fatalf("%+v", l.Totals)
	}
	f.disk.Fault = nil
	f.read(id)
	if l := f.list(f.admin, FileQuery{}); l.Totals.Pending != 0 || l.Failed != 20 {
		t.Fatalf("damaged files: %+v, %d", l.Totals, l.Failed)
	}
	f.prober.fail = nil
	f.read(id) // damaged files are not tried again and again
	if f.prober.count() != 0 {
		t.Fatal("a damaged file is examined in every scan")
	}
	if err := f.scan(t.Context(), scanPayload{Folder: id, Manual: true}); err != nil || f.prober.count() != 20 {
		t.Fatalf("a person asks for another try: %v", err)
	}
}

func TestFolderRules(t *testing.T) {
	f := newFixture(t)
	for _, dir := range []string{"Medien/Filme/A", "Medien/Serien", "Downloads"} {
		if err := os.MkdirAll(filepath.Join(f.root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(f.root, "Downloads"), filepath.Join(f.root, "link")); err != nil {
		t.Fatal(err)
	}
	f.folder("Medien/Filme", domain.RoleMovies, false)
	for path, want := range map[string]error{"": ErrInvalid, ".": ErrInvalid, "/": ErrInvalid, "..": ErrInvalid, "Medien/../Downloads": ErrInvalid, "nichts": disk.ErrMissing, "link": disk.ErrLink,
		"Medien": ErrOverlap, "Medien/Filme/A": ErrOverlap, "Medien/Filme": ErrOverlap} {
		if _, err := f.AddFolder(t.Context(), f.admin, path, domain.RoleMovies, false); !errors.Is(err, want) {
			t.Errorf("%q: %v, want %v", path, err, want)
		}
	}
	if _, err := f.AddFolder(t.Context(), f.admin, "Downloads", "attic", false); !errors.Is(err, ErrInvalid) {
		t.Errorf("unknown role: %v", err)
	}
	for _, who := range []domain.Actor{f.viewer, f.sorter, f.member} {
		_, add := f.AddFolder(t.Context(), who, "Downloads", domain.RoleDownload, false)
		_, browse := f.Browse(t.Context(), who, "")
		_, list := f.Folders(t.Context(), who)
		for _, err := range []error{add, browse, list, f.UpdateFolder(t.Context(), who, 1, domain.RoleMovies, true), f.RemoveFolder(t.Context(), who, 1), f.SetInterval(t.Context(), who, 0)} {
			if !errors.Is(err, domain.ErrForbidden) {
				t.Errorf("%s: %v", who.Label, err)
			}
		}
	}
	f.folder("Downloads", domain.RoleDownload, false)
	b, err := f.Browse(t.Context(), f.admin, "")
	if err != nil || len(b.Places) != 2 || b.Places[0].Folder == nil || !b.Places[1].Around {
		t.Errorf("%+v, %v", b, err)
	}
	if b, err := f.Browse(t.Context(), f.admin, "Medien/Filme"); err != nil || b.Parent != "Medien" || len(b.Places) != 1 || !b.Places[0].Inside {
		t.Errorf("%+v, %v", b, err)
	}
	if b, err := f.Browse(t.Context(), f.admin, "link"); err != nil || b.Error != domain.ProblemLink {
		t.Errorf("%+v, %v", b, err)
	}
	if _, err := f.Browse(t.Context(), f.admin, "../.."); !errors.Is(err, ErrInvalid) {
		t.Errorf("%v", err)
	}
}

func TestOtherFoldersStayConfidential(t *testing.T) {
	f := newFixture(t)
	f.put("Privat/The Cartographer (2011).mkv", 100, "1080 100 h264 de")
	f.put("Privat/The Cartographer (2011) 2.mkv", 100, "1080 100 h264 de")
	id := f.folder("Privat", domain.RoleOther, false) // the box was not ticked
	if !f.state(id).AdminOnly {
		t.Fatal("a folder for other files starts out visible")
	}
	f.read(id)
	if len(f.tmdb.queries) != 0 {
		t.Fatalf("TMDB was asked: %v", f.tmdb.queries)
	}
	for _, secret := range []string{"Cartographer", "Privat"} {
		if strings.Contains(f.logs.String(), secret) {
			t.Fatalf("%q is in the log:\n%s", secret, f.logs)
		}
	}
	l := f.list(f.admin, FileQuery{})
	if l.Total != 2 || l.Totals.Groups != 0 || l.Rows[0].TMDBID != 0 || l.Rows[0].Name.Title != "" || l.Rows[0].Tech.Height != 1080 {
		t.Fatalf("%+v", l)
	}
	if _, err := f.Choose(t.Context(), f.admin, l.Rows[0].ID, media.MediaMovie, "x"); !errors.Is(err, domain.ErrNotFound) || len(f.tmdb.queries) != 0 {
		t.Fatalf("%v, %v", err, f.tmdb.queries)
	}
	if _, err := f.Assign(t.Context(), f.admin, Decision{File: l.Rows[0].ID, Kind: media.MediaMovie, TMDBID: 1}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("%v", err)
	}

	// A folder that becomes one loses what was looked up about it.
	f.put("Filme/The Cartographer (2011).mkv", 100, "")
	movies := f.folder("Filme", domain.RoleMovies, false)
	f.read(movies)
	if owned, _ := f.lib.Owned(t.Context()); !owned["movie:1"] {
		t.Fatal("not published")
	}
	if err := f.UpdateFolder(t.Context(), f.admin, movies, domain.RoleOther, false); err != nil {
		t.Fatal(err)
	}
	if r := f.find("Filme/The Cartographer (2011).mkv"); r.TMDBID != 0 || r.Name.Title != "" || !r.AdminOnly {
		t.Fatalf("%+v", r.File)
	}
	if owned, _ := f.lib.Owned(t.Context()); owned["movie:1"] {
		t.Fatal("the title is still published")
	}
}

func TestHiddenFoldersExistForAdministratorsOnly(t *testing.T) {
	f := newFixture(t)
	f.put("Filme/The Cartographer (2011).1080p.mkv", 900, "1080 100 h264 de")
	f.put("Geheim/The Cartographer (2011).x265.mkv", 400, "1080 100 hevc de")
	f.put("Geheim/Pale Horizon (2001).mkv", 100, "1080 100 hevc de")
	f.put("Geheim/Unbekanntes Werk.mkv", 100, "1080 100 hevc de")
	open, hidden := f.folder("Filme", domain.RoleMovies, false), f.folder("Geheim", domain.RoleMovies, true)
	f.read(open)
	f.read(hidden)
	secret := f.find("Geheim/Pale Horizon (2001).mkv").ID

	for _, who := range []domain.Actor{f.viewer, f.sorter} {
		l := f.list(who, FileQuery{})
		if l.Total != 1 || l.Totals.Files != 1 || l.Totals.Review != 0 || l.Totals.Groups != 0 || l.Totals.Titles != 1 || len(l.Folders) != 1 || slices.Contains(l.Codecs, "hevc") {
			t.Errorf("%s sees %+v, %+v", who.Label, l.Totals, l.Folders)
		}
		if n := f.list(who, FileQuery{Query: "Horizon"}).Total + f.list(who, FileQuery{Folders: []int64{hidden}}).Total; n != 0 {
			t.Errorf("%s finds %d hidden files", who.Label, n)
		}
		if v, err := f.Versions(t.Context(), who, 1); err != nil || len(v.Groups) != 0 || v.Totals.Saving != 0 {
			t.Errorf("%s compares with hidden files: %+v, %v", who.Label, v, err)
		}
		if r, err := f.Review(t.Context(), who, 1); err != nil || r.Total != 0 || len(r.Groups) != 0 {
			t.Errorf("%+v, %v", r, err)
		}
		if _, err := f.File(t.Context(), who, secret); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("%v", err)
		}
		if of, err := f.OfTitle(t.Context(), who, media.MediaMovie, 4); err != nil || len(of.Rows) != 0 {
			t.Errorf("%+v, %v", of, err)
		}
		if sums, err := f.Summaries(t.Context(), who); err != nil || len(sums) != 1 {
			t.Errorf("%+v, %v", sums, err)
		}
		if titles, err := f.lib.Titles(t.Context(), who, library.ListQuery{}); err != nil || len(titles.Titles) != 1 || titles.Total != 1 {
			t.Errorf("%+v, %v", titles, err)
		}
	}
	for _, err := range []error{f.Scan(t.Context(), f.sorter, hidden), func() error {
		_, err := f.Assign(t.Context(), f.sorter, Decision{File: secret, Ignore: true})
		return err
	}(), func() error { _, err := f.Choose(t.Context(), f.sorter, secret, "", ""); return err }()} {
		if !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("%v", err)
		}
	}
	// Nobody else learns that somebody has the title, not even without any right.
	if owned, err := f.lib.Owned(t.Context()); err != nil || owned["movie:4"] || !owned["movie:1"] {
		t.Errorf("%v, %v", owned, err)
	}
	if titles, err := f.lib.Titles(t.Context(), f.admin, library.ListQuery{}); err != nil || len(titles.Titles) != 2 {
		t.Errorf("administrators see %+v, %v", titles, err)
	}
	if l := f.list(f.admin, FileQuery{}); l.Total != 4 || l.Totals.Groups != 1 || l.Totals.Review != 1 {
		t.Errorf("%+v", l.Totals)
	}
	// The progress of a hidden folder and its tasks are nobody's business either.
	f.mu.Lock()
	f.progress = &Progress{Folder: domain.Folder{ID: hidden, AdminOnly: true}}
	f.mu.Unlock()
	if f.Progress(f.sorter) != nil || f.Progress(f.admin) == nil {
		t.Error("progress of a hidden folder")
	}
	f.mu.Lock()
	f.progress = nil
	f.mu.Unlock()
	if err := f.Scan(t.Context(), f.admin, hidden); err != nil {
		t.Fatal(err)
	}
	recent, err := f.queue.Recent(t.Context(), 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range recent {
		if task.Type == TaskScanHidden || strings.Contains(string(task.Payload), strconv.FormatInt(hidden, 10)) {
			t.Errorf("the list of tasks shows %+v", task)
		}
	}
	if strings.Contains(f.logs.String(), "folder="+strconv.FormatInt(hidden, 10)) {
		t.Errorf("the log mentions the hidden folder:\n%s", f.logs)
	}

	// Hiding a folder takes effect at once.
	if err := f.UpdateFolder(t.Context(), f.admin, open, domain.RoleMovies, true); err != nil {
		t.Fatal(err)
	}
	if l := f.list(f.viewer, FileQuery{}); l.Total != 0 || len(l.Folders) != 0 {
		t.Errorf("%+v", l)
	}
	if owned, err := f.lib.Owned(t.Context()); err != nil || len(owned) != 0 {
		t.Errorf("%v, %v", owned, err)
	}
	for _, q := range []func() error{
		func() error { _, err := f.Files(t.Context(), f.member, FileQuery{}); return err },
		func() error { _, err := f.Versions(t.Context(), f.member, 1); return err },
		func() error { _, err := f.Review(t.Context(), f.member, 1); return err },
		func() error { _, err := f.File(t.Context(), f.member, secret); return err },
		func() error { _, err := f.OfTitle(t.Context(), f.member, media.MediaMovie, 1); return err },
		func() error { _, err := f.Totals(t.Context(), f.member); return err },
		func() error { return f.Scan(t.Context(), f.viewer, 0) },
		func() error { return f.Cancel(t.Context(), f.viewer, 0) },
	} {
		if err := q(); !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("%v", err)
		}
	}
}

// A folder that was hidden or removed while the answer got lost must not stay
// known to others.
func TestHidingAFolderIsFinishedLater(t *testing.T) {
	for name, finish := range map[string]func(f *fixture, id int64) error{
		"again": func(f *fixture, id int64) error {
			return f.UpdateFolder(t.Context(), f.admin, id, domain.RoleMovies, true)
		},
		"restart": func(f *fixture, _ int64) error { return f.Refresh(t.Context()) },
		"nobody waits": func(f *fixture, _ int64) error {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			return f.publish(ctx)
		},
		"removed": func(f *fixture, id int64) error {
			if err := f.store.RemoveFolder(t.Context(), id); err != nil {
				return err
			}
			if err := f.RemoveFolder(t.Context(), f.admin, id); !errors.Is(err, domain.ErrNotFound) {
				return fmt.Errorf("removed twice: %w", err)
			}
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.put("Filme/The Cartographer (2011).mkv", 900, "1080 100 h264 de")
			id := f.folder("Filme", domain.RoleMovies, false)
			f.read(id)
			if err := f.store.UpdateFolder(t.Context(), id, domain.RoleMovies, true); err != nil {
				t.Fatal(err)
			}
			if err := finish(f, id); err != nil {
				t.Fatal(err)
			}
			if owned, err := f.lib.Owned(t.Context()); err != nil || len(owned) != 0 {
				t.Errorf("%v, %v", owned, err)
			}
		})
	}
}

// If the files cannot be read at the start, nothing stays published that may be
// hidden by now.
func TestUnreadableFilesArePublishedNoLonger(t *testing.T) {
	f := newFixture(t)
	f.put("Filme/The Cartographer (2011).mkv", 900, "1080 100 h264 de")
	f.read(f.folder("Filme", domain.RoleMovies, false))
	db, err := sql.Open("sqlite", "file:"+f.store.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`UPDATE files SET technical = 'damaged'`); err != nil {
		t.Fatal(err)
	}
	if err := f.Refresh(t.Context()); err == nil {
		t.Fatal("no error")
	}
	if owned, err := f.lib.Owned(t.Context()); err != nil || len(owned) != 0 {
		t.Errorf("%v, %v", owned, err)
	}
}

// A drive that is mounted inside a media folder can be missing as well.
func TestAnEmptyMountPointInsideAFolderKeepsItsFiles(t *testing.T) {
	f := newFixture(t)
	for i := range 3 {
		f.put(fmt.Sprintf("Filme/Platte A/Titel %d (2001)/Titel %d (2001).mkv", i, i), 10, "")
	}
	for i := range 9 {
		f.put(fmt.Sprintf("Filme/Platte B/Werk %d (2002)/Werk %d (2002).mkv", i, i), 10, "")
	}
	id := f.folder("Filme", domain.RoleMovies, false)
	f.read(id)
	for i := range 3 {
		f.remove(fmt.Sprintf("Filme/Platte A/Titel %d (2001)", i))
	}
	f.read(id)
	if state := f.state(id); state.Files != 12 || state.Unconfirmed != 3 || state.Problem != domain.ProblemPartial {
		t.Fatalf("%+v", state)
	}
}

// Names the file system cannot open are the fault of the name, not of the drive.
func TestStrangeNamesDoNotStopAScan(t *testing.T) {
	f := newFixture(t)
	for i := range 6 {
		f.put(fmt.Sprintf(`Filme/Back\\slash %d (2001).mkv`, i), 10, "")
	}
	f.put("Filme/The Cartographer (2011).mkv", 900, "1080 100 h264 de")
	id := f.folder("Filme", domain.RoleMovies, false)
	f.read(id)
	if state := f.state(id); state.Problem != "" || f.find("Filme/The Cartographer (2011).mkv").Probe != domain.ProbeOK {
		t.Fatalf("%+v", state)
	}
	if file := f.find(`Filme/Back\\slash 0 (2001).mkv`); file.Probe != domain.ProbeFailed || file.ProbeError != "name" {
		t.Errorf("%+v", file)
	}
}

func TestAPersonAssignsUnclearFiles(t *testing.T) {
	f := newFixture(t)
	f.put("Serien/Eiswelten Spezial/S01E01.mkv", 100, "")
	f.put("Serien/Eiswelten Spezial/S01E02.mkv", 100, "")
	f.put("Serien/Neon Harbour/Der Sturm.mkv", 100, "")
	id := f.folder("Serien", domain.RoleSeries, false)
	f.read(id)
	list, err := f.Review(t.Context(), f.sorter, 1)
	if err != nil || list.Total != 3 || len(list.Groups) != 2 || len(list.Groups[0].Files) != 2 {
		t.Fatalf("%+v, %v", list, err)
	}
	storm := list.Groups[1]
	if storm.Reason != domain.DoubtEpisode || storm.TMDBID != 11 || storm.Known != "Neon Harbour" {
		t.Errorf("the series is known: %+v", storm)
	}
	c, err := f.Choose(t.Context(), f.sorter, list.Groups[0].First(), "", "")
	if err != nil || c.Same != 2 || c.Query != "Eiswelten Spezial" || c.Kind != media.MediaSeries || len(c.Results) != 1 || c.Results[0].TMDBID != 12 {
		t.Fatalf("%+v, %v", c, err)
	}
	if _, err := f.Assign(t.Context(), f.viewer, Decision{File: c.File.ID, Kind: media.MediaSeries, TMDBID: 12}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("%v", err)
	}
	if n, err := f.Assign(t.Context(), f.sorter, Decision{File: c.File.ID, Same: true, Kind: media.MediaSeries, TMDBID: 12}); err != nil || n != 2 {
		t.Fatalf("%d, %v", n, err)
	}
	if _, err := f.Assign(t.Context(), f.sorter, Decision{File: storm.First(), Kind: media.MediaSeries, TMDBID: 11}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("without an episode: %v", err)
	}
	if _, err := f.Assign(t.Context(), f.sorter, Decision{File: storm.First(), Kind: media.MediaSeries, TMDBID: 11, Number: true, Season: 2, Episodes: []int{4, 5}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Assign(t.Context(), f.sorter, Decision{File: storm.First(), Kind: media.MediaSeries, TMDBID: 999, Number: true, Season: 2, Episodes: []int{4}}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("a title TMDB does not know: %v", err)
	}
	// Decisions survive the next scan and a move.
	if err := os.Rename(filepath.Join(f.root, "Serien/Neon Harbour"), filepath.Join(f.root, "Serien/Neon Harbour (2015)")); err != nil {
		t.Fatal(err)
	}
	f.read(id)
	r := f.find("Neon Harbour (2015)/Der Sturm.mkv")
	if r.Match != domain.FileManual || r.TMDBID != 11 || r.Season != 2 || !slices.Equal(r.Episodes, []int{4, 5}) {
		t.Fatalf("%+v", r.File)
	}
	if p, err := f.lib.Presence(t.Context(), media.MediaSeries, 11); err != nil || p.Episodes[2] != 2 {
		t.Fatalf("%+v, %v", p, err)
	}
	if _, err := f.Assign(t.Context(), f.sorter, Decision{File: r.ID, Reset: true}); err != nil {
		t.Fatal(err)
	}
	f.read(id)
	if r := f.find("Der Sturm.mkv"); r.Match != domain.FileReview {
		t.Fatalf("%+v", r.File)
	}
	if _, err := f.Assign(t.Context(), f.sorter, Decision{File: r.ID, Ignore: true}); err != nil || f.list(f.admin, FileQuery{Show: ShowReview}).Total != 0 {
		t.Fatalf("%v", err)
	}
}

// Media servers have identified their files already, whatever they are called.
func TestMediaServersHelpToRecognizeFiles(t *testing.T) {
	f := newFixture(t)
	settings := f.cfg.Get()
	src := config.Source{ID: "home", Type: media.Jellyfin, Name: "Home", Enabled: true, Jellyfin: config.JellyfinSettings{URL: "https://media.example.test", APIKey: "x"}, Libraries: []config.Library{{ID: "all", Name: "All", Enabled: true}}}
	settings.Sources = append(settings.Sources, src)
	if err := f.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	src, _ = f.cfg.Get().Source("home")
	one, two, three := 1, 2, 3
	ref := []media.Reference{{ID: "home", Type: media.Jellyfin, Name: "Home", LibraryID: "home/all"}}
	snapshot := media.Snapshot{Items: []media.Item{
		{ID: "a", Name: "The Cartographer", Type: media.Movie, ProductionYear: 2011, ProviderIDs: map[string]string{"Tmdb": "1"}, Path: "/media/movies/Kartograf/film.mkv", References: ref},
		{ID: "b", Name: "Neon Harbour", Type: media.Series, ProductionYear: 2015, ProviderIDs: map[string]string{"Tmdb": "11"}, References: ref, Episodes: []media.Item{
			{ParentIndexNumber: &one, IndexNumber: &one, Path: "/media/tv/NH/Season 1/S01E01.mkv"}, {ParentIndexNumber: &one, IndexNumber: &three, Path: "/media/tv/NH/Season 1/S01E03.mkv"}}},
		{ID: "c", Name: "Pale Horizon", Type: media.Movie, ProductionYear: 2001, ProviderIDs: map[string]string{"Tmdb": "4"}, References: ref},
	}}
	if err := f.st.SaveSourceAttempt(t.Context(), src.ID, src.Fingerprint(), &snapshot, ""); err != nil {
		t.Fatal(err)
	}
	f.put("Filme/Kartograf/film.mkv", 100, "")
	f.put("Serien/NH/Season 1/S01E01.mkv", 100, "")
	f.put("Serien/NH/Season 1/S01E02.mkv", 100, "")
	f.read(f.folder("Filme", domain.RoleMovies, false))
	f.read(f.folder("Serien", domain.RoleSeries, false))
	if r := f.find("Kartograf/film.mkv"); r.TMDBID != 1 || r.Match != domain.FileFound {
		t.Errorf("%+v", r.File)
	}
	if r := f.find("S01E01.mkv"); r.TMDBID != 11 {
		t.Errorf("%+v", r.File)
	}
	e02 := f.find("S01E02.mkv")
	if _, err := f.Assign(t.Context(), f.sorter, Decision{File: e02.ID, Kind: media.MediaSeries, TMDBID: 11}); err != nil {
		t.Fatal(err)
	}

	// Both sides are counted together, and what they disagree about is explained.
	if p, err := f.lib.Presence(t.Context(), media.MediaSeries, 11); err != nil || p.Episodes[1] != 3 {
		t.Errorf("%+v, %v", p, err)
	}
	state, err := f.lib.TitleState(t.Context(), f.viewer, media.MediaSeries, 11)
	if err != nil || !slices.Equal(state.Difference.OnlyDisk, [][2]int{{one, two}}) || !slices.Equal(state.Difference.OnlyServer, [][2]int{{one, three}}) {
		t.Errorf("%+v, %v", state.Difference, err)
	}
	all, err := f.lib.Differences(t.Context(), f.viewer)
	if err != nil || len(all) != 2 || !all[1].NotOnDisk || all[1].TMDBID != 4 {
		t.Errorf("%+v, %v", all, err)
	}
	export, err := f.lib.Export(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range export.Catalog.Items {
		if item.Path != "" || slices.ContainsFunc(item.Episodes, func(e media.Item) bool { return e.Path != "" }) {
			t.Errorf("the export tells where %s is", item.Name)
		}
	}
}

func TestWithoutTMDBFilesWaitForTheirTitle(t *testing.T) {
	f := newFixture(t)
	settings := f.cfg.Get()
	settings.TMDB.APIKey = ""
	if err := f.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	f.put("Filme/The Cartographer (2011).mkv", 100, "")
	id := f.folder("Filme", domain.RoleMovies, false)
	f.read(id)
	if r := f.find("The Cartographer (2011).mkv"); r.Match != domain.FileNew || r.Probe != domain.ProbeOK || len(f.tmdb.queries) != 0 {
		t.Fatalf("%+v", r.File)
	}
	settings.TMDB.APIKey = "fixture"
	if err := f.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	f.tmdb.fail = errors.New("no connection to The Cartographer")
	if err := f.scan(t.Context(), scanPayload{Folder: id}); err == nil {
		t.Fatal("a failed lookup is not repeated")
	}
	f.tmdb.fail = nil
	f.read(id)
	if r := f.find("The Cartographer (2011).mkv"); r.TMDBID != 1 {
		t.Fatalf("%+v", r.File)
	}
}
