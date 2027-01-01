package library

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/connectors/tmdb"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/source"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/titles"
)

// ErrLookup reports that TMDB could not confirm a title.
var ErrLookup = errors.New("title lookup failed")

// ErrBusy reports that a person has used up their requests to TMDB for now.
var ErrBusy = titles.ErrBusy

// Service reads the inventory and changes the shared virtual collection.
type Service struct {
	cfg    *config.Manager
	store  *store.Store
	titles *titles.Service
	log    *slog.Logger
	files  Files

	mu     sync.Mutex
	cached *inventory
}

// Files answers what the media folders have, as far as the asking person may know.
type Files interface {
	Summaries(ctx context.Context, actor domain.Actor) (map[string]FileSummary, error)
	// Own lists the titles TMDB does not know that somebody may know about.
	Own(ctx context.Context, actor domain.Actor) ([]FileSummary, error)
}

// FileSummary says what the media folders have of a title.
type FileSummary struct {
	Kind     string
	TMDBID   int64
	Name     string
	Year     int
	Poster   string
	Files    int
	Versions int // titles or episodes that exist more than once
	Lines    int // of the best picture
	Range    string
	Hidden   bool // everything is in folders for administrators only
}

// WithFiles connects the media folders.
func (s *Service) WithFiles(f Files) *Service {
	s.files = f
	return s
}

// inventory is the combined catalog as of one version of the saved snapshots.
type inventory struct {
	version uint64
	token   string
	catalog media.Catalog
	owned   map[string]bool
	items   map[string]int // position in the catalog
	servers map[string]*holding
	disk    map[string]*holding
	// folders says for which kinds of titles there is a media folder.
	folders map[string]bool
}

// holding is what one side has of a title.
type holding struct {
	name     string
	year     int
	stale    bool
	episodes map[[2]int]bool
}

// New builds the service.
func New(cfg *config.Manager, st *store.Store, model *titles.Service, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{cfg: cfg, store: st, titles: model, log: log}
}

// LatestRun returns the most recent comparison regardless of its status.
func (s *Service) LatestRun(ctx context.Context) (*media.ScanRun, error) {
	return s.store.LatestRun(ctx)
}

// Names returns further names of titles by their keys.
func (s *Service) Names(ctx context.Context) (map[string][]string, error) { return s.titles.Names(ctx) }

// Catalog returns the current combined inventory. It is shared between readers
// and must not be changed.
func (s *Service) Catalog(ctx context.Context) (media.Catalog, error) {
	inv, err := s.inventory(ctx)
	if err != nil {
		return media.Catalog{}, err
	}
	return inv.catalog, nil
}

// inventory combines the saved snapshots once per change instead of once per
// page: with a large library, decoding them dominates everything else.
func (s *Service) inventory(ctx context.Context) (*inventory, error) {
	settings := s.cfg.Get()
	version, token := s.store.InventoryVersion(), settings.SourcesToken()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cached != nil && s.cached.version == version && s.cached.token == token {
		return s.cached, nil
	}
	catalog, err := source.Catalog(ctx, s.store, settings, false, nil)
	if err != nil {
		return nil, err
	}
	owned, items := map[string]bool{}, map[string]int{}
	for i, item := range catalog.Items {
		if id := item.TMDBID(); id > 0 && !item.WatchOnly {
			owned[media.Key(item.Type, id)] = true
			items[media.Key(item.Type, id)] = i
		}
	}
	servers, err := source.Saved(ctx, s.store, settings)
	if err != nil {
		return nil, err
	}
	files, err := s.store.SourceSnapshot(ctx, media.Disk, media.Disk)
	if err != nil {
		return nil, err
	}
	inv := &inventory{version: version, token: token, catalog: catalog, owned: owned, items: items, servers: holdings(servers), folders: map[string]bool{}}
	if files.Snapshot != nil {
		inv.disk = holdings(files.Snapshot.Items)
		for _, l := range files.Snapshot.Libraries {
			if l.Type != string(domain.RoleSeries) {
				inv.folders[media.MediaMovie] = true
			}
			if l.Type != string(domain.RoleMovies) {
				inv.folders[media.MediaSeries] = true
			}
		}
	}
	s.cached = inv
	return s.cached, nil
}

