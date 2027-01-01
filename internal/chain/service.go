package chain

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/sorting"
	"github.com/daknoblo/MediaManager/internal/titles"
	"github.com/daknoblo/MediaManager/internal/wishes"
)

// Service puts the chains together.
type Service struct {
	acquire *acquisition.Service
	sorting *sorting.Service
	files   *inventory.Service
	library *library.Service
	titles  *titles.Service
	wishes  *wishes.Service
	changes *fileops.Files
	now     func() time.Time
}

// Parts are the services this one asks.
type Parts struct {
	Acquisition *acquisition.Service
	Sorting     *sorting.Service
	Files       *inventory.Service
	Library     *library.Service
	Titles      *titles.Service
	Wishes      *wishes.Service
	Changes     *fileops.Files
	Now         func() time.Time // time.Now if empty
}

// New builds the service.
func New(p Parts) *Service {
	if p.Now == nil {
		p.Now = time.Now
	}
	return &Service{acquire: p.Acquisition, sorting: p.Sorting, files: p.Files, library: p.Library, titles: p.Titles, wishes: p.Wishes, changes: p.Changes, now: p.Now}
}

// wish is a wish without the person who made it.
type wish struct {
	title media.Title
	scope domain.Scope
	state domain.WishState
	at    time.Time
}

// facts is everything one person may know.
type facts struct {
	actor  domain.Actor // who asks
	view   domain.Actor // whose view of the library counts
	plain  bool
	trail  acquisition.Trail
	tracks sorting.Tracks
	wishes []wish
	now    time.Time
}

func (s *Service) facts(ctx context.Context, actor domain.Actor, kind string, id int64) (facts, error) {
	f := facts{actor: actor, view: actor, now: s.now()}
	if !actor.Can(domain.LibraryView) {
		// Whoever wishes for something learns how far it is, but nothing from what is hidden.
		f.view, f.plain = domain.AnyoneActor(), true
	}
	about := func(t media.Title) bool { return kind == "" || (t.Kind == kind && t.TMDBID == id) }
	if actor.Can(domain.WishApprove) {
		for _, state := range []domain.WishState{domain.WishOpen, domain.WishApproved} {
			list, err := s.wishes.Requests(ctx, actor, state)
			if err != nil {
				return f, err
			}
			for _, r := range list {
				if w := r.First(); about(w.Title) {
					f.wishes = append(f.wishes, wish{w.Title, domain.Scope{Season: w.Season}, w.State, cmpTime(w.DecidedAt, w.CreatedAt)})
				}
			}
		}
	}
	// A program only learns about the wishes of its owner if it was allowed to.
	if actor.Type != domain.ActorAgent || actor.Can(domain.Wish) {
		mine, err := s.wishes.Mine(ctx, actor)
		if err != nil {
			return f, err
		}
		for _, w := range mine {
			if about(w.Title) && (w.State == domain.WishOpen || w.State == domain.WishApproved) {
				f.wishes = append(f.wishes, wish{w.Title, domain.Scope{Season: w.Season}, w.State, cmpTime(w.DecidedAt, w.CreatedAt)})
			}
		}
	}
	if f.plain && len(f.wishes) == 0 {
		return f, nil
	}
	var err error
	if f.trail, err = s.acquire.Trail(ctx, f.view, kind, id); err != nil {
		return f, err
	}
	if !actor.Can(domain.WishApprove) && !actor.Can(domain.Download) {
		// Only wishes are searched for by themselves. Whoever does not deal with them must
		// not conclude that there is one.
		f.trail.Searches = slices.DeleteFunc(f.trail.Searches, func(q acquisition.Trace) bool {
			return q.Origin == domain.OriginWish && !slices.ContainsFunc(f.wishes, func(w wish) bool {
				return w.state == domain.WishApproved && same(w.title, q.Title) && Chain{Scope: q.Scope}.Overlaps(w.scope)
			})
		})
	}
	f.tracks, err = s.sorting.Tracks(ctx, f.view)
	return f, err
}

func cmpTime(a, b time.Time) time.Time {
	if a.IsZero() {
		return b
	}
	return a
}

