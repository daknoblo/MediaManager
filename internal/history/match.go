package history

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/daknoblo/MediaManager/internal/connectors/tmdb"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/identify"
	"github.com/daknoblo/MediaManager/internal/importers"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
)

const (
	// certain is the confidence from which a name needs no person to look at it.
	certain = 0.9
	// likely candidates are preselected in the review.
	likely = 0.8

	maxCandidates = 5
	maxCompared   = 3  // series whose episodes are compared
	maxSeasons    = 40 // of one series that are looked through
	releaseSlack  = 7 * 24 * time.Hour
)

// catalog is the part of TMDB needed to recognize titles, in one language.
type catalog interface {
	SearchTitles(ctx context.Context, kind, query string) ([]tmdb.MediaResult, error)
	TV(ctx context.Context, id int64) (tmdb.TVShow, error)
	Season(ctx context.Context, id int64, number int) (tmdb.Season, error)
}

// matcher finds out what imported names stand for. It remembers all answers for
// the duration of one run.
type matcher struct {
	catalogs []catalog // in order of preference
	searches map[string][]tmdb.MediaResult
	shows    map[int64]*show
}

func newMatcher(catalogs []catalog) *matcher {
	return &matcher{catalogs: catalogs, searches: map[string][]tmdb.MediaResult{}, shows: map[int64]*show{}}
}

type option struct {
	kind  string
	found tmdb.MediaResult
	exact bool
	score float64
}

func (o option) candidate() store.Candidate {
	year, _ := strconv.Atoi(o.found.Year())
	return store.Candidate{Kind: o.kind, TMDBID: o.found.ID, Name: o.found.DisplayTitle(), Year: year, Poster: o.found.PosterPath, Score: min(o.score, 0.89)}
}

func (o option) title() media.Title {
	c := o.candidate()
	return media.Title{Kind: o.kind, TMDBID: c.TMDBID, Name: c.Name, Year: c.Year, ReleaseDate: o.found.Date(), Poster: c.Poster,
		Overview: o.found.Overview, Rating: o.found.VoteAverage}
}

// search asks for a name in every language until one has exactly that name.
// Titles released after the given day cannot be meant.
func (m *matcher) search(ctx context.Context, kind, name, watched string) ([]option, error) {
	latest, err := time.Parse(time.DateOnly, watched)
	limited := err == nil
	query, year := identify.Plain(name), identify.Year(name)
	want := identify.Normalize(query)
	index := map[int64]int{}
	var out []option
	for i, c := range m.catalogs {
		key := strconv.Itoa(i) + kind + query
		results, known := m.searches[key]
		if !known {
			search := media.Movie
			if kind == media.MediaSeries {
				search = media.Series
			}
			if results, err = c.SearchTitles(ctx, search, query); err != nil {
				return nil, err
			}
			m.searches[key] = results
		}
		exact := false
		for _, r := range results {
			if released, err := time.Parse(time.DateOnly, r.Date()); err == nil && limited && released.After(latest.Add(releaseSlack)) {
				continue
			}
			if year > 0 && r.Year() != strconv.Itoa(year) {
				continue
			}
			names := []string{identify.Normalize(r.DisplayTitle()), identify.Normalize(r.Original())}
			o := option{kind: kind, found: r, exact: want != "" && slices.Contains(names, want), score: max(identify.Similarity(want, names[0]), identify.Similarity(want, names[1]))}
			exact = exact || o.exact
			if at, ok := index[r.ID]; !ok {
				index[r.ID] = len(out)
				out = append(out, o)
			} else if o.score > out[at].score {
				out[at] = o
			}
		}
		if exact {
			break
		}
	}
	slices.SortStableFunc(out, func(a, b option) int {
		if a.exact != b.exact {
			if a.exact {
				return -1
			}
			return 1
		}
		if a.exact {
			return cmp.Compare(b.found.VoteCount, a.found.VoteCount)
		}
		return cmp.Compare(b.score, a.score)
	})
	return out, nil
}

// decide returns how certain the first option is, judged by names alone. Many
// titles share a name; then one of them has to be far better known.
func decide(options []option) float64 {
	if len(options) == 0 || !options[0].exact {
		return 0
	}
	if len(options) == 1 || !options[1].exact {
		return 0.95
	}
	if first, second := options[0].found.VoteCount, options[1].found.VoteCount; first >= 20 && first >= 20*second {
		return 0.92
	}
	return 0.7
}

