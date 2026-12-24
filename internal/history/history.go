// Package history knows what people have watched: from files of other services and
// from media servers.
//
// A history always belongs to the acting account. No method takes a user ID from
// outside except for linking accounts of a media server, which reveals nothing.
// Titles of a history never appear in logs, task errors or the audit log.
package history

import (
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/identify"
	"github.com/daknoblo/MediaManager/internal/importers"
	"github.com/daknoblo/MediaManager/internal/importers/netflix"
	"github.com/daknoblo/MediaManager/internal/importers/table"
	"github.com/daknoblo/MediaManager/internal/importers/trakt"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/source"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/tasks"
	"github.com/daknoblo/MediaManager/internal/titles"
)

// Task types of this package. All of them are private: they exist because of what
// single people do.
const (
	TaskMatch   = "history.match"
	TaskDigest  = "history.digest"
	TaskServers = "history.servers"
)

const (
	lane            = "history"
	serversInterval = 3 * time.Hour
	// maxNames bounds how much one file can make the application look up.
	maxNames = 10_000
	pageSize = 40
	// reviewSize is how many groups of names one page of the review shows.
	reviewSize = 20
	// recent is how long after the last episode a series still counts as being
	// watched.
	recent = 180 * 24 * time.Hour
)

var (
	// ErrInvalid reports input no form of the interface produces.
	ErrInvalid = errors.New("invalid input")
	// ErrNothingNew reports a file that contains only known lines.
	ErrNothingNew = errors.New("the file contains nothing new")
	// ErrNotConfigured reports a missing TMDB key.
	ErrNotConfigured = titles.ErrNotConfigured
	// ErrBusy reports that a person has to wait before asking TMDB again.
	ErrBusy = titles.ErrBusy
	// ErrServer reports a media server that does not answer.
	ErrServer = errors.New("the media server does not answer")
)

// Service keeps the histories.
type Service struct {
	cfg       *config.Manager
	store     *store.Store
	titles    *titles.Service
	library   *library.Service
	queue     *tasks.Queue
	log       *slog.Logger
	importers []importers.Importer
	now       func() time.Time
	catalog   func(settings config.Settings, language string) catalog
	server    source.Factory
	changed   func(ctx context.Context, userID int64)
	reading   chan struct{} // bounds files read at the same time
}

type payload struct {
	User int64 `json:"user"`
}

// New builds the service and registers its tasks. changed is called after the
// history of somebody has changed.
func New(cfg *config.Manager, st *store.Store, model *titles.Service, lib *library.Service, queue *tasks.Queue, log *slog.Logger, changed func(ctx context.Context, userID int64)) *Service {
	if log == nil {
		log = slog.Default()
	}
	s := &Service{cfg: cfg, store: st, titles: model, library: lib, queue: queue, log: log, now: time.Now, changed: changed,
		importers: []importers.Importer{netflix.Importer{}, trakt.Importer{}}, server: source.New, reading: make(chan struct{}, 2),
		catalog: func(settings config.Settings, language string) catalog { return titles.ClientFor(settings, language) }}
	handle := func(typ string, run func(context.Context, int64) error) {
		queue.Handle(typ, tasks.Handler{Lane: lane, Private: true, MaxAttempts: 8, Run: func(ctx context.Context, t domain.Task) error {
			var p payload
			if err := json.Unmarshal(t.Payload, &p); err != nil {
				return tasks.Permanent(err)
			}
			err := run(ctx, p.User)
			if errors.Is(err, ErrNotConfigured) {
				return tasks.Permanent(err)
			}
			return err
		}})
	}
	handle(TaskMatch, s.match)
	handle(TaskDigest, s.digest)
	handle(TaskServers, s.readServers)
	queue.Workers(lane, 2)
	queue.Plan(TaskServers, tasks.Timetable{Type: TaskServers, Every: func() time.Duration {
		if len(s.servers()) == 0 {
			return 0
		}
		return serversInterval
	}})
	return s
}

// Configured reports whether titles can be looked up at all.
func (s *Service) Configured() bool { return s.cfg.Get().TMDB.APIKey != "" }

func task(typ string, userID int64) tasks.Request {
	return tasks.Request{Type: typ, Key: typ + ":" + strconv.FormatInt(userID, 10), Payload: payload{userID}}
}

