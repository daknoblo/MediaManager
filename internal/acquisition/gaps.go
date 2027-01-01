package acquisition

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/releases"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/wishes"
)

// The regular search for gaps works like the survey and shares its run: a few movies and
// seasons at a time, one question for each, and people come first. What it finds waits for
// somebody to choose. It never loads anything.
const (
	gapFirst = 24 * time.Hour      // after the release, before nobody offers it
	gapFresh = 14 * 24 * time.Hour // it is looked for every day
	gapKept  = 20                  // releases for one part
	gapOlder = 4                   // every so many questions is for an older gap
)

// gapPauses are the times between two searches for something that is out for longer.
var gapPauses = []time.Duration{7 * surveyDay, 14 * surveyDay, 30 * surveyDay, 60 * surveyDay}

func keyOfGap(g library.OpenGap) surveyKey { return surveyKey{g.Kind, g.TMDBID, g.Season} }

// gapTurn is what to ask for next about a gap.
type gapTurn struct {
	gap      library.OpenGap
	scope    domain.Scope
	episodes []int // the answer is about
	fresh    bool
	first    bool // it was never looked for
	ahead    int  // see store.GapSearch
	rounds   int  // in which every part had its turn
	settled  bool // somebody has to choose already, or it is being loaded
	asked    time.Time
	due      time.Time
}

// decided says for which episodes nothing has to be looked for, and since when: somebody has
// to choose already, or it is being loaded. 0 stands for a movie or the whole season.
type decided map[int]time.Time

func (d decided) add(episode int, at time.Time) {
	if at.After(d[episode]) {
		d[episode] = at
	}
}

// turnOf says when it is looked for a gap again and how. What has just come out is looked for
// every day, everything else less and less often.
func turnOf(g library.OpenGap, v store.GapSearch, done decided, now time.Time) gapTurn {
	out := gapTurn{gap: g, first: v.AskedAt.IsZero(), asked: v.AskedAt}
	parts := g.Episodes
	if g.Kind == media.MediaMovie {
		parts = []int{0}
	}
	var early, open, fresh []int
	var soonest, settled time.Time
	for _, n := range parts {
		release, dated := g.Released(n)
		look := release.Add(gapFirst)
		at, ok := done[n]
		if all, whole := done[0]; !ok && whole && (!dated || !look.After(all)) {
			at, ok = all, true
		}
		switch {
		case ok:
			settled = later(settled, at)
		case dated && look.After(now):
			if early = append(early, n); soonest.IsZero() || look.Before(soonest) {
				soonest = look
			}
		default:
			if open = append(open, n); dated && now.Sub(release) < gapFresh {
				fresh = append(fresh, n)
			}
		}
	}
	out.fresh = len(fresh) > 0
	waits := len(open) == 0
	switch {
	case !waits:
	case len(early) > 0:
		open, out.due = early, soonest
	default:
		// Somebody has to choose. After some time it is looked whether it is still offered.
		open, out.settled, out.due = parts, true, settled.Add(gapUsable)
	}
	out.episodes = open
	round := 1 // questions until every part had its turn
	if g.Kind == media.MediaSeries {
		out.scope.Season = g.Season
		one := 0
		if one, round = episodeOf(g, open, fresh, v.Asks); one > 0 {
			out.scope.Episode, out.episodes = one, []int{one}
		}
	}
	out.rounds = v.Asks / round
	if !waits && !out.first {
		switch {
		case out.fresh || v.Open() || (g.Season == 0 && g.Kind == media.MediaSeries && v.Tries < round):
			out.due = v.AskedAt.Add(surveyDay)
		default:
			// The pauses only get longer once every part had its turn.
			out.due = v.DoneAt.Add(gapPauses[min((max(v.Tries, 1)-1)/round, len(gapPauses)-1)])
		}
	}
	if !out.first {
		out.due = later(out.due, v.AskedAt.Add(surveyDay)) // so that every question of a day counts
	}
	return out
}

// episodeOf says which episode to ask for, or 0 for the whole season, and how many questions
// it takes until every part had its turn. What has just come out is asked for alone.
func episodeOf(g library.OpenGap, open, fresh []int, asks int) (episode, round int) {
	most := mostOf(len(open), g.Total)
	switch {
	case g.Season > 0 && len(open) > 1 && most && len(fresh) == 0:
		return 0, 1
	case g.Season > 0 && len(open) == 1:
		return open[0], 1
	}
	list := open
	if len(fresh) > 0 {
		list = fresh
	}
	if g.Season == 0 {
		return list[asks%len(list)], len(list) // nobody offers all specials together
	}
	// Indexers without IDs only find episodes by their number, all others find them with the
	// season. A single new episode comes first, everything else begins with the season.
	order := append([]int{0}, list...)
	switch {
	case len(fresh) == 0:
	case most:
		// The whole season may be offered any day, which is better than its episodes.
		order = order[:0]
		for _, n := range list {
			order = append(order, 0, n)
		}
	default:
		order = append(slices.Clone(list), 0)
	}
	return order[asks%len(order)], len(order)
}