func holdings(items []media.Item) map[string]*holding {
	out := map[string]*holding{}
	for _, item := range items {
		id := item.TMDBID()
		if id <= 0 {
			continue
		}
		key := media.Key(item.Type, id)
		h := out[key]
		if h == nil {
			h = &holding{name: item.Name, year: item.ProductionYear, episodes: map[[2]int]bool{}}
			out[key] = h
		}
		h.stale = h.stale || item.Stale() || item.Incomplete
		for _, ep := range item.Episodes {
			if ep.ParentIndexNumber != nil && ep.IndexNumber != nil {
				h.episodes[[2]int{*ep.ParentIndexNumber, *ep.IndexNumber}] = true
			}
		}
	}
	return out
}

// Owned returns the keys of all titles on a media server or in a media folder
// everybody may know about. It says nothing about
// where they are or what is missing, so every account may know it.
func (s *Service) Owned(ctx context.Context) (map[string]bool, error) {
	inv, err := s.inventory(ctx)
	if err != nil {
		return nil, err
	}
	return inv.owned, nil
}

// HasFolders reports whether there is a media folder everybody may know about.
func (s *Service) HasFolders(ctx context.Context) bool {
	inv, err := s.inventory(ctx)
	return err == nil && len(inv.folders) > 0
}

// Presence says how much of a title is on a media server.
type Presence struct {
	Owned    bool
	Episodes map[int]int     // by season
	Numbers  map[[2]int]bool // season and episode
}

// Part returns how many files a part of a title needs that are released by now, and how
// many of them are there. A movie needs one.
func (p Presence) Part(t media.Title, scope domain.Scope) (have, released int) {
	switch {
	case t.Kind == media.MediaMovie:
		if p.Owned {
			have = 1
		}
		return have, 1
	case scope.Episode > 0:
		if p.Numbers[[2]int{scope.Season, scope.Episode}] {
			have = 1
		}
		return have, 1
	}
	for _, sn := range t.Seasons {
		if sn.Number == 0 || (scope.Season > 0 && sn.Number != scope.Season) {
			continue
		}
		n := sn.EpisodeCount
		if next := t.NextEpisode; next != nil && next.Season > 0 {
			if sn.Number == next.Season {
				n = max(0, next.Number-1)
			} else if sn.Number > next.Season {
				n = 0
			}
		}
		released += n
		have += min(n, p.Episodes[sn.Number])
	}
	return have, released
}

// Presence returns how much of a title is there. It is meant for people who wish
// for titles and those who decide about it: they need to know what is missing.
func (s *Service) Presence(ctx context.Context, kind string, id int64) (Presence, error) {
	inv, err := s.inventory(ctx)
	if err != nil {
		return Presence{}, err
	}
	i, ok := inv.items[media.Key(kind, id)]
	if !ok {
		return Presence{}, nil
	}
	p := Presence{Owned: true, Episodes: map[int]int{}, Numbers: map[[2]int]bool{}}
	for _, e := range inv.catalog.Items[i].Episodes {
		if e.ParentIndexNumber != nil {
			p.Episodes[*e.ParentIndexNumber]++
			if e.IndexNumber != nil {
				p.Numbers[[2]int{*e.ParentIndexNumber, *e.IndexNumber}] = true
			}
		}
	}
	return p, nil
}

// Presentation returns the inventory and the published comparison that links
// and badges of a page are derived from.
func (s *Service) Presentation(ctx context.Context) (media.Catalog, *media.ScanRun, error) {
	catalog, err := s.Catalog(ctx)
	if err != nil {
		return catalog, nil, fmt.Errorf("catalog: %w", err)
	}
	run, err := s.store.LatestSuccessfulRun(ctx)
	if err != nil {
		return catalog, nil, fmt.Errorf("latest comparison: %w", err)
	}
	return catalog, run, nil
}

// History returns daily totals for up to limit days, oldest first.
func (s *Service) History(ctx context.Context, limit int) ([]media.RunTotals, error) {
	return s.store.SuccessfulRunTotals(ctx, limit)
}

// Tracked returns the shared virtual collection and its revision.
func (s *Service) Tracked(ctx context.Context) ([]media.VirtualEntry, int64, error) {
	return s.store.VirtualEntries(ctx)
}

// Track adds a title to the shared virtual collection after TMDB confirmed it.
func (s *Service) Track(ctx context.Context, actor domain.Actor, kind string, id int64) (media.VirtualEntry, error) {
	entry := media.VirtualEntry{Type: kind, TMDBID: id}
	if !actor.Can(domain.Download) {
		return entry, domain.ErrForbidden
	}
	ctx, done, err := s.titles.Personal(ctx, actor.UserID, 1)
	if err != nil {
		return entry, err
	}
	defer done()
	t, err := s.Confirm(ctx, strings.ToLower(kind), id)
	if err != nil {
		return entry, err
	}
	entry.Title, entry.Year, entry.Poster = t.Name, t.Year, t.Poster
	return entry, s.store.MutateVirtual(ctx, entry, false)
}