func (s *Service) enqueue(ctx context.Context, typ string, userID int64) error {
	_, err := s.queue.Enqueue(ctx, task(typ, userID))
	return err
}

// Upload is the outcome of reading a file.
type Upload struct {
	Added int
	Known int
}

// Import reads a file and starts looking up its titles. The file itself is not
// kept. Nothing counts as watched until Apply.
func (s *Service) Import(ctx context.Context, actor domain.Actor, data []byte, o importers.Options) (Upload, error) {
	if !actor.Member() {
		return Upload{}, domain.ErrForbidden
	}
	if !s.Configured() {
		return Upload{}, ErrNotConfigured
	}
	select {
	case s.reading <- struct{}{}:
		defer func() { <-s.reading }()
	case <-ctx.Done():
		return Upload{}, ctx.Err()
	}
	from, result, err := s.read(data, o)
	if err != nil {
		return Upload{}, err
	}
	names, rows := arrange(from, result.Records)
	if len(names) > maxNames {
		return Upload{}, importers.ErrTooLarge
	}
	saved, err := s.store.AddImport(ctx, actor.UserID, store.Import{Source: from, Language: result.Language, Skipped: result.Skipped, Invalid: result.Invalid}, names, rows)
	if err != nil {
		return Upload{}, err
	}
	if saved.ID == 0 {
		return Upload{Known: saved.Known}, ErrNothingNew
	}
	return Upload{Added: saved.Added, Known: saved.Known}, s.enqueue(ctx, TaskMatch, actor.UserID)
}

// read finds out what a file is and reads it. A table nobody knows leads to a question about
// its columns.
func (s *Service) read(data []byte, o importers.Options) (from string, result importers.Result, err error) {
	if o.Columns != nil {
		if !slices.Contains(table.Sources, o.From) {
			return "", result, ErrInvalid
		}
		result, err = table.Parse(data, o.Columns, o, s.now())
		return o.From, result, err
	}
	if importer := importers.Find(s.importers, data); importer != nil {
		result, err = importer.Parse(data, o)
		return importer.Source(), result, err
	}
	if len(data) > importers.MaxBytes {
		return "", result, importers.ErrTooLarge
	}
	if ask := table.Ask(data); ask != nil {
		return "", result, ask
	}
	return "", result, importers.ErrFormat
}

// arrange groups records by the name they carry. Lines get a key that stays the
// same in every later file: name, day and how often it occurs on that day.
func arrange(from string, records []importers.Record) ([]store.ImportTitle, []store.ImportRow) {
	var names []store.ImportTitle
	known := map[string]bool{}
	times := map[string]int{}
	rows := make([]store.ImportRow, 0, len(records))
	for _, r := range records {
		t := store.ImportTitle{Name: r.Title, Key: "title " + identify.Identity(r.Title)}
		if r.Series != "" {
			t = store.ImportTitle{Name: r.Series, Key: "series " + identify.Identity(r.Series), Cluster: identify.Identity(r.Series), Series: true}
		} else {
			first, _, _ := strings.Cut(r.Title, ":")
			t.Cluster = identify.Identity(first)
		}
		if r.TMDBID > 0 {
			// Two titles can have the same name, but not the same number.
			t.Key = r.Kind + " tmdb " + strconv.FormatInt(r.TMDBID, 10)
			t.Kind, t.TMDBID, t.Title, t.Year = r.Kind, r.TMDBID, t.Name, r.Year
		}
		if !known[t.Key] {
			known[t.Key] = true
			names = append(names, t)
		}
		day := identify.Identity(r.Title) + "\x00" + r.Date
		if r.TMDBID > 0 {
			day = t.Key + "\x00" + day
		}
		times[day]++
		sum := sha256.Sum256([]byte(from + "\x00" + day + "\x00" + strconv.Itoa(times[day])))
		rows = append(rows, store.ImportRow{Key: t.Key, Dedupe: hex.EncodeToString(sum[:16]), Title: r.Title, Date: r.Date, Season: r.Season, Episode: r.Episode, Number: r.Number})
	}
	return names, rows
}

// languages of imported titles and what TMDB calls them.
var languages = map[string]string{"de": "de-DE", "en": "en-US", "es": "es-ES", "fr": "fr-FR", "it": "it-IT", "nl": "nl-NL", "pl": "pl-PL",
	"pt": "pt-BR", "sv": "sv-SE", "da": "da-DK", "nb": "nb-NO", "fi": "fi-FI"}