func candidates(options ...option) []store.Candidate {
	slices.SortStableFunc(options, func(a, b option) int { return cmp.Compare(b.score, a.score) })
	var out []store.Candidate
	for _, o := range options {
		known := slices.ContainsFunc(out, func(c store.Candidate) bool { return c.Kind == o.kind && c.TMDBID == o.found.ID })
		if !known && len(out) < maxCandidates {
			out = append(out, o.candidate())
		}
	}
	return out
}

// name is an imported title with its lines.
type name struct {
	store.ImportTitle
	rows []store.ImportRow
}

// line is what a row says about an episode.
type line struct {
	id      int64
	season  int
	number  int
	episode string
}

func (n name) lines() []line {
	out := make([]line, 0, len(n.rows))
	for _, r := range n.rows {
		out = append(out, line{r.ID, r.Season, r.Number, r.Episode})
	}
	return out
}

// as reads the rows of an unmarked name as one episode of a series.
func (n name) as(r importers.Record) []line {
	out := make([]line, 0, len(n.rows))
	for _, row := range n.rows {
		out = append(out, line{row.ID, r.Season, r.Number, r.Episode})
	}
	return out
}

// cluster finds out what a group of similar names stands for. They are looked at
// together because one of them can explain the others.
func (m *matcher) cluster(ctx context.Context, names []name) (map[int64]store.Match, error) {
	out := map[int64]store.Match{}
	proven := map[int64]int{} // series by ID with the number of episodes found
	var series map[int64]option
	note := func(o option, hits int) {
		if series == nil {
			series = map[int64]option{}
		}
		series[o.found.ID] = o
		proven[o.found.ID] += hits
	}
	for _, n := range names {
		var match store.Match
		var err error
		switch {
		case n.State == domain.MatchFound:
			match, err = m.known(ctx, n)
		case n.Series:
			var chosen option
			var hits int
			if match, chosen, hits, err = m.series(ctx, n); err == nil && match.State == domain.MatchFound {
				note(chosen, max(hits, 2))
			}
		default:
			var chosen option
			if match, chosen, err = m.unmarked(ctx, n); err == nil && match.State == domain.MatchFound && chosen.kind == media.MediaSeries {
				note(chosen, 1)
			}
		}
		if err != nil {
			return nil, err
		}
		out[n.ID] = match
	}
	// A name that is no movie belongs to the series its neighbours belong to,
	// even if TMDB does not know the episode under this title.
	for _, n := range names {
		match := out[n.ID]
		if n.State == domain.MatchFound || n.Series || match.State != domain.MatchReview {
			continue
		}
		for _, p := range importers.Prefixes(n.Name) {
			for id, hits := range proven {
				o := series[id]
				if hits < 2 || (identify.Normalize(identify.Plain(p.Series)) != identify.Normalize(o.found.DisplayTitle()) && identify.Normalize(identify.Plain(p.Series)) != identify.Normalize(o.found.Original())) {
					continue
				}
				episodes, _, err := m.episodes(ctx, id, n.as(p))
				if err != nil {
					return nil, err
				}
				out[n.ID] = store.Match{State: domain.MatchFound, Title: o.title(), Confidence: certain, Candidates: match.Candidates, Episodes: episodes}
			}
		}
	}
	return out, nil
}

// known finds the episodes of a name whose series is certain already.
func (m *matcher) known(ctx context.Context, n name) (store.Match, error) {
	match := store.Match{State: domain.MatchFound, Title: media.Title{Kind: n.Kind, TMDBID: n.TMDBID, Name: store.Nameless(n.TMDBID)}} // n.Title can be the text of the file
	if n.Kind != media.MediaSeries {
		return match, nil
	}
	readings := [][]line{n.lines()}
	if !n.Series {
		readings = nil
		for _, p := range importers.Prefixes(n.Name) {
			readings = append(readings, n.as(p))
		}
	}
	best := -1
	for _, lines := range readings {
		episodes, hits, err := m.episodes(ctx, n.TMDBID, lines)
		if errors.Is(err, tmdb.ErrNotFound) {
			return match, nil
		}
		if err != nil {
			return match, err
		}
		if hits > best {
			best, match.Episodes = hits, episodes
		}
	}
	return match, nil
}

