package acquisition

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/quality"
	"github.com/daknoblo/MediaManager/internal/releases"
	"github.com/daknoblo/MediaManager/internal/store"
)

// TaskSurvey looks for smaller and better releases of what is there, a few titles at a
// time. It only makes a list: nothing it finds can be loaded without a search of its own.
const TaskSurvey = "releases.survey"

const (
	surveyLane    = "survey"
	surveyEvery   = 15 * time.Minute
	surveyDay     = 24 * time.Hour
	surveyAgain   = 30 * surveyDay // the same title is not asked for more often
	surveyReserve = 10             // percent of each limit it never touches, whatever is set
	surveyKept    = 5              // releases remembered for each purpose
)

// Reasons why it is not looked for anything at the moment, besides those of searches.
const (
	PauseSearches = "searches" // somebody waits for a search, which comes first
	PauseLost     = "lost"     // an answer got lost, Prowlarr may still count the question
	PauseDone     = "done"     // enough for a day
)

// surveying is what the survey knows without the database.
type surveying struct {
	paused  pausing
	changes int // of what was found
	built   struct {
		files   uint64
		changes int
		profile quality.Profile
		at      time.Time
		list    []Improvement
	}
}

type surveyKey struct {
	kind   string
	id     int64
	season int
}

func keyOf(u inventory.Unit) surveyKey         { return surveyKey{u.Kind, u.TMDBID, u.Season} }
func keyOfSurveyed(v store.Surveyed) surveyKey { return surveyKey{v.Kind, v.TMDBID, v.Season} }

// surveyPlan says what to ask for next and how much a day still allows.
type surveyPlan struct {
	next  []inventory.Unit
	today int
	pause string
	gone  []store.Surveyed
}

// planSurvey chooses the titles that were never asked for, the largest first, and then those
// it is longest ago for. What a day allows is spread over the day and counted from what was
// stored, so a restart gives nothing back.
func planSurvey(units []inventory.Unit, known []store.Surveyed, perDay int, now time.Time) surveyPlan {
	var out surveyPlan
	by, last := map[surveyKey]store.Surveyed{}, time.Time{}
	for _, v := range known {
		by[keyOfSurveyed(v)] = v
		if now.Sub(v.AskedAt) < surveyDay {
			out.today++
		}
		if v.AskedAt.After(last) {
			last = v.AskedAt
		}
		if v.Open() && now.Sub(v.AskedAt) < countedLost {
			out.pause = PauseLost
		}
	}
	there := map[surveyKey]bool{}
	for _, u := range units {
		there[keyOf(u)] = true
		if !u.Ready {
			continue
		}
		v, asked := by[keyOf(u)]
		if !asked || (now.Sub(v.AskedAt) >= surveyDay && now.Sub(v.DoneAt) >= surveyAgain) {
			out.next = append(out.next, u)
		}
	}
	for _, v := range known {
		if !there[keyOfSurveyed(v)] && now.Sub(v.AskedAt) > 2*surveyDay {
			out.gone = append(out.gone, v) // the days that count are over
		}
	}
	slices.SortStableFunc(out.next, func(a, b inventory.Unit) int {
		return cmp.Or(by[keyOf(a)].DoneAt.Compare(by[keyOf(b)].DoneAt), cmp.Compare(b.Size, a.Size))
	})
	if out.today >= perDay && out.pause == "" {
		out.pause = PauseDone
	}
	n := min(allowance(perDay, out.today, last, now), len(out.next))
	if out.pause != "" {
		n = 0
	}
	out.next = out.next[:n]
	return out
}

// allowance is how much of what a day allows may be asked for in one run. It is spread over
// the day, and what was missed is not made up for at once.
func allowance(perDay, today int, last, now time.Time) int {
	batch := perDay*int(surveyEvery/time.Minute)/int(surveyDay/time.Minute) + 1
	due := batch
	if !last.IsZero() {
		due = int((now.Sub(last) + time.Minute) / (surveyDay / time.Duration(perDay)))
	}
	return max(0, min(due, batch, perDay-today))
}

// pausing is why nothing is looked for at the moment.
type pausing struct {
	code   string
	secret bool // it is because of something only administrators may know about
}

func (s *Service) setPause(of *pausing, code string) {
	s.surveyMu.Lock()
	defer s.surveyMu.Unlock()
	*of = pausing{code: code}
}