// catalogs returns TMDB in the language of the file, of the settings and in
// English, where most titles are complete.
func (s *Service) catalogs(settings config.Settings, language string) []catalog {
	var out []catalog
	var used []string
	for _, l := range []string{languages[language], settings.TMDB.Language, "en-US"} {
		if l != "" && !slices.Contains(used, l) {
			used = append(used, l)
			out = append(out, s.catalog(settings, l))
		}
	}
	return out
}

// match looks up the names of one person until none is left.
func (s *Service) match(ctx context.Context, userID int64) error {
	settings := s.cfg.Get()
	if settings.TMDB.APIKey == "" {
		return ErrNotConfigured
	}
	imports, err := s.store.Imports(ctx, userID, 1)
	if err != nil || len(imports) == 0 {
		return err
	}
	m := newMatcher(s.catalogs(settings, imports[0].Language))
	for {
		open, err := s.store.UnmatchedTitles(ctx, userID)
		if err != nil {
			return err
		}
		if len(open) == 0 {
			break
		}
		// One cluster after the other: the list can change while TMDB is asked.
		var cluster []name
		for _, t := range open {
			if t.Cluster != open[0].Cluster {
				break
			}
			rows, err := s.store.ImportRows(ctx, userID, t.ID)
			if err != nil {
				return err
			}
			cluster = append(cluster, name{t, rows})
		}
		matches, err := m.cluster(ctx, cluster)
		if err != nil {
			return lookupError(ctx, err)
		}
		for id, match := range matches {
			if err := s.store.SaveMatch(ctx, userID, id, match); err != nil {
				return err
			}
		}
	}
	// Titles the file named by number get their names before anybody sees them. Otherwise those
	// that have one already would tell what is stored here.
	nameless, err := s.store.NamelessTitles(ctx, userID)
	if err != nil {
		return err
	}
	var failed error
	loaded := false
	for _, t := range nameless {
		switch err := s.titles.Load(ctx, t.Kind, t.TMDBID); {
		case err == nil, errors.Is(err, titles.ErrNotFound):
			loaded = true
		case ctx.Err() != nil, errors.Is(err, titles.ErrRateLimited):
			return lookupError(ctx, err)
		default:
			failed = lookupError(ctx, err)
		}
	}
	if failed != nil && !loaded {
		return failed // TMDB does not answer; a single number it cannot explain is no reason to wait
	}
	if err := s.store.FinishMatching(ctx, userID); err != nil {
		return err
	}
	if imports[0].State == domain.ImportDone {
		return s.enqueue(ctx, TaskDigest, userID) // decisions after the import
	}
	return nil
}

// lookupError keeps the reason of a failed request without what was asked.
func lookupError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, titles.ErrRateLimited) {
		return titles.ErrRateLimited
	}
	return errors.New("titles could not be looked up")
}

// Overview is the state of the own history.
type Overview struct {
	Import   *store.Import // the open one
	Last     *store.Import
	Counts   store.MatchCounts
	Open     int // names still to be looked up
	Groups   int // of names waiting for a decision
	Titles   int
	Servers  []Server
	Statuses bool // the history updates the own list
	Jellyfin bool // media servers may add to it
}

// Server is a media server the own account is linked with.
type Server struct {
	Name     string
	Account  string
	SyncedAt time.Time
}

