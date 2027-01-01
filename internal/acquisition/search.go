package acquisition

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/connectors/prowlarr"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/releases"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/tasks"
	"github.com/daknoblo/MediaManager/internal/titles"
)

// searchFresh is how long a finished search is good enough for the same question.
const searchFresh = 10 * time.Minute

// SearchRequest says what somebody looks for.
type SearchRequest struct {
	Kind    string
	TMDBID  int64
	Scope   domain.Scope
	Purpose domain.Purpose // empty for what fits: missing, or better if it is there
	File    int64          // the file a better or smaller one is wanted for
	Term    string         // ask for this instead of the name
	Keep    bool           // and remember it for the title
	Again   bool           // ask the indexers even if somebody just did
}

// StartSearch looks for releases in the background and returns the search.
func (s *Service) StartSearch(ctx context.Context, actor domain.Actor, r SearchRequest) (int64, error) {
	if !actor.Can(domain.Download) {
		return 0, domain.ErrForbidden
	}
	if (r.Kind != media.MediaMovie && r.Kind != media.MediaSeries) || r.TMDBID == 0 || !r.Scope.Valid() || (r.Kind == media.MediaMovie && !r.Scope.All()) || (r.Purpose != "" && !r.Purpose.Valid()) {
		return 0, ErrInvalid
	}
	if _, ok := s.Configured(); !ok {
		return 0, ErrNotConfigured
	}
	var own *media.Title
	if media.Own(r.TMDBID) {
		// It only exists for those who may see one of its files. If it was connected with a title
		// of TMDB since, that one is looked for.
		var err error
		if own, err = s.files.OwnTitle(ctx, actor, r.TMDBID); err != nil {
			return 0, err
		}
		r.Kind, r.TMDBID = own.Kind, own.TMDBID
		if r.Kind == media.MediaMovie {
			r.Scope = domain.Scope{}
		}
	}
	// A search for a wish is for the person who made it, so it knows no more either.
	wished, err := s.wished(ctx, r.Kind, r.TMDBID, r.Scope)
	if err != nil {
		return 0, err
	}
	wished = wished && r.File == 0
	if wished && strings.TrimSpace(r.Term) != "" {
		// Everybody can see what was asked for a wish. What an administrator chooses for something
		// hidden is not for a wish.
		secret, err := s.secretly(ctx, actor, media.Title{Kind: r.Kind, TMDBID: r.TMDBID})
		if err != nil {
			return 0, err
		}
		wished = !secret
	}
	view := actor
	if wished {
		view = domain.AnyoneActor()
	}
	have, err := s.present(ctx, view, r.Kind, r.TMDBID, r.Scope, r.File)
	if err != nil {
		return 0, err
	}
	switch {
	case r.File != 0 && len(have) == 0:
		return 0, domain.ErrNotFound
	case r.Purpose == "" && len(have) > 0:
		r.Purpose = domain.PurposeBetter
	case r.Purpose == "" || len(have) == 0:
		r.Purpose = domain.PurposeMissing
	}
	concealed, err := s.concealed(ctx, media.Key(r.Kind, r.TMDBID))
	if err != nil {
		return 0, err
	}
	if !concealed {
		concealed = slices.ContainsFunc(have, func(f *domain.File) bool { return f.AdminOnly })
	}
	if wished || !actor.Administrator() {
		concealed = false // nothing about it comes from what is hidden
	}
	title, err := s.confirmed(ctx, actor, r.Kind, r.TMDBID)
	if err != nil {
		return 0, err
	}
	if r.Term, err = s.chosenTerm(ctx, actor, title, r); err != nil {
		return 0, err
	}
	if !r.Again {
		if id, err := s.recent(ctx, actor, r, concealed); err != nil || id != 0 {
			return id, errors.Join(err, s.takeOver(ctx, id, actor))
		}
	}
	v := store.Search{Title: title, Scope: r.Scope, Purpose: r.Purpose, FileID: r.File, Term: r.Term, Origin: domain.OriginPerson, UserID: actor.UserID, Agent: actor.Agent(), Concealed: concealed}
	switch {
	case wished:
		v.Origin = domain.OriginWish
	case actor.Type == domain.ActorAgent:
		v.Origin = domain.OriginAgent
	}
	unseen, err := s.unseenSearches(ctx, actor, r.Kind, r.TMDBID)
	if err != nil {
		return 0, err
	}
	id, fresh, err := s.store.AddSearch(ctx, v, unseen, s.task(TaskSearch, TaskSearchHidden, concealed, 1, actor))
	if err == nil && !fresh {
		err = s.takeOver(ctx, id, actor)
	}
	s.queue.Wake()
	return id, err
}