// mostOf reports whether so much of a season is missing that a release of all of it is better
// than single episodes.
func mostOf(missing, total int) bool { return missing > 1 && 2*missing >= total }

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// weighedHit is a release with its judgement.
type weighedHit struct {
	store.Hit
	releases.Verdict
}

// gapPlan says what to ask for next, how much a day still allows and when it goes on.
type gapPlan struct {
	next    []gapTurn
	today   int
	asked   int // gaps that were looked for at least once
	last    time.Time
	at      time.Time // of the next question, zero if there is none
	pause   string
	waiting int // somebody has to choose, or it is being loaded
}

// planGaps puts new episodes and what is on the shared collection first and then goes through
// the older gaps, the one it is longest ago for first. Now and then an older one gets its turn
// however much is new.
func planGaps(gaps []library.OpenGap, known []store.GapSearch, done map[surveyKey]decided, perDay int, now time.Time) gapPlan {
	var out gapPlan
	by := map[surveyKey]store.GapSearch{}
	var oldest time.Time // of the questions that count for today
	ahead := 0           // questions since the last one for an older gap
	for _, v := range known {
		by[surveyKey{v.Kind, v.TMDBID, v.Season}] = v
		if v.AskedAt.IsZero() {
			continue
		}
		if now.Sub(v.AskedAt) < surveyDay {
			if out.today++; oldest.IsZero() || v.AskedAt.Before(oldest) {
				oldest = v.AskedAt
			}
		}
		if !v.AskedAt.Before(out.last) {
			out.last, ahead = v.AskedAt, v.Ahead
		}
		if v.Open() && now.Sub(v.AskedAt) < countedLost {
			out.pause = PauseLost
		}
	}
	var front, back []gapTurn
	var soonest time.Time
	for _, g := range gaps {
		t := turnOf(g, by[keyOfGap(g)], done[keyOfGap(g)], now)
		if !t.first {
			out.asked++
		}
		if t.settled {
			out.waiting++
		}
		if t.due.After(now) {
			if soonest.IsZero() || t.due.Before(soonest) {
				soonest = t.due
			}
			continue
		}
		if t.fresh || g.Tracked {
			front = append(front, t)
		} else {
			back = append(back, t)
		}
	}
	for _, list := range [][]gapTurn{front, back} {
		slices.SortStableFunc(list, func(a, b gapTurn) int {
			if c := a.asked.Compare(b.asked); c != 0 {
				return c
			}
			return b.newest().Compare(a.newest())
		})
	}
	for len(front)+len(back) > 0 {
		from := &front
		if ahead++; len(front) == 0 || (len(back) > 0 && ahead >= gapOlder) {
			from, ahead = &back, 0
		}
		t := (*from)[0]
		t.ahead = ahead
		out.next, *from = append(out.next, t), (*from)[1:]
	}
	if out.today >= perDay && out.pause == "" {
		out.pause = PauseDone
	}
	switch {
	case len(out.next) == 0:
		out.at = soonest
	case out.today >= perDay:
		out.at = oldest.Add(surveyDay)
	case out.pause == PauseLost:
		out.at = out.last.Add(countedLost)
	default:
		out.at = later(now, out.last.Add(surveyDay/time.Duration(perDay)))
	}
	n := min(allowance(perDay, out.today, out.last, now), len(out.next))
	if out.pause != "" {
		n = 0
	}
	out.next = out.next[:n]
	return out
}

func (t gapTurn) newest() time.Time {
	var out time.Time
	for _, n := range t.episodes {
		if at, ok := t.gap.Released(n); ok {
			out = later(out, at)
		}
	}
	return out
}