// ErrFormat reports a file without a collection.
var ErrFormat = errors.New("the file has no collection")

const (
	mostTracked = 10_000
	longestName = 400
)

var posterPath = regexp.MustCompile(`^/[A-Za-z0-9_-]{1,100}\.(?:jpg|png)$`)

// tracked reads the collection of an export, one entry after the other: a small file can hold
// more of them than fit into memory.
func tracked(file io.Reader) ([]media.VirtualEntry, error) {
	in := json.NewDecoder(file)
	if t, err := in.Token(); err != nil || t != json.Delim('{') {
		return nil, ErrFormat
	}
	var out []media.VirtualEntry
	for in.More() {
		key, err := in.Token()
		if err != nil {
			return nil, ErrFormat
		}
		if key != "watchCollection" {
			var other json.RawMessage
			if in.Decode(&other) != nil {
				return nil, ErrFormat
			}
			continue
		}
		if t, err := in.Token(); err != nil || t != json.Delim('[') {
			return nil, ErrFormat
		}
		for in.More() {
			var v media.VirtualEntry
			if len(out) >= mostTracked || in.Decode(&v) != nil {
				return nil, ErrFormat
			}
			out = append(out, v)
		}
		if _, err := in.Token(); err != nil {
			return nil, ErrFormat
		}
	}
	if _, err := in.Token(); err != nil || len(out) == 0 {
		return nil, ErrFormat
	}
	return out, nil
}

// TrackAll adds the virtual collection of an export, of waim or of another installation. It
// only adds: what is there stays as it is. known are titles that were there before.
func (s *Service) TrackAll(ctx context.Context, actor domain.Actor, file io.Reader) (added, known int, err error) {
	if !actor.Can(domain.Download) {
		return 0, 0, domain.ErrForbidden
	}
	collection, err := tracked(file)
	if err != nil {
		return 0, 0, err
	}
	there, _, err := s.store.VirtualEntries(ctx)
	if err != nil {
		return 0, 0, err
	}
	have := map[string]bool{}
	for _, v := range there {
		have[media.Key(v.Type, v.TMDBID)] = true
	}
	for i := range collection {
		v := &collection[i]
		if v.Title = strings.TrimSpace(v.Title); (v.Type != media.Movie && v.Type != media.Series) || v.TMDBID <= 0 || v.Title == "" || len(v.Title) > longestName {
			return 0, 0, ErrFormat // nothing of a file that is not understood
		}
		if !posterPath.MatchString(v.Poster) {
			v.Poster = ""
		}
	}
	for _, v := range collection {
		if key := media.Key(v.Type, v.TMDBID); !have[key] {
			if err := s.store.MutateVirtual(ctx, v, false); err != nil {
				return added, known, err
			}
			have[key] = true
			added++
		} else {
			known++
		}
	}
	return added, known, nil
}

// Confirm returns the details of a title. Unless everybody can see why it is
// stored, it asks TMDB, so that the answer does not tell who looked at it.
func (s *Service) Confirm(ctx context.Context, kind string, id int64) (*media.Title, error) {
	stored, err := s.titles.Lookup(ctx, kind, id)
	if err != nil {
		return nil, err
	}
	owned, err := s.Owned(ctx)
	if err != nil {
		return nil, err
	}
	load := s.titles.Fetch
	if stored != nil && (stored.Monitored || owned[stored.Key()]) {
		load = s.titles.Details
	}
	t, err := load(ctx, kind, id)
	if err != nil {
		return nil, errors.Join(ErrLookup, err)
	}
	return t, nil
}

// Untrack removes a title from the shared virtual collection.
func (s *Service) Untrack(ctx context.Context, actor domain.Actor, kind string, id int64) error {
	if !actor.Can(domain.Download) {
		return domain.ErrForbidden
	}
	return s.store.MutateVirtual(ctx, media.VirtualEntry{Type: kind, TMDBID: id}, true)
}