func (s *Service) unseenSearches(ctx context.Context, actor domain.Actor, kind string, id int64) ([]int64, error) {
	see, err := s.sight(ctx, actor)
	if err != nil {
		return nil, err
	}
	list, err := s.store.SearchesOf(ctx, kind, id)
	var out []int64
	for _, q := range list {
		if q.State.Open() && !see.search(q) {
			out = append(out, q.ID)
		}
	}
	return out, err
}

// takeOver turns a waiting background search into one somebody asked for, which may
// use the reserve and does not have to wait.
func (s *Service) takeOver(ctx context.Context, id int64, actor domain.Actor) error {
	taken, err := s.store.TakeOverSearch(ctx, id, actor.UserID)
	if err != nil || !taken {
		return err
	}
	for _, typ := range []string{TaskSearch, TaskSearchHidden} {
		if err := s.queue.Hurry(ctx, key(typ, id)); err != nil {
			return err
		}
	}
	return nil
}

// confirmed returns a title that exists.
func (s *Service) confirmed(ctx context.Context, actor domain.Actor, kind string, id int64) (media.Title, error) {
	if media.Own(id) {
		t, err := s.files.OwnTitle(ctx, actor, id)
		if err != nil {
			return media.Title{}, err
		}
		return *t, nil
	}
	ctx, done, err := s.titles.Personal(ctx, actor.UserID, 1)
	if err != nil {
		return media.Title{}, err
	}
	defer done()
	t, err := s.titles.Details(ctx, kind, id)
	if err == nil && t != nil {
		return *t, nil
	}
	stored, lookupErr := s.titles.Lookup(ctx, kind, id)
	if lookupErr == nil && stored != nil && stored.Name != "" {
		return *stored, nil
	}
	return media.Title{}, err
}

// recent finds a search that answers the same question and is hardly older than a
// new one.
func (s *Service) recent(ctx context.Context, actor domain.Actor, r SearchRequest, concealed bool) (int64, error) {
	list, err := s.store.SearchesOf(ctx, r.Kind, r.TMDBID)
	if err != nil {
		return 0, err
	}
	see, err := s.sight(ctx, actor)
	if err != nil {
		return 0, err
	}
	for _, v := range list {
		// What was found for a gap is only the part that fits, and what was looked for before the
		// title was connected with one of TMDB was looked for by another name.
		if v.Origin != domain.OriginGap && !v.Unsure && v.Scope == r.Scope && v.Purpose == r.Purpose && v.FileID == r.File && v.Term == r.Term && v.Concealed == concealed && see.search(v) &&
			(v.State.Open() || (v.State == domain.SearchDone && v.Problem == "" && s.now().Sub(v.FinishedAt) < searchFresh)) {
			return v.ID, nil
		}
	}
	return 0, nil
}