// withWishes reports whether the search for an approved wish takes care of a gap: it has asked
// lately, or somebody has to choose, or it is being loaded. A wish alone says nothing, because
// its search ends once a part was found, and only goes through some wishes in a day.
func (s *Service) withWishes(ctx context.Context, g library.OpenGap, wished []wishes.Wish) (bool, error) {
	i := slices.IndexFunc(wished, func(w wishes.Wish) bool {
		return w.Title.Kind == g.Kind && w.Title.TMDBID == g.TMDBID && library.Wishes(g.Kind, w.Season, g.Season)
	})
	if i < 0 {
		return false, nil
	}
	list, err := s.store.SearchesOf(ctx, g.Kind, g.TMDBID)
	if err != nil {
		return false, err
	}
	if slices.ContainsFunc(list, func(q store.Search) bool {
		return q.Origin != domain.OriginGap && !q.Concealed && q.Purpose == domain.PurposeMissing && q.State != domain.SearchCancelled &&
			(q.Scope.All() || q.Scope == domain.Scope{Season: g.Season}) && (q.State.Open() || s.now().Sub(q.CreatedAt) < 2*surveyDay)
	}) {
		return true, nil
	}
	one := wished[i].Wish
	one.Season = g.Season
	part, err := s.stages(ctx, []wishes.Stored{one})
	if err != nil {
		return false, err
	}
	switch at := part[one.ID]; at.Code {
	case StageSearching, StageLoading, StageProcessing:
		return true, nil
	case StageFound:
		q, err := s.store.Search(ctx, at.Search)
		return err == nil && s.usable(q), err
	}
	return false, nil
}

// openGaps returns what has to be looked for and what does not, because somebody has to choose
// already, it is on its way or an approved wish takes care of it.
func (s *Service) openGaps(ctx context.Context) (gaps []library.OpenGap, done map[surveyKey]decided, unsure int, err error) {
	all, err := s.library.OpenGaps(ctx)
	if err != nil {
		return nil, nil, 0, err
	}
	wished, err := s.wishes.Approved(ctx)
	if err != nil {
		return nil, nil, 0, err
	}
	for _, g := range all {
		if with, err := s.withWishes(ctx, g, wished); err != nil {
			return nil, nil, 0, err
		} else if with {
			continue
		}
		if g.Unconfirmed {
			unsure++ // the next comparison tells whether it is missing at all
			continue
		}
		gaps = append(gaps, g)
	}
	done = map[surveyKey]decided{}
	note := func(t media.Title, scope domain.Scope, at time.Time) {
		mark := func(season int) {
			k := surveyKey{t.Kind, t.TMDBID, season}
			if done[k] == nil {
				done[k] = decided{}
			}
			done[k].add(scope.Episode, at)
		}
		if t.Kind == media.MediaSeries && scope.All() {
			for _, g := range gaps {
				if g.Kind == t.Kind && g.TMDBID == t.TMDBID {
					mark(g.Season)
				}
			}
			return
		}
		mark(scope.Season)
	}
	searches, err := s.store.FoundForGaps(ctx)
	if err != nil {
		return nil, nil, 0, err
	}
	for _, q := range searches {
		if s.usable(q) && q.Found > 0 {
			note(q.Title, q.Scope, q.FinishedAt)
		}
	}
	downloads, err := s.store.Downloads(ctx, trailDownloads)
	if err != nil {
		return nil, nil, 0, err
	}
	for _, d := range downloads {
		// What was started for hidden files must not show, not even by what is not looked for.
		if !d.Concealed && (d.State.Active() || (d.State == domain.DownloadDone && s.now().Sub(d.FinishedAt) < 3*surveyDay)) {
			note(d.Title, d.Scope, s.now())
		}
	}
	return gaps, done, unsure, nil
}

// searchGaps looks for the gaps whose turn it is. Whatever stops it is tried again with the
// next run.
func (s *Service) searchGaps(ctx context.Context) error {
	settings := s.cfg.Get().Downloads
	if !settings.Gaps.Enabled || !settings.Prowlarr.Ready() {
		return nil
	}
	if run, err := s.library.CurrentRun(ctx); err != nil || run == nil {
		return err // nobody knows what is missing
	}
	if err := s.dropArrived(ctx); err != nil {
		return err
	}
	gaps, done, _, err := s.openGaps(ctx)
	if err != nil {
		return err
	}
	known, err := s.store.GapSearches(ctx)
	if err != nil {
		return err
	}
	plan := planGaps(gaps, known, done, settings.Gaps.PerDay, s.now())
	s.setPause(&s.gapping, plan.pause)
	for _, t := range plan.next {
		if first, err := s.peopleFirst(ctx, &s.gapping); err != nil || first {
			return err
		}
		if !s.cfg.Get().Downloads.Gaps.Enabled {
			return nil
		}
		pause, err := s.searchGap(ctx, t)
		if err != nil || ctx.Err() != nil {
			return cmp.Or(ctx.Err(), err)
		}
		if pause != "" {
			s.setPause(&s.gapping, pause)
			return nil
		}
	}
	return nil
}