// told says why nothing is looked for, as far as somebody may know.
func (p pausing) told(actor domain.Actor) string {
	if p.secret && !actor.Administrator() {
		return ""
	}
	return p.code
}

// peopleFirst reports whether somebody waits for a search, or something is looked for that
// was wished for. Whoever looks without being asked has to wait then.
func (s *Service) peopleFirst(ctx context.Context, of *pausing) (bool, error) {
	open, err := s.store.OpenSearches(ctx)
	if err != nil || len(open) == 0 {
		return false, err
	}
	anyone, err := s.sight(ctx, domain.AnyoneActor())
	if err != nil {
		return false, err
	}
	s.surveyMu.Lock()
	defer s.surveyMu.Unlock()
	*of = pausing{PauseSearches, !slices.ContainsFunc(open, anyone.search)}
	return true, nil
}

// survey looks for the titles whose turn it is. Whatever stops it is tried again with the
// next run.
func (s *Service) survey(ctx context.Context) error {
	settings := s.cfg.Get().Downloads
	if !settings.Survey.Enabled || !settings.Prowlarr.Ready() {
		return nil
	}
	units, err := s.files.Units(ctx)
	if err != nil {
		return err
	}
	known, err := s.store.Surveys(ctx)
	if err != nil {
		return err
	}
	plan := planSurvey(units, known, settings.Survey.PerDay, s.now())
	for _, v := range plan.gone {
		if err := s.store.DropSurvey(ctx, v.Kind, v.TMDBID, v.Season); err != nil {
			return err
		}
	}
	s.setPause(&s.surveying.paused, plan.pause)
	for _, u := range plan.next {
		if first, err := s.peopleFirst(ctx, &s.surveying.paused); err != nil || first {
			return err
		}
		if !s.cfg.Get().Downloads.Survey.Enabled {
			return nil
		}
		pause, err := s.surveyOne(ctx, u)
		if err != nil || ctx.Err() != nil {
			return cmp.Or(ctx.Err(), err)
		}
		if pause != "" {
			s.setPause(&s.surveying.paused, pause)
			return nil
		}
	}
	return nil
}

// unsettled reports whether a question from before a restart may not show in the numbers of
// Prowlarr yet. This process remembers its own ones.
func (s *Service) unsettled(ctx context.Context) (bool, error) {
	now := s.now()
	s.surveyMu.Lock()
	if s.begun.IsZero() {
		s.begun = now
	}
	begun := s.begun
	s.surveyMu.Unlock()
	if now.Sub(begun) > countedLost {
		return false, nil
	}
	surveys, err := s.store.Surveys(ctx)
	if err != nil {
		return false, err
	}
	gaps, err := s.store.GapSearches(ctx)
	if err != nil {
		return false, err
	}
	// A search somebody waited for was asked again after the restart.
	searches, err := s.store.Searches(ctx, 20)
	if err != nil {
		return false, err
	}
	if slices.ContainsFunc(searches, func(q store.Search) bool {
		return q.Origin != domain.OriginGap && q.CreatedAt.Before(begun) && !q.FinishedAt.IsZero() && now.Sub(q.FinishedAt) < countedLost
	}) {
		return true, nil
	}
	fresh := func(asked, done time.Time, open bool) bool {
		return asked.Before(begun) && ((open && now.Sub(asked) < countedLost) || (!open && now.Sub(done) < countedLate))
	}
	return slices.ContainsFunc(surveys, func(v store.Surveyed) bool { return fresh(v.AskedAt, v.DoneAt, v.Open()) }) ||
		slices.ContainsFunc(gaps, func(v store.GapSearch) bool { return fresh(v.AskedAt, v.DoneAt, v.Open()) }), nil
}

