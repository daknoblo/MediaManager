package library

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
)

// ErrInvalid reports a gap that does not exist or a reason that is too long.
var ErrInvalid = errors.New("invalid value")

const (
	mostHidden = 2000 // at once
	mostReason = 200
)

// GapRef names something that can be missing: a movie, a series of movies, a series, one of
// its seasons or episodes.
type GapRef struct {
	Kind    string // media.MediaMovie, media.MediaSeries or media.KindCollection
	TMDBID  int64
	Season  int // media.AllOf for everything
	Episode int // media.AllOf for the whole season
}

// String is the form used in pages, see ParseGapRef.
func (r GapRef) String() string {
	out := r.Kind + ":" + strconv.FormatInt(r.TMDBID, 10)
	if r.Season != media.AllOf {
		out += ":" + strconv.Itoa(r.Season)
		if r.Episode != media.AllOf {
			out += ":" + strconv.Itoa(r.Episode)
		}
	}
	return out
}

// ParseGapRef reads what String has written.
func ParseGapRef(text string) (GapRef, error) {
	out := GapRef{Season: media.AllOf, Episode: media.AllOf}
	parts := strings.Split(text, ":")
	numbers := make([]int64, 0, 3)
	for _, p := range parts[1:] {
		n, err := strconv.ParseInt(p, 10, 64)
		if err != nil || n < 0 || (len(numbers) > 0 && n > 9999) {
			return out, ErrInvalid
		}
		numbers = append(numbers, n)
	}
	out.Kind = parts[0]
	switch {
	case len(numbers) == 0 || len(numbers) > 3 || numbers[0] == 0:
		return out, ErrInvalid
	case out.Kind == media.MediaSeries:
	case len(numbers) > 1 || (out.Kind != media.MediaMovie && out.Kind != media.KindCollection):
		return out, ErrInvalid
	}
	out.TMDBID = numbers[0]
	if len(numbers) > 1 {
		out.Season = int(numbers[1])
	}
	if len(numbers) > 2 {
		out.Episode = int(numbers[2])
	}
	return out, nil
}

// hiding decides which gaps count.
type hiding struct {
	list   []store.HiddenGap
	wished map[string][]int // approved wishes come first
}

func (s *Service) hiding(ctx context.Context) (hiding, error) {
	var h hiding
	var err error
	if h.list, err = s.store.HiddenGaps(ctx); err != nil || len(h.list) == 0 {
		return h, err
	}
	h.wished, err = s.store.ApprovedScopes(ctx)
	return h, err
}

// Wishes reports whether a wish for a season, or for everything if that is 0, asks for the gaps
// of a season. Nobody can wish for specials.
func Wishes(kind string, wished, season int) bool {
	return kind == media.MediaMovie || (season > 0 && (wished == 0 || wished == season))
}

func (h hiding) wants(kind string, id int64, season int) bool {
	return slices.ContainsFunc(h.wished[media.Key(kind, id)], func(n int) bool { return Wishes(kind, n, season) })
}

func (h hiding) matches(v store.HiddenGap, kind string, id int64, season, episode int) bool {
	return !v.Gone && v.Kind == kind && v.TMDBID == id && (v.Season == media.AllOf || (v.Season == season && (v.Episode == media.AllOf || v.Episode == episode)))
}

// episode reports whether an episode does not count. movie is the same for a movie, which can
// be part of a series of movies.
func (h hiding) episode(id int64, season, episode int) bool {
	return slices.ContainsFunc(h.list, func(v store.HiddenGap) bool { return h.matches(v, media.MediaSeries, id, season, episode) }) && !h.wants(media.MediaSeries, id, season)
}

func (h hiding) movie(id, collection int64) bool {
	return slices.ContainsFunc(h.list, func(v store.HiddenGap) bool {
		return h.matches(v, media.MediaMovie, id, 0, 0) || (collection > 0 && h.matches(v, media.KindCollection, collection, 0, 0))
	}) && !h.wants(media.MediaMovie, id, 0)
}