// series matches a name the file marks as a series. Doubtful names are settled by
// comparing the titles of the episodes.
func (m *matcher) series(ctx context.Context, n name) (store.Match, option, int, error) {
	options, err := m.search(ctx, media.MediaSeries, n.Name, n.Last)
	if err != nil {
		return store.Match{}, option{}, 0, err
	}
	confidence := decide(options)
	if confidence >= certain {
		episodes, hits, err := m.episodes(ctx, options[0].found.ID, n.lines())
		if err != nil && !errors.Is(err, tmdb.ErrNotFound) {
			return store.Match{}, option{}, 0, err
		}
		return store.Match{State: domain.MatchFound, Title: options[0].title(), Confidence: confidence, Candidates: candidates(options...), Episodes: episodes}, options[0], hits, nil
	}
	type result struct {
		option   option
		episodes map[int64]store.EpisodeRef
		hits     int
	}
	var results []result
	for _, o := range options {
		if len(results) == maxCompared || (!o.exact && o.score < 0.5) {
			break
		}
		episodes, hits, err := m.episodes(ctx, o.found.ID, n.lines())
		if errors.Is(err, tmdb.ErrNotFound) {
			continue
		}
		if err != nil {
			return store.Match{}, option{}, 0, err
		}
		results = append(results, result{o, episodes, hits})
	}
	slices.SortStableFunc(results, func(a, b result) int { return cmp.Compare(b.hits, a.hits) })
	if len(results) > 0 {
		best, second := results[0], 0
		if len(results) > 1 {
			second = results[1].hits
		}
		needed := 2
		if best.option.exact {
			needed = 1
		}
		if best.hits >= needed && best.hits > 2*second && best.hits*3 >= min(len(n.rows), 9) {
			return store.Match{State: domain.MatchFound, Title: best.option.title(), Confidence: 0.96, Candidates: candidates(options...), Episodes: best.episodes}, best.option, best.hits, nil
		}
	}
	return store.Match{State: domain.MatchReview, Confidence: confidence, Candidates: candidates(options...)}, option{}, 0, nil
}

// unmarked matches a name that can be a movie or a series with its episode.
func (m *matcher) unmarked(ctx context.Context, n name) (store.Match, option, error) {
	movies, err := m.search(ctx, media.MediaMovie, n.Name, n.First)
	if err != nil {
		return store.Match{}, option{}, err
	}
	confidence := decide(movies)
	if confidence >= certain {
		return store.Match{State: domain.MatchFound, Title: movies[0].title(), Confidence: confidence, Candidates: candidates(movies...)}, movies[0], nil
	}
	var shows, similar []option
	for _, p := range importers.Prefixes(n.Name) {
		options, err := m.search(ctx, media.MediaSeries, p.Series, n.Last)
		if err != nil {
			return store.Match{}, option{}, err
		}
		compared := 0
		for _, o := range options {
			if !o.exact && o.score >= 0.7 && len(similar) < maxCompared {
				similar = append(similar, o) // worth offering, nothing more
			}
			if !o.exact || compared == maxCompared {
				continue
			}
			compared++
			shows = append(shows, o)
			episodes, hits, err := m.episodes(ctx, o.found.ID, n.as(p))
			if err != nil && !errors.Is(err, tmdb.ErrNotFound) {
				return store.Match{}, option{}, err
			}
			if hits > 0 {
				return store.Match{State: domain.MatchFound, Title: o.title(), Confidence: 0.95, Candidates: candidates(append(shows, movies...)...), Episodes: episodes}, o, nil
			}
		}
	}
	shows = append(shows, similar...)
	if len(movies) == 0 && len(shows) == 0 {
		// Some series consist of a single entry without a season.
		if shows, err = m.search(ctx, media.MediaSeries, n.Name, n.Last); err != nil {
			return store.Match{}, option{}, err
		}
	}
	// A series whose name fits is more likely than a movie whose name does not.
	for i := range shows {
		shows[i].score = min(shows[i].score, 0.8)
	}
	return store.Match{State: domain.MatchReview, Confidence: confidence, Candidates: candidates(append(movies, shows...)...)}, option{}, nil
}

// show is a series with the episodes loaded so far.
type show struct {
	seasons  []int
	episodes map[int][]episode
}

type episode struct {
	season, number int
	names          []string // normalized, in all languages, without generic ones
}

func (m *matcher) show(ctx context.Context, id int64) (*show, error) {
	if s, ok := m.shows[id]; ok {
		return s, nil
	}
	tv, err := m.catalogs[0].TV(ctx, id)
	if err != nil {
		return nil, err
	}
	s := &show{episodes: map[int][]episode{}}
	for _, sn := range tv.Seasons {
		if sn.EpisodeCount > 0 {
			s.seasons = append(s.seasons, sn.SeasonNumber)
		}
	}
	// Specials last.
	slices.SortFunc(s.seasons, func(a, b int) int { return cmp.Compare(uint(a-1), uint(b-1)) })
	if len(s.seasons) > maxSeasons {
		s.seasons = s.seasons[:maxSeasons]
	}
	m.shows[id] = s
	return s, nil
}