// Overview returns the state of the own history and resumes work that got stuck.
func (s *Service) Overview(ctx context.Context, actor domain.Actor) (Overview, error) {
	var o Overview
	if !actor.Member() {
		return o, domain.ErrForbidden
	}
	imports, err := s.store.Imports(ctx, actor.UserID, 2)
	if err != nil {
		return o, err
	}
	for i := range imports {
		if imports[i].State == domain.ImportDone {
			if o.Last == nil {
				o.Last = &imports[i]
			}
		} else {
			o.Import = &imports[i]
		}
	}
	if o.Counts, err = s.store.CountMatches(ctx, actor.UserID); err != nil {
		return o, err
	}
	o.Open = o.Counts.Titles[domain.MatchNew]
	if o.Import != nil && o.Import.State == domain.ImportMatching && s.Configured() {
		// A reset or a long outage can have removed the task.
		open, err := s.store.OpenTasks(ctx, TaskMatch)
		if err != nil {
			return o, err
		}
		key := task(TaskMatch, actor.UserID).Key
		if !slices.ContainsFunc(open, func(t domain.Task) bool { return t.Key == key }) {
			if err := s.enqueue(ctx, TaskMatch, actor.UserID); err != nil {
				return o, err
			}
		}
	}
	if _, o.Groups, err = s.store.ReviewClusters(ctx, actor.UserID, 1, 0); err != nil {
		return o, err
	}
	if _, o.Titles, err = s.store.HistoryPage(ctx, actor.UserID, "", "", 1, 0); err != nil {
		return o, err
	}
	if o.Statuses, err = s.on(ctx, actor.UserID, store.SettingStatuses); err != nil {
		return o, err
	}
	if o.Jellyfin, err = s.on(ctx, actor.UserID, store.SettingJellyfin); err != nil {
		return o, err
	}
	links, err := s.store.ServerLinks(ctx, actor.UserID)
	if err != nil {
		return o, err
	}
	for _, l := range links {
		if src, ok := s.servers()[l.SourceID]; ok {
			o.Servers = append(o.Servers, Server{Name: src.Name, Account: l.Name, SyncedAt: l.SyncedAt})
		}
	}
	return o, nil
}

func (s *Service) on(ctx context.Context, userID int64, key string) (bool, error) {
	value, err := s.store.UserSetting(ctx, userID, key)
	return value != store.Off, err
}

// Page is a part of a list.
type Page[T any] struct {
	Items  []T
	Number int
	Pages  int
	Total  int
	Query  string
	Kind   string
}

func pageOf[T any](number, size, total int) Page[T] {
	pages := max(1, (total+size-1)/size)
	return Page[T]{Number: max(1, min(number, pages)), Pages: pages, Total: total}
}

// paged loads one page; load returns the items and how many there are in all.
func paged[T any](number, size int, load func(limit, offset int) ([]T, int, error)) (Page[T], error) {
	number = max(1, min(number, 100_000))
	items, total, err := load(size, (number-1)*size)
	if err != nil {
		return Page[T]{}, err
	}
	p := pageOf[T](number, size, total)
	if p.Number != number {
		if items, _, err = load(size, (p.Number-1)*size); err != nil {
			return p, err
		}
	}
	p.Items = items
	return p, nil
}

const maxQuery = 200

// Watched returns a page of the own history.
func (s *Service) Watched(ctx context.Context, actor domain.Actor, kind, query string, page int) (Page[store.Seen], error) {
	if !actor.Member() {
		return Page[store.Seen]{}, domain.ErrForbidden
	}
	if kind != media.MediaMovie && kind != media.MediaSeries {
		kind = ""
	}
	query = strings.TrimSpace(query)
	if len(query) > maxQuery {
		return Page[store.Seen]{}, ErrInvalid
	}
	p, err := paged(page, pageSize, func(limit, offset int) ([]store.Seen, int, error) {
		return s.store.HistoryPage(ctx, actor.UserID, kind, query, limit, offset)
	})
	p.Kind, p.Query = kind, query
	return p, err
}

// Matches returns a page of what imported names were found to stand for, the
// least certain first.
func (s *Service) Matches(ctx context.Context, actor domain.Actor, query string, page int) (Page[store.ImportTitle], error) {
	if !actor.Member() {
		return Page[store.ImportTitle]{}, domain.ErrForbidden
	}
	query = strings.TrimSpace(query)
	if len(query) > maxQuery {
		return Page[store.ImportTitle]{}, ErrInvalid
	}
	p, err := paged(page, pageSize, func(limit, offset int) ([]store.ImportTitle, int, error) {
		return s.store.MatchedTitles(ctx, actor.UserID, query, limit, offset)
	})
	p.Query = query
	return p, err
}

// Group is a set of names that probably belong together.
type Group struct {
	Names      []store.ImportTitle
	Lines      int
	First      string
	Last       string
	Candidates []store.Candidate
}

// Likely returns the candidate worth preselecting.
func (g Group) Likely() (store.Candidate, bool) {
	if len(g.Candidates) > 0 && g.Candidates[0].Score >= likely {
		return g.Candidates[0], true
	}
	return store.Candidate{}, false
}