// dropArrived forgets what was found for something that is there by now or that nobody
// follows any more.
func (s *Service) dropArrived(ctx context.Context) error {
	list, err := s.store.FoundForGaps(ctx)
	if err != nil || len(list) == 0 {
		return err
	}
	missing, err := s.library.OpenGaps(ctx)
	if err != nil {
		return err
	}
	catalog, err := s.library.Catalog(ctx)
	if err != nil {
		return err
	}
	followed := map[string]bool{}
	for _, item := range catalog.Items {
		followed[item.Key()] = true
	}
	for _, g := range missing {
		followed[media.Key(g.Kind, g.TMDBID)] = true
	}
	var ids []int64
	for _, q := range list {
		if !followed[q.Title.Key()] {
			ids = append(ids, q.ID)
			continue
		}
		there, err := s.library.Presence(ctx, q.Title.Kind, q.Title.TMDBID)
		if err != nil {
			return err
		}
		t := q.Title
		if t.Kind == media.MediaSeries && q.Scope.Episode == 0 {
			if full, err := s.store.Title(ctx, t.Kind, t.TMDBID, store.UseNone); err != nil {
				return err
			} else if full != nil {
				t = *full
			}
		}
		if have, need := there.Part(t, q.Scope); need > 0 && have >= need {
			ids = append(ids, q.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	return s.store.DropGapSearches(ctx, ids)
}

// searchGap asks every indexer that allows it once. It returns why the others have to wait.
func (s *Service) searchGap(ctx context.Context, t gapTurn) (pause string, err error) {
	g := t.gap
	title := media.Title{Kind: g.Kind, TMDBID: g.TMDBID, Name: g.Title}
	if at, ok := g.Released(0); ok && g.Kind == media.MediaMovie {
		title.Year = at.Year()
	}
	byTerm, err := s.gapByTerm(ctx, t)
	if err != nil {
		return "", err
	}
	run, pause, err := s.askOnce(ctx, title, t.scope, byTerm, func() error { return s.store.GapAsked(ctx, g.Kind, g.TMDBID, g.Season, t.ahead, s.now()) })
	if err != nil || pause != "" {
		return pause, err
	}
	known, err := s.store.GapSearches(ctx)
	if err != nil {
		return "", err
	}
	v := store.GapSearch{Kind: g.Kind, TMDBID: g.TMDBID, Season: g.Season}
	for _, k := range known {
		if k.Kind == v.Kind && k.TMDBID == v.TMDBID && k.Season == v.Season {
			v = k
		}
	}
	found, err := s.choices(ctx, run, t, v.Dismissed)
	if err != nil {
		return "", err
	}
	v.DoneAt = s.now()
	switch {
	case len(found) > 0 || t.fresh:
		v.Tries = 0
	default:
		v.Tries++
	}
	if err := s.store.GapDone(ctx, v, t.episodes, t.scope.Episode == 0, found); err != nil {
		return "", err
	}
	return "", s.library.DropHidden(ctx) // it may have been hidden while indexers were asked
}

// gapByTerm reports whether it is the turn of the term somebody has chosen. What was found before
// is looked for again in the same way: otherwise nobody would know whether it is still offered.
func (s *Service) gapByTerm(ctx context.Context, t gapTurn) (bool, error) {
	list, err := s.store.SearchesOf(ctx, t.gap.Kind, t.gap.TMDBID)
	if err != nil {
		return false, err
	}
	for _, q := range list {
		// Only what the answer replaces counts, see store.GapDone.
		renewed := (q.Scope.Episode == 0 && t.scope.Episode == 0) || slices.Contains(t.episodes, q.Scope.Episode)
		if q.Origin != domain.OriginGap || q.Scope.Season != t.gap.Season || !renewed {
			continue
		}
		hits, err := s.store.Hits(ctx, q.ID)
		if err != nil {
			return false, err
		}
		if len(hits) > 0 {
			return !slices.ContainsFunc(hits, func(h store.Hit) bool { return !h.ByTerm }), nil
		}
	}
	return t.rounds%2 == 1, nil
}

// choices returns what somebody could choose from: a release of the whole season if much of it
// is missing, or else one for each episode. What was turned down is left out.
func (s *Service) choices(ctx context.Context, run *searchRun, t gapTurn, dismissed []string) ([]store.FoundGap, error) {
	profile, err := s.files.Profile(ctx, domain.SystemActor())
	if err != nil {
		return nil, err
	}
	fit := func(scope domain.Scope) *store.FoundGap {
		q := run.search
		q.Scope, q.Names, q.Report = scope, run.names, run.report
		q.Asked = run.texts
		goal := s.goal(ctx, q, profile, nil)
		var fits []weighedHit
		for _, h := range run.hits {
			if v := judge(goal, h.Name, h.Size, h.ByID, h.ByTerm); v.Fits && !slices.Contains(dismissed, store.ReleaseKey(h.Name)) {
				fits = append(fits, weighedHit{h, v})
			}
		}
		if len(fits) == 0 {
			return nil
		}
		slices.SortStableFunc(fits, func(a, b weighedHit) int { return goal.Rank(a.Verdict, b.Verdict, a.Size, b.Size) })
		out := &store.FoundGap{Search: q}
		for _, f := range fits[:min(len(fits), gapKept)] {
			out.Hits = append(out.Hits, f.Hit)
		}
		return out
	}
	if t.gap.Kind == media.MediaMovie || t.gap.Season == 0 || t.scope.Episode > 0 {
		if f := fit(t.scope); f != nil {
			return []store.FoundGap{*f}, nil
		}
		return nil, nil
	}
	pack := fit(domain.Scope{Season: t.gap.Season})
	if pack != nil && mostOf(len(t.episodes), t.gap.Total) {
		return []store.FoundGap{*pack}, nil
	}
	var out []store.FoundGap
	for _, n := range t.episodes {
		if f := fit(domain.Scope{Season: t.gap.Season, Episode: n}); f != nil {
			out = append(out, *f)
		}
	}
	if len(out) == 0 && pack != nil {
		out = append(out, *pack) // better than nothing
	}
	return out, nil
}

// GapState is how far the regular search is.
type GapState struct {
	// Detailed is set for people who deal with downloads or wishes. From everything else than
	// that it is on, others could work out which gaps somebody has wished for.
	Detailed   bool
	Enabled    bool
	Configured bool
	PerDay     int
	Today      int
	Total      int // movies and seasons that take part
	Asked      int // of them at least once
	Found      int // of them somebody has to choose for, or that are being loaded
	Unsure     int // left out, because the comparison is not certain
	Days       int // until each was looked for once
	Last       time.Time
	Next       time.Time
	Pause      string
}

// GapState returns how far the regular search for gaps is.
func (s *Service) GapState(ctx context.Context, actor domain.Actor) (GapState, error) {
	if !actor.Can(domain.LibraryView) {
		return GapState{}, domain.ErrForbidden
	}
	settings := s.cfg.Get().Downloads
	out := GapState{Enabled: settings.Gaps.Enabled, Configured: settings.Prowlarr.Ready(), PerDay: settings.Gaps.PerDay}
	if !out.Enabled || !out.Configured {
		return out, nil
	}
	gaps, done, unsure, err := s.openGaps(ctx)
	if err != nil {
		return out, err
	}
	known, err := s.store.GapSearches(ctx)
	if err != nil {
		return out, err
	}
	plan := planGaps(gaps, known, done, out.PerDay, s.now())
	out.Today, out.Total, out.Asked, out.Found, out.Unsure = plan.today, len(gaps), plan.asked, plan.waiting, unsure
	out.Last, out.Next = plan.last, plan.at
	out.Days = (out.Total - out.Asked + out.PerDay - 1) / out.PerDay
	if out.Detailed = actor.Can(domain.Download) || actor.Can(domain.WishApprove); !out.Detailed {
		return GapState{Enabled: true, Configured: true}, nil
	}
	s.surveyMu.Lock()
	out.Pause = s.gapping.told(actor)
	s.surveyMu.Unlock()
	if out.Pause == PauseDone {
		out.Pause = "" // the amount per day and the next question say as much
	}
	return out, nil
}

// SetGaps switches the regular search for gaps and says how much it may do in a day.
func (s *Service) SetGaps(_ context.Context, actor domain.Actor, v config.GapSettings) error {
	if !actor.Can(domain.Settings) {
		return domain.ErrForbidden
	}
	if v.PerDay < 1 || v.PerDay > config.MostGapSearches {
		return ErrInvalid
	}
	_, err := s.cfg.UpdateGlobals(func(c *config.Settings) error {
		c.Downloads.Gaps = v
		return nil
	})
	if err == nil {
		s.setPause(&s.gapping, "")
		s.queue.Wake()
	}
	return err
}

// DismissFound turns down what the regular search has found. The same releases are not shown
// again, others are.
func (s *Service) DismissFound(ctx context.Context, actor domain.Actor, id int64) error {
	q, err := s.searchFor(ctx, actor, id)
	if err != nil {
		return err
	}
	if q.Origin != domain.OriginGap {
		return ErrState
	}
	return s.store.DismissGap(ctx, id)
}