// askOnce puts one question to every indexer that allows it, without anybody having asked for
// it. With byTerm it is for the term of the title, if there is one, and not for its number or
// name. asked is called right before. It returns why nobody was asked or there is no answer.
func (s *Service) askOnce(ctx context.Context, t media.Title, scope domain.Scope, byTerm bool, asked func() error) (run *searchRun, pause string, err error) {
	settings := s.cfg.Get()
	stored, err := s.store.Title(ctx, t.Kind, t.TMDBID, store.UseNone)
	if err != nil {
		return nil, "", err
	}
	if stored != nil && stored.Name != "" {
		t = *stored
	}
	search := store.Search{Title: t, Scope: scope, Purpose: domain.PurposeMissing}
	title, names, err := s.searchTitle(ctx, settings, search)
	if err != nil {
		return nil, domain.ProblemMetadata, nil //nolint:nilerr // TMDB does not answer, the next run tries again
	}
	term, err := s.store.SearchTerm(ctx, t.Kind, t.TMDBID, false)
	if err != nil {
		return nil, "", err
	}
	if !byTerm {
		term = ""
	}
	search.Title = title // with the year, which may not have been stored before
	if wait, err := s.unsettled(ctx); err != nil || wait {
		return nil, PauseLost, err
	}
	reserve := max(surveyReserve, settings.Downloads.ReservePercent)
	// Nobody else may have used the last searches since the numbers were read.
	list, err := s.budgets(ctx, 0)
	if err != nil {
		return nil, problemOf(err), nil
	}
	first := ""
	if !slices.ContainsFunc(list, func(ix IndexerState) bool {
		why := skip(ix, true, reserve, s.now())
		first = cmp.Or(first, why)
		return why == ""
	}) {
		return nil, cmp.Or(first, domain.ProblemNoIndexer), nil
	}
	if err := asked(); err != nil {
		return nil, "", err
	}
	run = &searchRun{s: s, p: s.indexers(settings.Downloads.Prowlarr), search: search, title: title, names: names, term: term, byName: term != "", background: true, reserve: reserve, once: true, all: list}
	if err := run.do(ctx); err != nil {
		return nil, problemOf(err), nil
	}
	// Without an answer from all of them, nobody knows whether there is really nothing.
	return run, run.problem(ctx), nil
}

// surveyByTerm is the same for the scheduled check as gapByTerm for the regular search.
func (s *Service) surveyByTerm(ctx context.Context, u inventory.Unit) (bool, error) {
	list, err := s.store.Surveys(ctx)
	if err != nil {
		return false, err
	}
	for _, v := range list {
		if v.Kind != u.Kind || v.TMDBID != u.TMDBID || v.Season != u.Season {
			continue
		}
		hits := slices.DeleteFunc(slices.Clone(v.Hits), func(h store.SurveyHit) bool { return slices.Contains(v.Dismissed, h.Identity) })
		if len(hits) > 0 {
			return !slices.ContainsFunc(hits, func(h store.SurveyHit) bool { return !h.ByTerm }), nil
		}
		return v.Asks%2 == 1, nil
	}
	return false, nil
}

// surveyOne asks every indexer that allows it once. It returns why the others have to wait.
func (s *Service) surveyOne(ctx context.Context, u inventory.Unit) (pause string, err error) {
	scope := domain.Scope{Season: u.Season}
	byTerm, err := s.surveyByTerm(ctx, u)
	if err != nil {
		return "", err
	}
	run, pause, err := s.askOnce(ctx, media.Title{Kind: u.Kind, TMDBID: u.TMDBID}, scope, byTerm, func() error { return s.store.SurveyAsked(ctx, u.Kind, u.TMDBID, u.Season, s.now()) })
	if err != nil || pause != "" {
		return pause, err
	}
	search, names := run.search, run.names
	have, err := s.present(ctx, domain.AnyoneActor(), u.Kind, u.TMDBID, scope, 0)
	if err != nil {
		return "", err
	}
	profile, err := s.files.Profile(ctx, domain.SystemActor())
	if err != nil {
		return "", err
	}
	found := store.Surveyed{Kind: u.Kind, TMDBID: u.TMDBID, Season: u.Season, DoneAt: s.now(), Names: names}
	var hits []store.SurveyHit
	for _, h := range run.hits {
		hits = append(hits, store.SurveyHit{Identity: h.Identity, Name: h.Name, Indexer: h.Indexer, Size: h.Size, ByID: h.ByID, ByTerm: h.ByTerm, Published: h.Published})
	}
	for _, purpose := range []domain.Purpose{domain.PurposeSmaller, domain.PurposeBetter} {
		for _, o := range s.weigh(ctx, search, names, purpose, profile, have, hits) {
			if !slices.ContainsFunc(found.Hits, func(h store.SurveyHit) bool { return h.Identity == o.Identity }) {
				found.Hits = append(found.Hits, o.SurveyHit)
			}
		}
	}
	if err := s.store.SurveyDone(ctx, found); err != nil {
		return "", err
	}
	s.surveyMu.Lock()
	s.surveying.changes++
	s.surveyMu.Unlock()
	return "", nil
}

type weighed struct {
	store.SurveyHit
	releases.Verdict
}