// CancelSearch stops a search that is still going on.
func (s *Service) CancelSearch(ctx context.Context, actor domain.Actor, id int64) error {
	v, err := s.searchFor(ctx, actor, id)
	if err != nil {
		return err
	}
	if !v.State.Open() {
		return ErrState
	}
	if err := s.store.SetSearch(ctx, id, domain.SearchCancelled, ""); err != nil {
		return err
	}
	for _, typ := range []string{TaskSearch, TaskSearchHidden} {
		if _, err := s.queue.Cancel(ctx, key(typ, id)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) searchTask(ctx context.Context, t domain.Task) error {
	id, err := taskID(t)
	if err != nil {
		return err
	}
	v, err := s.store.Search(ctx, id)
	if errors.Is(err, domain.ErrNotFound) || (err == nil && !v.State.Open()) {
		return nil
	}
	if err != nil {
		return err
	}
	// Whoever waits for something that is down does not wait in vain: the search goes
	// on by itself.
	wait := func(problem string) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := s.store.SetSearch(ctx, id, domain.SearchWaiting, problem); err != nil {
			return err
		}
		return tasks.Later(errors.New(problem), backoff(problem, int(s.now().Sub(v.CreatedAt)/time.Minute)+1))
	}
	settings := s.cfg.Get()
	if !settings.Downloads.Prowlarr.Ready() {
		return wait(domain.ProblemSetup)
	}
	if err := s.store.SetSearch(ctx, id, domain.SearchRunning, ""); err != nil {
		return err
	}
	title, names, err := s.searchTitle(ctx, settings, v)
	if err != nil {
		return wait(domain.ProblemMetadata)
	}
	ixs, err := s.budgets(ctx, 20*time.Second)
	if err != nil {
		return wait(problemOf(err))
	}
	secret := v.Concealed
	if secret {
		// The title may not be hidden any more, only one of its files.
		if secret, err = s.concealed(ctx, v.Title.Key()); err != nil {
			return err
		}
	}
	run := searchRun{s: s, p: s.indexers(settings.Downloads.Prowlarr), search: v, title: title, names: names, term: v.Term, byName: v.Term != "", background: v.UserID == 0, reserve: settings.Downloads.ReservePercent, all: ixs}
	if run.term == "" {
		if run.term, err = s.remembered(ctx, secret, v.Title); err != nil {
			return err
		}
		if run.term != "" && run.background {
			usual := run
			usual.term = ""
			run.most = len(usual.questions())
			asked, err := s.askedLast(ctx, v, withNumberOf(run.term, title, names, v.Scope))
			if err != nil {
				return err
			}
			if asked {
				run.term = ""
			}
		}
	}
	if err := run.do(ctx); err != nil {
		return wait(problemOf(err))
	}
	if run.asked == 0 && run.background && slices.ContainsFunc(run.report, func(r store.SearchStep) bool {
		return r.Skipped == domain.ProblemReserve || r.Skipped == domain.ProblemQuota
	}) {
		if err := s.store.SetSearch(ctx, id, domain.SearchWaiting, domain.ProblemReserve); err != nil {
			return err
		}
		return tasks.Later(errors.New(domain.ProblemReserve), time.Hour)
	}
	return s.store.FinishSearch(ctx, id, run.problem(ctx), names, run.texts, run.report, run.hits)
}

// askedLast reports whether the search before this one has asked for a text. What nobody has
// started asks for the term of a title and for its names in turn, so that the term costs nothing
// more and the names are not forgotten.
func (s *Service) askedLast(ctx context.Context, v store.Search, text string) (bool, error) {
	list, err := s.store.SearchesOf(ctx, v.Title.Kind, v.Title.TMDBID)
	if err != nil {
		return false, err
	}
	var last store.Search
	for _, q := range list {
		if q.ID > last.ID && q.ID < v.ID && q.Scope == v.Scope && q.Origin == v.Origin && len(q.Asked) > 0 {
			last = q
		}
	}
	return slices.Contains(last.Asked, text), nil
}

// searchTitle returns the title with its IDs and the names releases can have.
func (s *Service) searchTitle(ctx context.Context, settings config.Settings, v store.Search) (media.Title, []string, error) {
	t := v.Title
	if media.Own(t.TMDBID) {
		return t, []string{t.Name}, nil
	}
	missing := t.IMDbID == "" && (t.Kind == media.MediaMovie || t.TVDBID == 0)
	if (missing || s.titles.NeedsRequest(&t)) && settings.TMDB.APIKey != "" {
		if err := s.titles.Load(ctx, t.Kind, t.TMDBID); err != nil && t.Name == "" {
			return t, nil, err
		}
		stored, err := s.store.Title(ctx, t.Kind, t.TMDBID, store.UseNone)
		if err != nil {
			return t, nil, err
		}
		if stored != nil {
			t = *stored
		}
		// Titles stored by earlier versions lack the number most indexers know a series by.
		if t.Kind == media.MediaSeries && t.TVDBID == 0 {
			if fresh, err := s.titles.Fetch(ctx, t.Kind, t.TMDBID); err == nil && fresh != nil {
				t = *fresh
			}
		}
	}
	if t.Name == "" {
		return t, nil, titles.ErrNotFound
	}
	names := []string{t.Name}
	add := func(name string) {
		if name != "" && !slices.ContainsFunc(names, func(n string) bool { return naming.Same(n, name) }) {
			names = append(names, name)
		}
	}
	add(t.OriginalName)
	if settings.TMDB.APIKey != "" && t.OriginalLanguage != "en" && !strings.HasPrefix(settings.TMDB.Language, "en") {
		if name, err := s.english(ctx, settings, t.Kind, t.TMDBID); err == nil {
			add(name)
		}
	}
	return t, names, nil
}

// englishName asks TMDB for the name most releases use.
func englishName(ctx context.Context, settings config.Settings, kind string, id int64) (string, error) {
	c := titles.ClientFor(settings, "en-US")
	if kind == media.MediaSeries {
		tv, err := c.TV(ctx, id)
		return tv.Name, err
	}
	m, err := c.Movie(ctx, id)
	return m.Title, err
}

// searchRun is one round of questions to the indexers.
type searchRun struct {
	s          *Service
	p          Indexers
	search     store.Search
	title      media.Title
	names      []string
	term       string // chosen by somebody, comes before the names
	byName     bool   // nobody is asked by ID
	most       int    // questions by name, 0 for two
	background bool
	reserve    int
	once       bool // one question for each indexer, even if there is no answer to it
	all        []IndexerState

	steps  map[int64]*store.SearchStep
	asked  int
	report []store.SearchStep
	hits   []store.Hit
	texts  []string       // that were asked for
	seen   map[string]int // where a release is in hits
	// answered are the indexers that were asked with success.
	answered map[int64]bool
}

// do asks by ID first and by name only where that gave nothing. Every request counts,
// so nothing is asked twice.
func (r *searchRun) do(ctx context.Context) error {
	r.seen = map[string]int{}
	steps := map[int64]*store.SearchStep{}
	r.steps, r.answered = steps, map[int64]bool{}
	var byID, byName []*IndexerState
	now := r.s.now()
	for i := range r.all {
		ix := &r.all[i]
		if !ix.Enabled || !ix.Search {
			continue
		}
		step := &store.SearchStep{Indexer: ix.Name}
		steps[ix.ID] = step
		if step.Skipped = skip(*ix, r.background, r.reserve, now); step.Skipped != "" {
			continue
		}
		if !r.byName && r.knows(ix) {
			byID = append(byID, ix)
		} else {
			byName = append(byName, ix)
		}
	}
	defer func() {
		for _, ix := range r.all {
			if step := steps[ix.ID]; step != nil {
				r.report = append(r.report, *step)
			}
		}
	}()
	series := r.title.Kind == media.MediaSeries
	if len(byID) > 0 {
		q := prowlarr.Query{Series: series, IMDbID: r.title.IMDbID, TMDBID: r.title.TMDBID, TVDBID: r.title.TVDBID, Season: -1}
		if series && !r.search.Scope.All() {
			q.Season, q.Episode = r.search.Scope.Season, r.search.Scope.Episode
		}
		if !series {
			q.TVDBID = 0
		}
		found, err := r.ask(ctx, q, false, byID)
		if err != nil {
			return err
		}
		for _, ix := range byID {
			if steps[ix.ID].Skipped != "" {
				continue
			}
			steps[ix.ID].ByID, steps[ix.ID].Found = true, found[ix.ID]
			if found[ix.ID] == 0 && !r.once {
				byName = append(byName, ix)
			}
		}
	}
	served := map[int64]bool{} // that had something by name
	for i, q := range r.questions() {
		if r.once && i > 0 {
			break
		}
		var open []*IndexerState
		for _, ix := range byName {
			if !served[ix.ID] && steps[ix.ID].Skipped == "" {
				open = append(open, ix)
			}
		}
		if len(open) == 0 {
			break
		}
		before := len(r.hits)
		found, err := r.ask(ctx, prowlarr.Query{Series: series, Text: q.text, Season: -1}, q.chosen, open)
		r.texts = append(r.texts, q.text)
		if err != nil {
			return err
		}
		// A term can bring up anything. That is no reason not to ask for the real name.
		for _, h := range r.hits[before:] {
			served[h.IndexerID] = served[h.IndexerID] || r.goal().Answers(h.Name)
		}
		for _, ix := range open {
			if found[ix.ID] > 0 {
				served[ix.ID] = served[ix.ID] || !q.chosen
				steps[ix.ID].ByID = false
				steps[ix.ID].Found += found[ix.ID]
			}
		}
	}
	return nil
}

func (r *searchRun) goal() releases.Goal {
	return releases.Goal{Series: r.title.Kind == media.MediaSeries, Scope: r.search.Scope, Names: r.names, Year: r.title.Year}
}

func (r *searchRun) knows(ix *IndexerState) bool {
	ids := ix.MovieIDs
	if r.title.Kind == media.MediaSeries {
		ids = ix.SeriesIDs
	}
	return (r.title.IMDbID != "" && slices.Contains(ids, "imdbid")) || (r.title.TMDBID > 0 && slices.Contains(ids, "tmdbid")) || (r.title.TVDBID > 0 && slices.Contains(ids, "tvdbid"))
}

// ask puts one question to those of the indexers that still allow it. The others are noted
// as skipped, unless they have answered something before.
func (r *searchRun) ask(ctx context.Context, q prowlarr.Query, chosen bool, ixs []*IndexerState) (map[int64]int, error) {
	if r.once && r.asked > 0 {
		// The first question can have taken minutes, and others use the same limits.
		if _, err := r.s.budgets(ctx, 0); err != nil {
			return nil, err
		}
	}
	allowed, settle := r.s.budget.claim(ixs, r.background, r.reserve, r.s.now)
	hosts := map[int64]bool{}
	for _, ix := range allowed {
		q.Indexers = append(q.Indexers, ix.ID)
		hosts[ix.ID] = true
	}
	for _, ix := range ixs {
		if step := r.steps[ix.ID]; !hosts[ix.ID] && !r.answered[ix.ID] {
			step.Skipped = skip(*ix, r.background, r.reserve, r.s.now())
		}
	}
	if len(allowed) == 0 {
		return nil, nil
	}
	list, err := r.p.Search(ctx, q)
	settle(err == nil)
	if err != nil {
		return nil, err
	}
	r.asked += len(allowed)
	for id := range hosts {
		r.answered[id] = true
	}
	found := map[int64]int{}
	for _, v := range list {
		if v.Link == "" || !hosts[v.IndexerID] || len(v.Title) > 500 {
			continue
		}
		h := store.Hit{Identity: identity(v), Name: v.Title, IndexerID: v.IndexerID, Indexer: v.Indexer, Size: v.Size, Grabs: v.Grabs, Published: v.Published, Link: v.Link, ByID: q.Text == "", ByTerm: chosen || media.Own(r.title.TMDBID)}
		if at, ok := r.seen[h.Identity]; ok {
			r.hits[at].ByTerm = r.hits[at].ByTerm && h.ByTerm // it also comes up by its real name
			continue
		}
		found[v.IndexerID]++
		r.seen[h.Identity] = len(r.hits)
		r.hits = append(r.hits, h)
	}
	return found, nil
}

func identity(v prowlarr.Release) string {
	guid := v.GUID
	if guid == "" {
		guid = v.Title + "|" + fmt.Sprint(v.Size)
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%d|%s", v.IndexerID, guid))
	return hex.EncodeToString(sum[:])
}

var (
	german  = strings.NewReplacer("ä", "ae", "ö", "oe", "ü", "ue", "Ä", "Ae", "Ö", "Oe", "Ü", "Ue", "ß", "ss", "&", " ", "'", "", "’", "")
	noWords = regexp.MustCompile(`[^\pL\pN]+`)
)

// question is something to ask for by name.
type question struct {
	text   string
	chosen bool // by somebody, and nobody would ask for it otherwise
}

// questions returns what to ask for by name, at most two. A term somebody has chosen just now is
// the only one; one that is remembered comes first.
func (r *searchRun) questions() []question {
	var out []question
	add := func(text string, chosen bool) {
		if len(out) < cmp.Or(r.most, 2) && !slices.ContainsFunc(out, func(q question) bool { return strings.EqualFold(q.text, text) }) {
			out = append(out, question{text, chosen})
		}
	}
	usual := func(text string) bool {
		return slices.ContainsFunc(r.names, func(n string) bool { return strings.EqualFold(withYear(plainTerm(n), r.title), plainTerm(text)) })
	}
	if r.term != "" {
		add(withNumberOf(r.term, r.title, r.names, r.search.Scope), !usual(r.term))
		if r.search.Term != "" {
			return out
		}
	}
	for _, name := range r.names {
		if text := plainTerm(name); text != "" {
			add(withNumber(withYear(text, r.title), r.title.Kind, r.search.Scope), false)
		}
	}
	return out
}

// withNumberOf adds season and episode to a term, unless somebody has written them already.
func withNumberOf(term string, t media.Title, names []string, scope domain.Scope) string {
	if hasNumber(term, append([]string{t.Name, t.OriginalName}, names...)...) {
		return term
	}
	return withNumber(term, t.Kind, scope)
}

// problem explains an empty result: Prowlarr returns the same for "nothing there" and
// "something went wrong".
func (r *searchRun) problem(ctx context.Context) string {
	if len(r.hits) > 0 {
		return ""
	}
	if r.asked == 0 {
		for _, step := range r.report {
			if step.Skipped != "" && step.Skipped != domain.ProblemNoIndexer {
				return step.Skipped
			}
		}
		return domain.ProblemNoIndexer
	}
	blocks, err := r.p.Blocks(ctx)
	if err != nil {
		return domain.ProblemUnsure
	}
	for _, ix := range r.all {
		if ix.Enabled && ix.Search && blocks[ix.ID].After(r.s.now()) {
			return domain.ProblemUnsure
		}
	}
	return ""
}