// strip takes out of a gap what is hidden. It returns how much that is, and false if nothing
// is left.
func (h hiding) strip(f media.Finding, collections map[int64]int64) (left media.Finding, hidden int, ok bool) {
	if len(h.list) == 0 {
		return f, 0, true
	}
	var list string
	var drop func(json.RawMessage) bool
	switch f.Kind {
	case media.KindMissingMovie:
		if h.movie(f.TMDBID, collections[f.TMDBID]) {
			return f, 1, false
		}
		return f, 0, true
	case media.KindMissingCollection:
		list, drop = "missingParts", func(raw json.RawMessage) bool {
			var part struct {
				TMDBID int64 `json:"tmdbId"`
			}
			return json.Unmarshal(raw, &part) == nil && h.movie(part.TMDBID, f.TMDBID)
		}
	case media.KindMissingSeason, media.KindMissingEpisodes:
		if f.SeasonNumber == nil {
			return f, 0, true
		}
		list, drop = "missingEpisodes", func(raw json.RawMessage) bool {
			var number int
			return json.Unmarshal(raw, &number) == nil && h.episode(f.TMDBID, *f.SeasonNumber, number)
		}
	default:
		return f, 0, true
	}
	return without(f, list, drop)
}

// without removes entries of a list in the details of a gap.
func without(f media.Finding, list string, drop func(json.RawMessage) bool) (left media.Finding, removed int, ok bool) {
	var detail map[string]json.RawMessage
	if json.Unmarshal([]byte(f.Details), &detail) != nil {
		return f, 0, true
	}
	var missing []json.RawMessage
	if json.Unmarshal(detail[list], &missing) != nil || len(missing) == 0 {
		return f, 0, true
	}
	rest := slices.DeleteFunc(slices.Clone(missing), drop)
	removed = len(missing) - len(rest)
	if removed == 0 || len(rest) == 0 {
		return f, removed, len(rest) > 0
	}
	raw, err := json.Marshal(rest)
	if err != nil {
		return f, 0, true
	}
	detail[list] = raw
	if raw, err = json.Marshal(detail); err != nil {
		return f, 0, true
	}
	f.Details = string(raw)
	return f, removed, true
}

// HiddenCount returns a function that says how much of a new gap does not count, for numbers
// shown while a comparison is going on.
func HiddenCount(ctx context.Context, st *store.Store) (func(media.Finding) int, error) {
	h, err := (&Service{store: st}).hiding(ctx)
	return func(f media.Finding) int {
		_, n, _ := h.strip(f, nil)
		return n
	}, err
}

// collections says which series of movies the movies of a comparison belong to.
func collections(run *media.ScanRun) map[int64]int64 {
	out := map[int64]int64{}
	for _, m := range run.Media {
		if m.Type == media.MediaMovie && m.CollectionID > 0 {
			out[m.TMDBID] = m.CollectionID
		}
	}
	return out
}