// weigh returns the releases worth telling for one purpose, the most useful first.
func (s *Service) weigh(ctx context.Context, q store.Search, names []string, purpose domain.Purpose, p quality.Profile, have []*domain.File, hits []store.SurveyHit) []weighed {
	if len(have) == 0 {
		return nil
	}
	q.Names, q.Purpose = names, purpose
	goal := s.goal(ctx, q, p, have)
	var out []weighed
	for _, h := range hits {
		v := judge(goal, h.Name, h.Size, h.ByID, h.ByTerm)
		if !v.Fits || (purpose == domain.PurposeBetter && len(p.Improves(v.For, have)) == 0) {
			continue
		}
		out = append(out, weighed{h, v})
	}
	slices.SortStableFunc(out, func(a, b weighed) int { return goal.Rank(a.Verdict, b.Verdict, a.Size, b.Size) })
	return out[:min(len(out), surveyKept)]
}

// Improvement is a release that would be smaller or better than what is there, as far as
// its name says.
type Improvement struct {
	Title   media.Title
	Scope   domain.Scope
	Purpose domain.Purpose
	Release string // name, without a password
	Indexer string
	Size    int64
	Date    time.Time // it was published
	Reasons []quality.Note
	Hints   []quality.Note
	Saved   int64
	Others  int // further releases that fit
	Have    []*domain.File
	Now     int64 // size of what is there
	At      time.Time

	Active bool // something for it is being loaded already
}

// Improvements is what the survey has found so far, and how far it is.
type Improvements struct {
	Enabled    bool
	Configured bool
	PerDay     int
	Today      int
	Units      int // movies and seasons that take part
	Asked      int // of them at least once
	Last       time.Time
	Pause      string // why nothing is looked for at the moment
	List       []Improvement
	Smaller    int
	Better     int
	Saving     int64 // if all smaller ones were chosen
}

// Improvements lists what could be smaller or better. It only contains what everybody who
// views the library may see, also for administrators: nothing else is ever asked for.
func (s *Service) Improvements(ctx context.Context, actor domain.Actor) (Improvements, error) {
	if !actor.Can(domain.Download) || !actor.Can(domain.LibraryView) {
		return Improvements{}, domain.ErrForbidden
	}
	settings := s.cfg.Get().Downloads
	out := Improvements{Enabled: settings.Survey.Enabled, Configured: settings.Prowlarr.Ready(), PerDay: settings.Survey.PerDay}
	units, err := s.files.Units(ctx)
	if err != nil {
		return out, err
	}
	known, err := s.store.Surveys(ctx)
	if err != nil {
		return out, err
	}
	there := map[surveyKey]bool{}
	for _, u := range units {
		there[keyOf(u)] = true
	}
	out.Units = len(units)
	for _, v := range known {
		if s.now().Sub(v.AskedAt) < surveyDay {
			out.Today++
		}
		if v.AskedAt.After(out.Last) {
			out.Last = v.AskedAt
		}
		if there[keyOfSurveyed(v)] && !v.DoneAt.IsZero() {
			out.Asked++
		}
	}
	list, err := s.improvements(ctx, known, there)
	if err != nil {
		return out, err
	}
	active, err := s.store.ActiveDownloads(ctx)
	if err != nil {
		return out, err
	}
	see, err := s.sight(ctx, actor)
	if err != nil {
		return out, err
	}
	active = see.visible(active)
	for _, v := range list {
		v.Active = slices.ContainsFunc(active, func(d store.Download) bool { return d.Title.Key() == v.Title.Key() && overlaps(d.Scope, v.Scope) })
		if v.Purpose == domain.PurposeSmaller {
			out.Smaller++
			out.Saving += v.Saved
		} else {
			out.Better++
		}
		out.List = append(out.List, v)
	}
	s.surveyMu.Lock()
	// That somebody searches for what others must not hear about stays with administrators.
	out.Pause = s.surveying.paused.told(actor)
	s.surveyMu.Unlock()
	return out, nil
}

// Alternatives returns the files something smaller or better was found for.
func (s *Service) Alternatives(ctx context.Context, actor domain.Actor) (map[int64]bool, error) {
	list, err := s.Improvements(ctx, actor)
	out := map[int64]bool{}
	for _, v := range list.List {
		for _, f := range v.Have {
			out[f.ID] = true
		}
	}
	return out, err
}