// Review returns a page of names the person has to decide about. With split set,
// every name forms a group of its own.
func (s *Service) Review(ctx context.Context, actor domain.Actor, page int, split bool) (Page[Group], error) {
	if !actor.Member() {
		return Page[Group]{}, domain.ErrForbidden
	}
	names, err := paged(page, reviewSize, func(limit, offset int) ([]store.ImportTitle, int, error) {
		return s.store.ReviewClusters(ctx, actor.UserID, limit, offset)
	})
	if err != nil {
		return Page[Group]{}, err
	}
	out := pageOf[Group](names.Number, reviewSize, names.Total)
	for _, n := range names.Items {
		last := len(out.Items) - 1
		if last >= 0 && !split && out.Items[last].Names[0].Cluster == n.Cluster {
			out.Items[last].Names = append(out.Items[last].Names, n)
			continue
		}
		out.Items = append(out.Items, Group{Names: []store.ImportTitle{n}})
	}
	for i := range out.Items {
		out.Items[i].complete()
	}
	return out, nil
}

// complete sums up the names of a group. A movie can only be one of them, so
// several names share the candidates that are series.
func (g *Group) complete() {
	votes := map[string]int{}
	index := map[string]store.Candidate{}
	for _, n := range g.Names {
		g.Lines += n.Lines
		if g.First == "" || n.First < g.First {
			g.First = n.First
		}
		g.Last = max(g.Last, n.Last)
		for _, c := range n.Candidates {
			if len(g.Names) > 1 && c.Kind != media.MediaSeries {
				continue
			}
			key := media.Key(c.Kind, c.TMDBID)
			votes[key]++
			if c.Score > index[key].Score {
				index[key] = c
			}
		}
	}
	for _, c := range index {
		g.Candidates = append(g.Candidates, c)
	}
	slices.SortFunc(g.Candidates, func(a, b store.Candidate) int {
		x, y := votes[media.Key(a.Kind, a.TMDBID)], votes[media.Key(b.Kind, b.TMDBID)]
		if x != y {
			return y - x
		}
		if a.Score != b.Score {
			if a.Score > b.Score {
				return -1
			}
			return 1
		}
		return int(a.TMDBID - b.TMDBID)
	})
	g.Candidates = g.Candidates[:min(len(g.Candidates), maxCandidates)]
}

// Search looks up titles for one name of the own review.
func (s *Service) Search(ctx context.Context, actor domain.Actor, id int64, query string) (store.ImportTitle, []store.Candidate, error) {
	if !actor.Member() {
		return store.ImportTitle{}, nil, domain.ErrForbidden
	}
	n, err := s.store.ImportTitle(ctx, actor.UserID, id)
	if err != nil {
		return store.ImportTitle{}, nil, err
	}
	if n == nil {
		return store.ImportTitle{}, nil, domain.ErrNotFound
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return *n, n.Candidates, nil
	}
	if len(query) > maxQuery {
		return *n, nil, ErrInvalid
	}
	if !s.Configured() {
		return *n, nil, ErrNotConfigured
	}
	asking, done, err := s.titles.Personal(ctx, actor.UserID, 2)
	if err != nil {
		return *n, nil, err
	}
	defer done()
	settings := s.cfg.Get()
	c := s.catalog(settings, settings.TMDB.Language)
	var out []store.Candidate
	for _, k := range []struct{ kind, search string }{{media.MediaSeries, media.Series}, {media.MediaMovie, media.Movie}} {
		results, err := c.SearchTitles(asking, k.search, query)
		if err != nil {
			return *n, nil, errors.Join(ErrBusy, lookupError(ctx, err))
		}
		for _, r := range results[:min(len(results), 10)] {
			out = append(out, option{kind: k.kind, found: r}.candidate())
		}
	}
	return *n, out, nil
}

// Decision says what some names stand for. Without a title they are ignored.
type Decision struct {
	Names  []int64
	Kind   string
	TMDBID int64
}

