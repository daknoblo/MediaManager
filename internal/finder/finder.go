// Package finder is the one search over all titles: what is there, on its way, wanted or wished
// for, titles TMDB does not know, and everything else at TMDB. It only ever reads what the
// asking person gets on other pages as well.
package finder

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/daknoblo/MediaManager/internal/chain"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/planning"
	"github.com/daknoblo/MediaManager/internal/wishes"
)

// LeastElsewhere is how many characters it takes until TMDB is asked while somebody types.
const LeastElsewhere = 3

const mostFolded = 50_000

// Parts are the services this one asks.
type Parts struct {
	Library  *library.Service
	Files    *inventory.Service
	Names    func(context.Context) (map[string][]string, error) // further names of titles by their keys
	Planning *planning.Service
	Wishes   *wishes.Service
	Chain    *chain.Service
}

// Service finds titles.
type Service struct {
	Parts
	mu     sync.Mutex
	folded map[string]string
}

// New builds the service.
func New(p Parts) *Service { return &Service{Parts: p, folded: map[string]string{}} }

// What is there of a title.
const (
	There    = "there"
	Partly   = "partly"
	Wanted   = "wanted" // not there, but on the shared list
	NotThere = "none"
)

// Hit is a title with what somebody may know about it.
type Hit struct {
	Kind     string
	TMDBID   int64 // negative for titles TMDB does not know
	Name     string
	Original string // if it is different
	Year     int
	Poster   string
	State    string
	Wished   bool // by the asking person, or by somebody if the person decides about wishes
	Hidden   bool // only in folders for administrators
	// Way is how far it is, if something is going on.
	Way *chain.Chain
	// Scope is the season or episode somebody has looked for, and Has whether that is there.
	// It is only known to people who may view the library.
	Scope  domain.Scope
	Has    *bool
	Status domain.WatchStatus // what the person has decided about it

	score int
}

// Key identifies the title.
func (h Hit) Key() string { return media.Key(h.Kind, h.TMDBID) }

// Result is what was found.
type Result struct {
	Query Query
	Hits  []Hit
	More  bool // there is more than was asked for
}

// view is everything one person may know right now.
type view struct {
	actor  domain.Actor
	known  []library.Known
	at     map[string]int
	ways   []chain.Chain
	wished map[string]bool
	status map[string]domain.WatchStatus // private to the person
}

func (s *Service) view(ctx context.Context, actor domain.Actor) (*view, error) {
	v := &view{actor: actor, at: map[string]int{}}
	var err error
	if v.known, err = s.Library.Known(ctx, actor); err != nil {
		return nil, err
	}
	for i, t := range v.known {
		if key := media.Key(t.Kind, t.TMDBID); t.TMDBID != 0 {
			if j, ok := v.at[key]; !ok || (v.known[j].Wanted && !t.Wanted) {
				v.at[key] = i
			}
		}
	}
	if s.Chain != nil {
		if v.ways, err = s.Chain.All(ctx, actor); err != nil {
			return nil, err
		}
	}
	if v.wished, err = s.Wishes.Active(ctx, actor); err != nil {
		return nil, err
	}
	if actor.Member() {
		if v.status, err = s.Planning.Statuses(ctx, actor); err != nil {
			return nil, err
		}
	}
	return v, nil
}

// Own finds what MediaManager knows about: nobody else is asked.
func (s *Service) Own(ctx context.Context, actor domain.Actor, text string, limit int) (Result, error) {
	out := Result{Query: Parse(text)}
	if !actor.Approved() {
		return out, domain.ErrForbidden
	}
	if out.Query.words == "" {
		return out, nil
	}
	v, err := s.view(ctx, actor)
	if err != nil {
		return out, err
	}
	out.Hits, out.More, err = s.own(ctx, v, out.Query, limit)
	return out, err
}

func (s *Service) own(ctx context.Context, v *view, q Query, limit int) ([]Hit, bool, error) {
	names, err := s.Names(ctx)
	if err != nil {
		return nil, false, err
	}
	found := map[string]Hit{}
	add := func(kind string, id int64, name string, year int) {
		key := media.Key(kind, id)
		if _, ok := found[key]; ok {
			return
		}
		h := Hit{Kind: kind, TMDBID: id, Name: name, Year: year}
		also := names[key]
		folded := []string{s.fold(name)}
		for _, n := range also {
			folded = append(folded, s.fold(n))
		}
		if h.score = q.score(folded, year, kind == media.MediaSeries); h.score == 0 {
			return
		}
		if len(also) > 1 && also[1] != name {
			h.Original = also[1]
		}
		found[key] = h
	}
	for _, t := range v.known {
		if t.TMDBID != 0 {
			add(t.Kind, t.TMDBID, t.Name, t.Year)
		}
	}
	// What is on its way or wished for need not be known to the inventory. Entries of download
	// folders without a title have a page of their own.
	for _, c := range v.ways {
		if c.Title.TMDBID != 0 && c.Title.Name != "" && c.Step != chain.StepThere {
			add(c.Title.Kind, c.Title.TMDBID, c.Title.Name, c.Title.Year)
		}
	}
	list := make([]Hit, 0, len(found))
	for _, h := range found {
		list = append(list, h)
	}
	slices.SortFunc(list, func(a, b Hit) int {
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(b.Year, a.Year), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.TMDBID, b.TMDBID))
	})
	more := len(list) > limit
	list = list[:min(len(list), limit)]
	return list, more, s.describe(ctx, v, q, list)
}