// improvements judges what was found by what is there now: a file can have been replaced and
// the profile changed since. The result is kept until one of them is different.
func (s *Service) improvements(ctx context.Context, known []store.Surveyed, there map[surveyKey]bool) ([]Improvement, error) {
	profile, err := s.files.Profile(ctx, domain.SystemActor())
	if err != nil {
		return nil, err
	}
	files := s.store.FilesVersion()
	s.surveyMu.Lock()
	b, changes := s.surveying.built, s.surveying.changes
	s.surveyMu.Unlock()
	if !b.at.IsZero() && b.files == files && b.changes == changes && b.profile == profile && s.now().Sub(b.at) < 10*time.Minute {
		return b.list, nil
	}
	var out []Improvement
	for _, v := range known {
		if len(v.Hits) == 0 || !there[keyOfSurveyed(v)] {
			continue
		}
		hits := slices.DeleteFunc(slices.Clone(v.Hits), func(h store.SurveyHit) bool { return slices.Contains(v.Dismissed, h.Identity) })
		if len(hits) == 0 {
			continue
		}
		t, err := s.store.Title(ctx, v.Kind, v.TMDBID, store.UseNone)
		if err != nil {
			return nil, err
		}
		if t == nil {
			continue
		}
		q := store.Search{Title: *t, Scope: domain.Scope{Season: v.Season}}
		have, err := s.present(ctx, domain.AnyoneActor(), v.Kind, v.TMDBID, q.Scope, 0)
		if err != nil {
			return nil, err
		}
		for _, purpose := range []domain.Purpose{domain.PurposeSmaller, domain.PurposeBetter} {
			fit := s.weigh(ctx, q, v.Names, purpose, profile, have, hits)
			if len(fit) == 0 {
				continue
			}
			best := fit[0]
			i := Improvement{Title: *t, Scope: q.Scope, Purpose: purpose, Indexer: best.Indexer, Size: best.Size, Date: best.Published, Reasons: best.For, Hints: best.Hints,
				Saved: best.Saved, Others: len(fit) - 1, Have: have, At: v.DoneAt}
			i.Release, _ = releases.Password(best.Name)
			for _, h := range have {
				i.Now += h.Size
			}
			out = append(out, i)
		}
	}
	slices.SortStableFunc(out, func(a, b Improvement) int {
		return cmp.Or(cmp.Compare(b.Saved, a.Saved), cmp.Compare(strings.ToLower(a.Title.Name), strings.ToLower(b.Title.Name)), cmp.Compare(a.Scope.Season, b.Scope.Season))
	})
	s.surveyMu.Lock()
	n := &s.surveying.built
	n.files, n.changes, n.profile, n.at, n.list = files, changes, profile, s.now(), out
	s.surveyMu.Unlock()
	return out, nil
}

// Dismiss hides what was found for a movie or season until something else is found.
func (s *Service) Dismiss(ctx context.Context, actor domain.Actor, kind string, id int64, season int) error {
	if !actor.Can(domain.Download) || !actor.Can(domain.LibraryView) {
		return domain.ErrForbidden
	}
	units, err := s.files.Units(ctx)
	if err != nil {
		return err
	}
	known, err := s.store.Surveys(ctx)
	if err != nil {
		return err
	}
	at := surveyKey{kind, id, season}
	i := slices.IndexFunc(known, func(v store.Surveyed) bool { return keyOfSurveyed(v) == at })
	if i < 0 || !slices.ContainsFunc(units, func(u inventory.Unit) bool { return keyOf(u) == at }) {
		return domain.ErrNotFound
	}
	var identities []string
	for _, h := range known[i].Hits {
		identities = append(identities, h.Identity)
	}
	if err := s.store.DismissSurvey(ctx, kind, id, season, identities); err != nil {
		return err
	}
	s.surveyMu.Lock()
	s.surveying.changes++
	s.surveyMu.Unlock()
	return nil
}

// SetSurvey switches the survey and says how much it may do in a day.
func (s *Service) SetSurvey(_ context.Context, actor domain.Actor, v config.SurveySettings) error {
	if !actor.Can(domain.Settings) {
		return domain.ErrForbidden
	}
	if v.PerDay < 1 || v.PerDay > config.MostSurveys {
		return ErrInvalid
	}
	_, err := s.cfg.UpdateGlobals(func(c *config.Settings) error {
		c.Downloads.Survey = v
		return nil
	})
	if err == nil {
		s.setPause(&s.surveying.paused, "")
		s.queue.Wake()
	}
	return err
}