// Search looks up titles that can be added to the virtual collection, wished for or
// loaded.
func (s *Service) Search(ctx context.Context, actor domain.Actor, kind, query string) ([]media.VirtualEntry, error) {
	if !actor.Can(domain.Download) && !actor.Can(domain.Wish) {
		return nil, domain.ErrForbidden
	}
	ctx, done, err := s.titles.Personal(ctx, actor.UserID, 1)
	if err != nil {
		return nil, err
	}
	defer done()
	results, err := titles.Client(s.cfg.Get(), s.store).SearchTitles(ctx, kind, query)
	if err != nil {
		return nil, errors.Join(ErrLookup, err)
	}
	out := make([]media.VirtualEntry, 0, len(results))
	for _, item := range results {
		out = append(out, media.VirtualEntry{Type: kind, TMDBID: item.ID, Title: item.DisplayTitle(), Year: yearNumber(item.Year()), Poster: item.PosterPath})
	}
	return out, nil
}

// Ownership evaluates how completely the tracked titles are owned.
func (s *Service) Ownership(entries []media.VirtualEntry, run, latest *media.ScanRun, updating bool) map[string]string {
	return collectionOwnership(entries, run, latest, s.cfg.Get().Scan.IncludeSpecials, updating, time.Now())
}

func yearNumber(s string) int {
	if len(s) >= 4 {
		n, _ := strconv.Atoi(s[:4])
		return n
	}
	return 0
}

// Export builds the downloadable state of inventory and comparison.
func (s *Service) Export(ctx context.Context) (media.SyncState, error) {
	state, err := s.store.ExportSyncState(ctx)
	if err != nil {
		return state, err
	}
	catalog, err := s.Catalog(ctx)
	if err != nil {
		return state, err
	}
	state.Catalog = withoutPaths(catalog)
	if state.Run, err = s.CurrentRun(ctx); err != nil || state.Run == nil {
		return state, err
	}
	state.Findings, err = s.Findings(ctx, state.Run)
	return state, err
}

// withoutPaths copies the inventory without the places of its files, which only
// serve to recognize them.
func withoutPaths(c media.Catalog) *media.Catalog {
	c.Items = slices.Clone(c.Items)
	for i := range c.Items {
		c.Items[i].Path = ""
		c.Items[i].Episodes = slices.Clone(c.Items[i].Episodes)
		for j := range c.Items[i].Episodes {
			c.Items[i].Episodes[j].Path = ""
		}
	}
	return &c
}

// StoredMetadata counts the titles, seasons and collections kept for the shared
// inventory. What only individual people look at is not part of the number.
func (s *Service) StoredMetadata(ctx context.Context) (int, error) {
	_, shared, err := s.store.ModelEntries(ctx, time.Time{})
	return shared, err
}

// CheckTMDB verifies the TMDB credentials in settings.
func (s *Service) CheckTMDB(ctx context.Context, settings config.Settings) error {
	return tmdb.New(settings.TMDB.APIKey, settings.TMDB.Language, settings.TMDB.Region, settings.Scan.TMDBRateLimitRPS).Ping(ctx)
}

// CheckSource verifies the connection to a media server.
func (s *Service) CheckSource(ctx context.Context, src config.Source) error {
	adapter, err := source.New(src)
	if err != nil {
		return err
	}
	return adapter.(source.Tester).Test(ctx)
}

// SourceLibraries lists the libraries a media server offers.
func (s *Service) SourceLibraries(ctx context.Context, src config.Source) ([]media.Library, error) {
	adapter, err := source.New(src)
	if err != nil {
		return nil, err
	}
	return adapter.Libraries(ctx)
}

// Reduced readings that decide whether diagnostics have to be rebuilt.
type (
	DiagnosticBasis  = store.DiagnosticBasis
	DiagnosticRun    = store.DiagnosticRun
	DiagnosticSource = store.DiagnosticSource
)

// DiagnosticBasis returns what the diagnostics depend on.
func (s *Service) DiagnosticBasis(ctx context.Context) (DiagnosticBasis, error) {
	return s.store.DiagnosticBasis(ctx)
}

// DiagnosticRunMetadata returns the metadata of one comparison.
func (s *Service) DiagnosticRunMetadata(ctx context.Context, id int64) (media.RunMetadata, error) {
	return s.store.DiagnosticRunMetadata(ctx, id)
}

// DiagnosticSourceWarnings returns the warnings of a saved inventory.
func (s *Service) DiagnosticSourceWarnings(ctx context.Context, id, fingerprint string) ([]string, error) {
	return s.store.DiagnosticSourceWarnings(ctx, id, fingerprint)
}