// Decide records decisions of the acting person and applies them to all lines.
func (s *Service) Decide(ctx context.Context, actor domain.Actor, decisions []Decision) (int, error) {
	if !actor.Member() {
		return 0, domain.ErrForbidden
	}
	changed, episodes := 0, false
	// Rebuilding the events of a name is work, so each name counts once.
	decided := map[int64]bool{}
	for _, d := range decisions {
		if len(d.Names) == 0 || (d.TMDBID != 0 && (d.TMDBID < 0 || (d.Kind != media.MediaMovie && d.Kind != media.MediaSeries))) {
			return changed, ErrInvalid
		}
		d.Names = slices.DeleteFunc(slices.Clone(d.Names), func(id int64) bool {
			known := decided[id]
			decided[id] = true
			return known
		})
		if len(d.Names) == 0 {
			continue
		}
		if len(decided) > maxNames {
			return changed, ErrInvalid
		}
		var title *media.Title
		if d.TMDBID > 0 {
			var err error
			if title, err = s.chosen(ctx, actor, d); err != nil {
				return changed, err
			}
			episodes = episodes || d.Kind == media.MediaSeries
		}
		n, err := s.store.DecideTitles(ctx, actor.UserID, d.Names, title)
		if err != nil {
			return changed, err
		}
		changed += n
	}
	if changed == 0 {
		return 0, nil
	}
	if episodes {
		return changed, s.enqueue(ctx, TaskMatch, actor.UserID)
	}
	return changed, s.enqueue(ctx, TaskDigest, actor.UserID)
}

// chosen returns the title of a decision: one of the candidates, or one TMDB
// confirms.
func (s *Service) chosen(ctx context.Context, actor domain.Actor, d Decision) (*media.Title, error) {
	for _, id := range d.Names[:min(len(d.Names), 50)] {
		n, err := s.store.ImportTitle(ctx, actor.UserID, id)
		if err != nil {
			return nil, err
		}
		if n == nil {
			continue
		}
		for _, c := range n.Candidates {
			if c.Kind == d.Kind && c.TMDBID == d.TMDBID {
				return &media.Title{Kind: c.Kind, TMDBID: c.TMDBID, Name: c.Name, Year: c.Year, Poster: c.Poster}, nil
			}
		}
	}
	if !s.Configured() {
		return nil, ErrNotConfigured
	}
	asking, done, err := s.titles.Personal(ctx, actor.UserID, 1)
	if err != nil {
		return nil, err
	}
	defer done()
	if _, err := s.library.Confirm(asking, d.Kind, d.TMDBID); err != nil {
		if errors.Is(err, titles.ErrNotFound) {
			return nil, domain.ErrNotFound
		}
		return nil, errors.Join(ErrBusy, lookupError(ctx, err))
	}
	return &media.Title{Kind: d.Kind, TMDBID: d.TMDBID}, nil
}

// Apply accepts the open import: from now on its lines count as watched.
func (s *Service) Apply(ctx context.Context, actor domain.Actor, statuses bool) error {
	if !actor.Member() {
		return domain.ErrForbidden
	}
	follow, err := s.queue.Task(task(TaskDigest, actor.UserID))
	if err != nil {
		return err
	}
	if err := s.setStatuses(ctx, actor, statuses); err != nil {
		return err
	}
	if err := s.store.ApplyImport(ctx, actor.UserID, follow); err != nil {
		return err
	}
	s.queue.Wake()
	return nil
}

// Discard removes the open import.
func (s *Service) Discard(ctx context.Context, actor domain.Actor) error {
	if !actor.Member() {
		return domain.ErrForbidden
	}
	return s.store.DiscardImport(ctx, actor.UserID)
}

func (s *Service) setStatuses(ctx context.Context, actor domain.Actor, on bool) error {
	value := store.Off
	if on {
		value = ""
	}
	return s.store.SetUserSetting(ctx, actor.UserID, store.SettingStatuses, value)
}

// Configure changes whether the history updates the own list and whether media
// servers may add to the history.
func (s *Service) Configure(ctx context.Context, actor domain.Actor, statuses, jellyfin bool) error {
	if !actor.Member() {
		return domain.ErrForbidden
	}
	if err := s.setStatuses(ctx, actor, statuses); err != nil {
		return err
	}
	if !statuses {
		if err := s.store.ClearDerived(ctx, actor.UserID); err != nil {
			return err
		}
	}
	value := store.Off
	if jellyfin {
		value = ""
	}
	if err := s.store.SetUserSetting(ctx, actor.UserID, store.SettingJellyfin, value); err != nil {
		return err
	}
	if jellyfin {
		if err := s.enqueue(ctx, TaskServers, actor.UserID); err != nil {
			return err
		}
	}
	return s.enqueue(ctx, TaskDigest, actor.UserID)
}