// setAside takes what is hidden out of the numbers of a comparison, so that they fit to the
// gaps that are left.
func (s *Service) setAside(ctx context.Context, run *media.ScanRun) error {
	h, err := s.hiding(ctx)
	if err != nil || len(h.list) == 0 {
		return err
	}
	all, err := s.gaps(ctx, run)
	if err != nil {
		return err
	}
	run.Media, run.Libraries = slices.Clone(run.Media), slices.Clone(run.Libraries)
	stats := map[string]int{}
	for i, m := range run.Media {
		if m.TMDBID > 0 {
			stats[media.Key(m.Type, m.TMDBID)] = i
		}
	}
	of, open, touched := collections(run), map[string]bool{}, map[string]bool{}
	for _, f := range all {
		_, n, left := h.strip(f, of)
		key := media.Key(f.MediaType, f.TMDBID)
		open[key] = open[key] || left
		if n == 0 {
			continue
		}
		for i := range run.Libraries {
			lib := &run.Libraries[i]
			if f.LibraryID == lib.ID || slices.ContainsFunc(slices.Concat(f.References, f.ContextReferences), func(r media.Reference) bool { return r.LibraryID == lib.ID }) {
				lib.Missing = max(0, lib.Missing-n)
			}
		}
		i, known := stats[key]
		if !known || f.SeasonNumber == nil {
			continue
		}
		m := &run.Media[i]
		if !touched[key] {
			// What was read belongs to others as well.
			m.Seasons = slices.Clone(m.Seasons)
			if m.LibraryAvailability != nil {
				own := *m.LibraryAvailability
				m.LibraryAvailability = &own
			}
			touched[key] = true
		}
		for j := range m.Seasons {
			if sn := &m.Seasons[j]; sn.Number == *f.SeasonNumber && sn.Total > 0 {
				sn.Total = max(sn.Episodes, sn.Total-n)
				m.TotalEpisodes = max(m.Episodes, m.TotalEpisodes-n)
			}
		}
		if m.LibraryAvailability != nil {
			m.LibraryAvailability.ReleasedEpisodes = max(m.Episodes, m.LibraryAvailability.ReleasedEpisodes-n)
		}
	}
	for key := range touched {
		if m := &run.Media[stats[key]]; m.LibraryAvailability != nil && !open[key] && !m.WatchOnly && m.Episodes > 0 {
			m.LibraryAvailability.Complete = true
		}
	}
	return nil
}

// HideGaps lets something missing count nowhere any more, for everybody. Whoever decides what
// is searched for and loaded decides this as well.
func (s *Service) HideGaps(ctx context.Context, actor domain.Actor, refs []GapRef, reason string) error {
	if !actor.Can(domain.Download) || !actor.Can(domain.LibraryView) {
		return domain.ErrForbidden
	}
	reason = strings.TrimSpace(reason)
	if len(refs) == 0 || len(refs) > mostHidden || len([]rune(reason)) > mostReason {
		return ErrInvalid
	}
	names, err := s.missable(ctx)
	if err != nil {
		return err
	}
	list := make([]store.HiddenGap, 0, len(refs))
	for _, r := range refs {
		name, ok := names[gapKey(r.Kind, r.TMDBID)]
		if !ok {
			return domain.ErrNotFound // nor does the answer tell that it is in a hidden folder
		}
		list = append(list, store.HiddenGap{Kind: r.Kind, TMDBID: r.TMDBID, Season: r.Season, Episode: r.Episode, Name: name, Reason: reason, UserID: actor.UserID})
	}
	if err := s.store.HideGaps(ctx, list); err != nil {
		return err
	}
	return s.DropHidden(ctx)
}