// part is one part of a title with everything that happened to it.
type part struct {
	title    media.Title
	name     string
	scope    domain.Scope
	episodes []int

	searches  []acquisition.Trace  // the newest first
	downloads []acquisition.Loaded // active ones first
	tracks    []sorting.Track      // the newest first
	wish      *wish
}

func (f *facts) parts() []*part {
	index := map[string]*part{}
	var out []*part
	at := func(t media.Title, name string, scope domain.Scope, episodes []int) *part {
		key := fmt.Sprint(t.Key(), " ", scope, " ", episodes)
		if t.TMDBID <= 0 && name != "" {
			key = "entry " + name
		}
		p := index[key]
		if p == nil {
			p = &part{title: t, name: name, scope: scope, episodes: episodes}
			index[key], out = p, append(out, p)
		}
		return p
	}
	of := map[int64]*part{}
	for _, d := range f.trail.Downloads {
		p := at(d.Title, "", d.Scope, nil)
		p.downloads = append(p.downloads, d)
		of[d.ID] = p
	}
	for _, q := range f.trail.Searches {
		p := at(q.Title, "", q.Scope, nil)
		p.searches = append(p.searches, q)
	}
	for _, t := range f.tracks.List {
		p := of[t.DownloadID]
		if p == nil {
			scope, episodes := t.Scope(), t.Episodes
			if len(episodes) < 2 {
				episodes = nil
			}
			p = at(t.Title, t.Name, scope, episodes)
		}
		p.tracks = append(p.tracks, t)
	}
	started := slices.Clone(out)
	for i := range f.wishes {
		w := &f.wishes[i]
		found := false
		for _, p := range started {
			c := Chain{Scope: p.scope, Episodes: p.episodes}
			if same(p.title, w.title) && c.Overlaps(w.scope) {
				found = true
				if p.wish == nil || p.scope == w.scope {
					p.wish = w
				}
			}
		}
		if !found {
			at(w.title, "", w.scope, nil).wish = w
		}
	}
	return out
}

// presence is what is there of a title, as far as the viewer knows.
func (s *Service) presence(ctx context.Context, view domain.Actor, kind string, id int64) (library.Presence, error) {
	p, err := s.library.Presence(ctx, kind, id)
	if err != nil || !view.Administrator() {
		return p, err
	}
	// Folders only administrators see are not part of what everybody is told.
	of, err := s.files.OfTitle(ctx, view, kind, id)
	if err != nil {
		return p, err
	}
	for _, r := range of.Rows {
		if !r.AdminOnly || !r.Role.Library() || !r.Name.Kind.Main() {
			continue
		}
		if p.Owned = true; p.Numbers == nil {
			p.Episodes, p.Numbers = map[int]int{}, map[[2]int]bool{}
		}
		for _, n := range r.Episodes {
			if at := [2]int{r.Season, n}; !p.Numbers[at] {
				p.Numbers[at] = true
				p.Episodes[r.Season]++
			}
		}
	}
	return p, nil
}

func (s *Service) chains(ctx context.Context, f *facts) ([]Chain, error) {
	type known struct {
		title media.Title
		there library.Presence
	}
	titles := map[string]known{}
	var out []Chain
	parts := f.parts()
	var wanted []media.Title
	for _, p := range parts {
		if p.title.TMDBID > 0 {
			wanted = append(wanted, p.title)
		}
	}
	// Lists come without seasons, and only entries know no poster.
	stored, err := s.titles.Outlines(ctx, wanted)
	if err != nil {
		return nil, err
	}
	for _, p := range parts {
		var k known
		if p.title.TMDBID != 0 {
			var ok bool
			if k, ok = titles[p.title.Key()]; !ok {
				k.title = p.title
				if t := stored[p.title.Key()]; t.Name != "" {
					k.title = t
				}
				if media.Own(p.title.TMDBID) {
					// Nobody knows what belongs to it, so only what was looked for and loaded counts.
				} else if k.there, err = s.presence(ctx, f.view, p.title.Kind, p.title.TMDBID); err != nil {
					return nil, err
				}
				titles[p.title.Key()] = k
			}
			p.title = k.title
		}
		c := f.derive(p, k.there)
		if f.plain {
			c = c.plainly()
			if p.wish == nil {
				continue
			}
		}
		out = append(out, c)
	}
	slices.SortStableFunc(out, func(a, b Chain) int {
		return cmp.Or(cmp.Compare(a.urgency(), b.urgency()), b.Changed.Compare(a.Changed))
	})
	return out, nil
}