// Elsewhere finds further titles at TMDB, without those Own returns.
func (s *Service) Elsewhere(ctx context.Context, actor domain.Actor, text string, own, limit int) (Result, error) {
	out := Result{Query: Parse(text)}
	if !actor.Approved() {
		return out, domain.ErrForbidden
	}
	if out.Query.words == "" {
		return out, nil
	}
	list, err := s.Planning.Lookup(ctx, actor, out.Query.Name)
	if err != nil {
		return out, err
	}
	q := out.Query
	if q.Year > 0 && !q.Part && !slices.ContainsFunc(list, func(f planning.Found) bool {
		return q.score([]string{s.fold(f.Name), s.fold(f.Original)}, yearOf(f.Date), f.Kind == media.MediaSeries) > fitsNearly
	}) {
		// The year belongs to the name after all.
		whole, err := s.Planning.Lookup(ctx, actor, q.Text)
		if err != nil {
			return out, err
		}
		list = append(whole, list...)
	}
	v, err := s.view(ctx, actor)
	if err != nil {
		return out, err
	}
	shown, _, err := s.own(ctx, v, out.Query, own)
	if err != nil {
		return out, err
	}
	for i, f := range list {
		h := Hit{Kind: f.Kind, TMDBID: f.TMDBID, Name: f.Name, Poster: f.Poster, Year: yearOf(f.Date)}
		if f.Original != f.Name {
			h.Original = f.Original
		}
		if slices.ContainsFunc(append(out.Hits, shown...), func(o Hit) bool { return o.Key() == h.Key() }) || (out.Query.Part && h.Kind != media.MediaSeries) {
			continue
		}
		// TMDB knows best what fits. Only an exact name or year comes before that.
		h.score = -i
		if v := out.Query.score([]string{s.fold(h.Name), s.fold(h.Original)}, h.Year, h.Kind == media.MediaSeries); v >= fitsExactly {
			h.score += 200
		} else if v == 0 && out.Query.Year > 0 {
			h.score -= 200
		}
		out.Hits = append(out.Hits, h)
	}
	slices.SortStableFunc(out.Hits, func(a, b Hit) int { return cmp.Compare(b.score, a.score) })
	out.More = len(out.Hits) > limit
	out.Hits = out.Hits[:min(len(out.Hits), limit)]
	return out, s.describe(ctx, v, out.Query, out.Hits)
}

// describe says what is there of titles and how far they are.
func (s *Service) describe(ctx context.Context, v *view, q Query, list []Hit) error {
	listed := make([]library.Listed, len(list))
	for i, h := range list {
		listed[i] = library.Listed{Kind: h.Kind, TMDBID: h.TMDBID}
	}
	posters, states, err := s.Library.Details(ctx, v.actor, listed)
	if err != nil {
		return err
	}
	// While a comparison is not up to date, nobody knows whether a series is complete. What was
	// missing and has not come since still is.
	gaps := map[string]bool{}
	if v.actor.Can(domain.LibraryView) && slices.ContainsFunc(list, func(h Hit) bool {
		return h.Kind == media.MediaSeries && states[h.Key()] != media.OwnershipComplete && states[h.Key()] != media.OwnershipPartial
	}) {
		open, err := s.Library.OpenGaps(ctx)
		if err != nil {
			return err
		}
		for _, g := range open {
			gaps[media.Key(g.Kind, g.TMDBID)] = true
		}
	}
	for i := range list {
		h := &list[i]
		key := h.Key()
		if h.Poster == "" {
			h.Poster = posters[key]
		}
		h.State, h.Wished, h.Status = NotThere, v.wished[key], v.status[key]
		if at, ok := v.at[key]; ok {
			switch t := v.known[at]; {
			case t.Wanted:
				h.State = Wanted
			case states[key] == media.OwnershipPartial || (gaps[key] && states[key] != media.OwnershipComplete):
				h.State = Partly
			default:
				h.State = There
			}
			if f := v.known[at].Files; f != nil {
				h.Hidden = f.Hidden
			}
		}
		if h.Kind == media.MediaSeries && q.Part {
			h.Scope = q.Scope
		}
		if c := chain.For(v.ways, h.Kind, h.TMDBID, h.Scope); c != nil {
			h.Wished = h.Wished || (c.Wished && c.Step != chain.StepThere)
			if c.Step != chain.StepWanted && c.Step != chain.StepThere {
				way := *c
				h.Way = &way
			}
		}
		if h.Scope.Episode > 0 && v.actor.Can(domain.LibraryView) && !media.Own(h.TMDBID) {
			has, err := s.has(ctx, v.actor, *h)
			if err != nil {
				return err
			}
			h.Has = &has
		}
	}
	return nil
}

// has reports whether an episode is there, as far as somebody may know.
func (s *Service) has(ctx context.Context, actor domain.Actor, h Hit) (bool, error) {
	there, err := s.Library.Presence(ctx, h.Kind, h.TMDBID)
	if err != nil || there.Numbers[[2]int{h.Scope.Season, h.Scope.Episode}] {
		return err == nil, err
	}
	of, err := s.Files.OfTitle(ctx, actor, h.Kind, h.TMDBID)
	return slices.ContainsFunc(of.Rows, func(r inventory.Row) bool {
		return r.Role.Library() && r.Name.Kind.Main() && r.Season == h.Scope.Season && slices.Contains(r.Episodes, h.Scope.Episode)
	}), err
}

// fold remembers folded names, because a library has thousands of them and somebody types.
func (s *Service) fold(name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.folded[name]; ok {
		return v
	}
	if len(s.folded) >= mostFolded {
		clear(s.folded)
	}
	v := fold(name)
	s.folded[name] = v
	return v
}

// Worth reports whether what somebody has typed so far is enough to ask TMDB.
func Worth(text string) bool { return utf8.RuneCountInString(Parse(text).words) >= LeastElsewhere }

func yearOf(date string) int {
	n := 0
	for _, r := range date[:min(len(date), 4)] {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int(r-'0')
	}
	return n
}