// DropHidden forgets what the regular search has found for gaps that are all hidden, for
// example the last episode of a season or the parts of a series of movies.
func (s *Service) DropHidden(ctx context.Context) error {
	found, err := s.store.FoundForGaps(ctx)
	if err != nil || len(found) == 0 {
		return err
	}
	h, err := s.hiding(ctx)
	if err != nil || len(h.list) == 0 {
		return err
	}
	run, err := s.CurrentRun(ctx)
	if err != nil || run == nil {
		return err
	}
	all, err := s.gaps(ctx, run)
	if err != nil {
		return err
	}
	type unit struct {
		title  string
		number int
	}
	missing, left := map[unit]bool{}, map[unit]bool{}
	mark := func(in map[unit]bool, f media.Finding) {
		season := 0
		if f.SeasonNumber != nil {
			season = *f.SeasonNumber
		}
		switch f.Kind {
		case media.KindMissingMovie:
			in[unit{gapKey(media.MediaMovie, f.TMDBID), 0}] = true
		case media.KindMissingCollection:
			for _, p := range partsOf(f) {
				in[unit{gapKey(media.MediaMovie, p.TMDBID), 0}] = true
			}
		case media.KindMissingSeason, media.KindMissingEpisodes:
			var d struct {
				Missing []int `json:"missingEpisodes"`
			}
			_ = json.Unmarshal([]byte(f.Details), &d)
			key := gapKey(media.MediaSeries, f.TMDBID) + ":" + strconv.Itoa(season)
			for _, n := range d.Missing {
				in[unit{key, 0}], in[unit{key, n}] = true, true // 0 stands for the whole season
			}
		}
	}
	of := collections(run)
	for _, f := range all {
		mark(missing, f)
		if rest, _, ok := h.strip(f, of); ok {
			mark(left, rest)
		}
	}
	var ids []int64
	for _, q := range found {
		p := unit{gapKey(q.Title.Kind, q.Title.TMDBID), q.Scope.Episode}
		if q.Title.Kind == media.MediaSeries {
			p.title += ":" + strconv.Itoa(q.Scope.Season)
		}
		if missing[p] && !left[p] {
			ids = append(ids, q.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	return s.store.DropGapSearches(ctx, ids)
}

func gapKey(kind string, id int64) string {
	return strings.ToLower(kind) + ":" + strconv.FormatInt(id, 10)
}

// missable returns the names of everything that can have gaps and that everybody who views the
// library may know about.
func (s *Service) missable(ctx context.Context) (map[string]string, error) {
	catalog, err := s.Catalog(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, item := range catalog.Items {
		if id := item.TMDBID(); id > 0 {
			out[gapKey(item.Type, id)] = item.Name
		}
	}
	run, err := s.currentRun(ctx)
	if err != nil || run == nil {
		return out, err
	}
	all, err := s.gaps(ctx, run)
	if err != nil {
		return nil, err
	}
	for _, f := range all {
		if f.Kind != media.KindMissingCollection {
			out[gapKey(f.MediaType, f.TMDBID)] = f.Title
			continue
		}
		out[gapKey(media.KindCollection, f.TMDBID)] = f.Title
		for _, p := range partsOf(f) {
			out[gapKey(media.MediaMovie, p.TMDBID)] = p.Title
		}
	}
	return out, nil
}

// ShowGaps lets hidden gaps count again.
func (s *Service) ShowGaps(ctx context.Context, actor domain.Actor, ids []int64) error {
	if !actor.Can(domain.Download) || !actor.Can(domain.LibraryView) {
		return domain.ErrForbidden
	}
	if len(ids) == 0 || len(ids) > mostHidden {
		return ErrInvalid
	}
	seen, err := s.Hidden(ctx, actor)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if !slices.ContainsFunc(seen, func(v HiddenGap) bool { return v.ID == id }) {
			return domain.ErrNotFound
		}
	}
	_, err = s.store.ShowGaps(ctx, ids)
	return err
}

// States of something hidden.
const (
	HiddenMissing = "missing" // it would be a gap
	HiddenNone    = "none"    // nothing is missing at present
	HiddenWished  = "wished"  // an approved wish comes first, so it counts
	HiddenGone    = "gone"    // TMDB does not have the episode any more, so it hides nothing
)

// HiddenGap is something hidden with what it means at present.
type HiddenGap struct {
	store.HiddenGap
	State string
	Count int // episodes or movies that would be missing
}

// Hidden lists what is hidden. A title that is only in hidden folders by now stays with
// administrators. Wishes are only told to those who deal with them.
func (s *Service) Hidden(ctx context.Context, actor domain.Actor) ([]HiddenGap, error) {
	if !actor.Can(domain.LibraryView) {
		return nil, domain.ErrForbidden
	}
	h, err := s.hiding(ctx)
	if err != nil || len(h.list) == 0 {
		return nil, err
	}
	secret, err := s.secretTitles(ctx)
	if err != nil {
		return nil, err
	}
	var all []media.Finding
	run, err := s.currentRun(ctx)
	if err == nil && run != nil {
		all, err = s.gaps(ctx, run)
	}
	if err != nil {
		return nil, err
	}
	var of map[int64]int64
	if run != nil {
		of = collections(run)
	}
	out := make([]HiddenGap, 0, len(h.list))
	for _, v := range h.list {
		g := HiddenGap{HiddenGap: v, State: HiddenNone}
		one := hiding{list: []store.HiddenGap{v}}
		for _, f := range all {
			_, n, _ := one.strip(f, of)
			g.Count += n
		}
		if g.Count > 0 {
			g.State = HiddenMissing
		} else if secret[media.Key(v.Kind, v.TMDBID)] && !actor.Administrator() {
			continue // as long as it is missing for everybody, it says nothing about hidden files
		}
		if v.Gone {
			g.State = HiddenGone
		} else if h.overruled(v, all) {
			if !actor.Can(domain.Download) && !actor.Can(domain.WishApprove) {
				out = append(out, h.rest(v, all)...) // the others count, and nobody has to wonder why
				continue
			}
			g.State = HiddenWished
		}
		out = append(out, g)
	}
	return out, nil
}

// rest returns the parts of something hidden that no wish is about, each on its own.
func (h hiding) rest(v store.HiddenGap, all []media.Finding) []HiddenGap {
	var out []HiddenGap
	for _, f := range all {
		g := HiddenGap{HiddenGap: v, State: HiddenMissing}
		switch {
		case v.Kind == media.MediaSeries && v.Season == media.AllOf && f.MediaType == v.Kind && f.TMDBID == v.TMDBID && f.SeasonNumber != nil && !h.wants(v.Kind, v.TMDBID, *f.SeasonNumber):
			g.Season = *f.SeasonNumber
			_, g.Count, _ = hiding{list: []store.HiddenGap{g.HiddenGap}}.strip(f, nil)
			out = append(out, g)
		case v.Kind == media.KindCollection && f.Kind == media.KindMissingCollection && f.TMDBID == v.TMDBID:
			for _, p := range partsOf(f) {
				if !h.wants(media.MediaMovie, p.TMDBID, 0) {
					g.Kind, g.TMDBID, g.Name, g.Count = media.MediaMovie, p.TMDBID, p.Title, 1
					out = append(out, g)
				}
			}
		}
	}
	return out
}

// overruled reports whether an approved wish is about a part of something hidden.
func (h hiding) overruled(v store.HiddenGap, all []media.Finding) bool {
	switch v.Kind {
	case media.MediaMovie:
		return h.wants(v.Kind, v.TMDBID, 0)
	case media.MediaSeries:
		seasons := h.wished[media.Key(v.Kind, v.TMDBID)]
		return slices.ContainsFunc(seasons, func(n int) bool { return v.Season == media.AllOf || Wishes(v.Kind, n, v.Season) })
	}
	return slices.ContainsFunc(all, func(f media.Finding) bool {
		return f.Kind == media.KindMissingCollection && f.TMDBID == v.TMDBID && slices.ContainsFunc(partsOf(f), func(p part) bool { return h.wants(media.MediaMovie, p.TMDBID, 0) })
	})
}

// secretTitles returns the titles that only exist in folders for administrators.
func (s *Service) secretTitles(ctx context.Context) (map[string]bool, error) {
	out := map[string]bool{}
	if s.files == nil {
		return out, nil
	}
	files, err := s.files.Summaries(ctx, domain.SystemActor())
	if err != nil {
		return nil, err
	}
	owned, err := s.Owned(ctx)
	if err != nil {
		return nil, err
	}
	for key, f := range files {
		if f.Hidden && !owned[key] {
			out[key] = true
		}
	}
	return out, nil
}

type part struct {
	TMDBID  int64  `json:"tmdbId"`
	Title   string `json:"title"`
	Release string `json:"releaseDate"`
}

func partsOf(f media.Finding) []part {
	var detail struct {
		Parts []part `json:"missingParts"`
	}
	_ = json.Unmarshal([]byte(f.Details), &detail)
	return detail.Parts
}

// OpenGap is a movie or a season something is missing of, as far as it counts.
type OpenGap struct {
	Kind     string
	TMDBID   int64
	Season   int // 0 for movies and specials
	Title    string
	Episodes []int          // that are missing
	Total    int            // episodes of the season
	Dates    map[int]string // when they were released, 0 for a movie
	Tracked  bool           // on the shared virtual collection
	// Unconfirmed is set as long as nobody knows whether it is really missing.
	Unconfirmed bool
}

// OpenGaps lists what is missing and counts, each movie and season once.
func (s *Service) OpenGaps(ctx context.Context) ([]OpenGap, error) {
	run, err := s.CurrentRun(ctx)
	if err != nil || run == nil {
		return nil, err
	}
	all, err := s.Findings(ctx, run)
	if err != nil {
		return nil, err
	}
	catalog, err := s.Catalog(ctx)
	if err != nil {
		return nil, err
	}
	// That a comparison is not up to date does not put everything in doubt: what has arrived
	// since is taken out already. Only what could not be compared is.
	saved, err := s.store.LatestSuccessfulRun(ctx)
	if err != nil || saved == nil {
		return nil, err
	}
	doubt := map[string]bool{}
	for _, m := range saved.Media {
		if m.Unconfirmed {
			doubt[media.Key(m.Type, m.TMDBID)] = true
			if m.Type == media.MediaMovie && m.CollectionID > 0 {
				doubt[gapKey(media.KindCollection, m.CollectionID)] = true
			}
		}
	}
	tracked := map[string]bool{}
	for _, item := range catalog.Items {
		if item.Stale() || item.Incomplete {
			doubt[item.Key()] = true
		}
		if item.WatchOnly || slices.ContainsFunc(item.References, func(r media.Reference) bool { return r.Type == media.Virtual }) {
			tracked[item.Key()] = true
		}
	}
	seen := map[string]bool{}
	var out []OpenGap
	add := func(g OpenGap) {
		key := gapKey(g.Kind, g.TMDBID) + ":" + strconv.Itoa(g.Season)
		if g.TMDBID <= 0 || seen[key] {
			return
		}
		seen[key] = true
		g.Tracked = tracked[media.Key(g.Kind, g.TMDBID)]
		g.Unconfirmed = g.Unconfirmed || doubt[media.Key(g.Kind, g.TMDBID)]
		out = append(out, g)
	}
	for _, f := range all {
		switch f.Kind {
		case media.KindMissingMovie:
			var d struct {
				Release string `json:"releaseDate"`
			}
			_ = json.Unmarshal([]byte(f.Details), &d)
			add(OpenGap{Kind: media.MediaMovie, TMDBID: f.TMDBID, Title: f.Title, Dates: map[int]string{0: d.Release}})
		case media.KindMissingCollection:
			for _, p := range partsOf(f) {
				add(OpenGap{Kind: media.MediaMovie, TMDBID: p.TMDBID, Title: p.Title, Dates: map[int]string{0: p.Release}, Unconfirmed: doubt[gapKey(media.KindCollection, f.TMDBID)]})
			}
		case media.KindMissingSeason, media.KindMissingEpisodes:
			if f.SeasonNumber == nil {
				continue
			}
			var d struct {
				Missing []int             `json:"missingEpisodes"`
				Count   int               `json:"episodeCount"`
				Dates   map[string]string `json:"airDates"`
			}
			if json.Unmarshal([]byte(f.Details), &d) != nil || len(d.Missing) == 0 {
				continue
			}
			g := OpenGap{Kind: media.MediaSeries, TMDBID: f.TMDBID, Season: *f.SeasonNumber, Title: f.Title, Episodes: d.Missing, Total: max(d.Count, len(d.Missing)), Dates: map[int]string{}}
			for _, n := range d.Missing {
				g.Dates[n] = d.Dates[strconv.Itoa(n)]
			}
			add(g)
		}
	}
	slices.SortFunc(out, func(a, b OpenGap) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.TMDBID, b.TMDBID), cmp.Compare(a.Season, b.Season))
	})
	return out, nil
}

// Released returns when an episode or movie was released, or false if nobody knows.
func (g OpenGap) Released(episode int) (time.Time, bool) {
	at, err := time.Parse(time.DateOnly, strings.TrimSpace(g.Dates[episode]))
	return at, err == nil
}