// Delete removes the own history and everything derived from it.
func (s *Service) Delete(ctx context.Context, actor domain.Actor) error {
	if !actor.Member() {
		return domain.ErrForbidden
	}
	return s.store.DeleteHistory(ctx, actor.UserID)
}

// digest completes what is known about watched titles and derives the statuses of
// the own list from it.
func (s *Service) digest(ctx context.Context, userID int64) error {
	missing, err := s.store.IncompleteTitles(ctx, userID)
	if err != nil {
		return err
	}
	var failed error
	for _, t := range missing {
		err := s.titles.Load(ctx, t.Kind, t.TMDBID)
		switch {
		case err == nil, errors.Is(err, titles.ErrNotFound):
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, ErrNotConfigured):
			failed = nil
		default:
			failed = lookupError(ctx, err)
		}
		if errors.Is(err, titles.ErrRateLimited) || errors.Is(err, ErrNotConfigured) {
			break
		}
	}
	on, err := s.on(ctx, userID, store.SettingStatuses)
	if err != nil {
		return err
	}
	if on {
		if err := s.derive(ctx, userID); err != nil {
			return err
		}
	}
	if failed != nil {
		return failed // the rest is loaded by the next attempt
	}
	if s.changed != nil {
		s.changed(ctx, userID)
	}
	return nil
}

func (s *Service) derive(ctx context.Context, userID int64) error {
	progress, err := s.store.WatchProgress(ctx, userID)
	if err != nil {
		return err
	}
	statuses, replace := map[int64]domain.WatchStatus{}, map[int64]bool{}
	today := s.now()
	for _, p := range progress {
		if p.Removed != "" && p.Last <= p.Removed {
			continue
		}
		status := conclude(p, today)
		if status == "" {
			continue
		}
		if p.Manual {
			// What the person decided stands, unless they have watched on since.
			newer := p.Last > p.Changed.Local().Format(time.DateOnly) || (p.Last == p.Changed.Local().Format(time.DateOnly) && p.Status == domain.StatusPlanned)
			onwards := (p.Status == domain.StatusPlanned || p.Status == domain.StatusWatching) && status != domain.StatusPlanned && status != p.Status
			if !newer || !onwards {
				continue
			}
			replace[p.TitleID] = true
		}
		statuses[p.TitleID] = status
	}
	return s.store.SaveDerived(ctx, userID, statuses, replace)
}

// conclude derives a status from what was watched. Series somebody left long ago
// get none: nobody knows whether they will be continued.
func conclude(p store.Progress, today time.Time) domain.WatchStatus {
	if p.Kind == media.MediaMovie {
		return domain.StatusWatched
	}
	// Titles of some episodes stay unknown, and double episodes count once.
	if p.Released > 0 && p.Units*10 >= p.Released*9 {
		return domain.StatusWatched
	}
	if last, err := time.Parse(time.DateOnly, p.Last); err == nil && today.Sub(last) < recent {
		return domain.StatusWatching
	}
	return ""
}

// Export writes the own history as CSV.
func (s *Service) Export(ctx context.Context, actor domain.Actor, w io.Writer) error {
	if !actor.Member() {
		return domain.ErrForbidden
	}
	events, err := s.store.WatchEvents(ctx, actor.UserID, "", 0)
	if err != nil {
		return err
	}
	out := csv.NewWriter(w)
	if err := out.Write([]string{"Date", "Type", "Title", "Season", "Episode", "Source", "TMDB"}); err != nil {
		return err
	}
	number := func(n int, known bool) string {
		if !known || n == 0 {
			return ""
		}
		return strconv.Itoa(n)
	}
	for _, e := range events {
		from := e.Source
		if strings.HasPrefix(from, "server:") {
			from = media.Jellyfin
		}
		if err := out.Write([]string{e.Date, e.Kind, harmless(e.Name), number(e.Season, true), number(e.Number, e.Known), from, fmt.Sprintf("%s/%d", e.Kind, e.TMDBID)}); err != nil {
			return err
		}
	}
	out.Flush()
	return out.Error()
}

// harmless keeps spreadsheets from running a title as a formula.
func harmless(text string) string {
	if text != "" && strings.ContainsRune("=+-@\t\r\n", rune(text[0])) {
		return "'" + text
	}
	return text
}