func (m *matcher) season(ctx context.Context, id int64, s *show, number int) ([]episode, error) {
	if loaded, ok := s.episodes[number]; ok {
		return loaded, nil
	}
	index := map[int]int{}
	var out []episode
	for _, c := range m.catalogs {
		sn, err := c.Season(ctx, id, number)
		if errors.Is(err, tmdb.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, e := range sn.Episodes {
			at, ok := index[e.EpisodeNumber]
			if !ok {
				at = len(out)
				index[e.EpisodeNumber] = at
				out = append(out, episode{season: number, number: e.EpisodeNumber})
			}
			for _, text := range names(e.Name) {
				if !slices.Contains(out[at].names, text) {
					out[at].names = append(out[at].names, text)
				}
			}
		}
	}
	s.episodes[number] = out
	return out, nil
}

// names returns the comparable forms of an episode title. "Episode 3" says
// nothing beyond the number and has none.
func names(title string) []string {
	number, rest, _ := importers.EpisodeNumber(title)
	if number > 0 && rest == title {
		return nil
	}
	var out []string
	for _, text := range []string{identify.Normalize(title), identify.Normalize(rest)} {
		if text != "" && !slices.Contains(out, text) {
			out = append(out, text)
		}
	}
	return out
}

// episodes finds the episodes of a series that lines stand for. hits counts those
// recognized by their title; numbers alone fit any series.
func (m *matcher) episodes(ctx context.Context, id int64, lines []line) (map[int64]store.EpisodeRef, int, error) {
	s, err := m.show(ctx, id)
	if err != nil {
		return nil, 0, err
	}
	out := map[int64]store.EpisodeRef{}
	hits := 0
	var open []line
	for _, l := range lines {
		if l.season == 0 || !slices.Contains(s.seasons, l.season) {
			open = append(open, l)
			continue
		}
		list, err := m.season(ctx, id, s, l.season)
		if err != nil {
			return nil, 0, err
		}
		if e, ok := byTitle(list, l.episode, true); ok {
			out[l.id] = store.EpisodeRef{Season: e.season, Number: e.number}
			hits++
			continue
		}
		if l.number > 0 && len(names(l.episode)) == 0 && slices.ContainsFunc(list, func(e episode) bool { return e.number == l.number }) {
			out[l.id] = store.EpisodeRef{Season: l.season, Number: l.number}
			continue
		}
		open = append(open, l)
	}
	// Services count seasons differently, so the others are searched as well.
	for _, l := range open {
		if len(names(l.episode)) == 0 {
			out[l.id] = m.seasonOnly(s, l)
			continue
		}
		found := false
		for _, number := range s.seasons {
			list, err := m.season(ctx, id, s, number)
			if err != nil {
				return nil, 0, err
			}
			if e, ok := byTitle(list, l.episode, false); ok {
				out[l.id] = store.EpisodeRef{Season: e.season, Number: e.number}
				hits++
				found = true
				break
			}
		}
		if found {
			continue
		}
		// A title that is written differently, but has the right number.
		if list := s.episodes[l.season]; l.number > 0 && slices.ContainsFunc(list, func(e episode) bool { return e.number == l.number }) {
			out[l.id] = store.EpisodeRef{Season: l.season, Number: l.number}
			continue
		}
		out[l.id] = m.seasonOnly(s, l)
	}
	return out, hits, nil
}

func (m *matcher) seasonOnly(s *show, l line) store.EpisodeRef {
	if slices.Contains(s.seasons, l.season) {
		return store.EpisodeRef{Season: l.season}
	}
	return store.EpisodeRef{}
}

// byTitle finds an episode by its title. With similar set, a spelling mistake
// does not matter as long as only one episode comes close.
func byTitle(list []episode, title string, similar bool) (episode, bool) {
	wanted := names(title)
	for _, w := range wanted {
		for _, e := range list {
			if slices.Contains(e.names, w) {
				return e, true
			}
		}
	}
	if !similar {
		return episode{}, false
	}
	var best episode
	first, second := 0.0, 0.0
	for _, e := range list {
		score := 0.0
		for _, w := range wanted {
			for _, n := range e.names {
				if len(w) >= 6 && len(n) >= 6 {
					score = max(score, identify.Similarity(w, n))
				}
			}
		}
		if score > first {
			best, first, second = e, score, first
		} else {
			second = max(second, score)
		}
	}
	return best, first >= 0.85 && first-second >= 0.1
}