// Of returns what is going on with one title.
func (s *Service) Of(ctx context.Context, actor domain.Actor, kind string, id int64) ([]Chain, error) {
	if !actor.Approved() {
		return nil, domain.ErrForbidden
	}
	f, err := s.facts(ctx, actor, kind, id)
	if err != nil {
		return nil, err
	}
	// Entries of download folders come for all titles.
	attached := map[int64]bool{}
	for _, d := range f.trail.Downloads {
		attached[d.ID] = true
	}
	f.tracks.List = slices.DeleteFunc(f.tracks.List, func(t sorting.Track) bool {
		return !attached[t.DownloadID] && (t.Title.Kind != kind || t.Title.TMDBID != id)
	})
	list, err := s.chains(ctx, &f)
	return slices.DeleteFunc(list, func(c Chain) bool { return c.Title.Kind != kind || c.Title.TMDBID != id }), err
}

// All returns what is going on with all titles, the most urgent first.
func (s *Service) All(ctx context.Context, actor domain.Actor) ([]Chain, error) {
	if !actor.Approved() {
		return nil, domain.ErrForbidden
	}
	f, err := s.facts(ctx, actor, "", 0)
	if err != nil {
		return nil, err
	}
	return s.chains(ctx, &f)
}

// RecentFor is how long something that is over still counts as news.
const RecentFor = 7 * 24 * time.Hour

// Board divides chains for an overview.
type Board struct {
	Asks  []Chain // the asking person has to do something
	Going []Chain // it goes on by itself, or somebody else has to do something
	Shown []Chain // in preview mode: this is where it would go
	Rest  []Chain // somebody has begun lately, but nothing is going on
	Done  []Chain // it has come since a short time
}

// All returns everything on the board, the most urgent first.
func (b Board) All() []Chain { return slices.Concat(b.Asks, b.Going, b.Shown, b.Rest, b.Done) }

// Empty reports whether there is nothing on it.
func (b Board) Empty() bool { return len(b.All()) == 0 }

// Divide sorts chains into a board. What is over for long and what nobody has begun is left
// out.
func (s *Service) Divide(list []Chain) Board {
	var b Board
	recent := func(c Chain) bool { return s.now().Sub(c.Changed) < RecentFor }
	for _, c := range list {
		switch {
		case c.Mood == Asks:
			b.Asks = append(b.Asks, c)
		case c.Mood == Busy || c.Mood == Waits:
			b.Going = append(b.Going, c)
		case c.Mood == Shown:
			b.Shown = append(b.Shown, c)
		case c.Mood == Done && recent(c) && (c.Plain || c.Arrived):
			b.Done = append(b.Done, c)
		case c.Mood == Idle && recent(c) && (c.begun() || (c.State == Partly && c.Arrived)):
			b.Rest = append(b.Rest, c)
		}
	}
	b.Asks = bundle(b.Asks)
	return b
}

// bundle makes one entry of all episodes of a season somebody has to choose a release for.
func bundle(list []Chain) []Chain {
	type season struct {
		title  string
		season int
	}
	single := func(c Chain) bool { return c.State == Choose && c.Scope.Season > 0 && c.Scope.Episode > 0 }
	count := map[season]int{}
	for _, c := range list {
		if single(c) {
			count[season{c.Title.Key(), c.Scope.Season}]++
		}
	}
	at, out := map[season]int{}, []Chain{}
	for _, c := range list {
		k := season{c.Title.Key(), c.Scope.Season}
		if !single(c) || count[k] < 2 {
			out = append(out, c)
			continue
		}
		i, ok := at[k]
		if !ok {
			at[k] = len(out)
			c.Episodes = []int{c.Scope.Episode}
			c.Scope.Episode, c.Search, c.Best, c.Have, c.Need = 0, 0, nil, 0, 0
			out = append(out, c)
			continue
		}
		b := &out[i]
		b.Episodes = append(b.Episodes, c.Scope.Episode)
		slices.Sort(b.Episodes)
		b.Fits += c.Fits
		b.Regular = b.Regular && c.Regular
	}
	return out
}
