package web

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/chain"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/i18n"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
)

// GapsDone are the codes of successful changes of hidden gaps.
var GapsDone = []string{"hidden", "hiddenWished", "shown"}

// GapsErrors are the codes of failed ones.
var GapsErrors = []string{"nothing", "invalid", "gone", "failed"}

// HideChoice is something missing that can be hidden.
type HideChoice struct {
	Ref   string // see library.GapRef
	Label string
}

func hideRef(kind string, id int64, season, episode int) string {
	return library.GapRef{Kind: kind, TMDBID: id, Season: season, Episode: episode}.String()
}

// hideSeason offers a season and its missing episodes. The one that comes first is what the
// line is about: a single episode, or else the whole season.
func hideSeason(t *i18n.Translator, id int64, season int, missing []int) []HideChoice {
	if id <= 0 {
		return nil
	}
	whole := HideChoice{hideRef(media.MediaSeries, id, season, media.AllOf), t.T("gaps.hideSeason", seasonName(t, media.Season{Number: season}))}
	out := []HideChoice{whole}
	for _, n := range missing {
		out = append(out, HideChoice{hideRef(media.MediaSeries, id, season, n), scopeText(t, media.MediaSeries, domain.Scope{Season: season, Episode: n})})
	}
	if len(missing) == 1 {
		out[0], out[1] = out[1], out[0]
	}
	return out
}

// HiddenGapsData is the model of the list of hidden gaps.
type HiddenGapsData struct {
	Layout   Layout
	Groups   []HiddenGroup
	Total    int
	Feedback Feedback
}

// HiddenGroup is what is hidden of one title.
type HiddenGroup struct {
	Name string
	Href string
	Gaps []library.HiddenGap
}

// GroupHidden puts together what belongs to the same title.
func GroupHidden(list []library.HiddenGap) []HiddenGroup {
	var out []HiddenGroup
	at := map[string]int{}
	for _, v := range list {
		key := v.Kind + strconv.FormatInt(v.TMDBID, 10)
		i, ok := at[key]
		if !ok {
			i = len(out)
			g := HiddenGroup{Name: v.Name}
			if v.Kind != media.KindCollection {
				g.Href = media.TitlePath(v.Kind, v.TMDBID)
			}
			at[key], out = i, append(out, g)
		}
		out[i].Gaps = append(out[i].Gaps, v)
	}
	for _, g := range out {
		slices.SortFunc(g.Gaps, func(a, b library.HiddenGap) int {
			return cmp.Or(cmp.Compare(a.Season, b.Season), cmp.Compare(a.Episode, b.Episode))
		})
	}
	return out
}

// hiddenWhat says what a hidden gap is about.
func hiddenWhat(t *i18n.Translator, v library.HiddenGap) string {
	switch {
	case v.Kind == media.MediaMovie:
		return t.T("gaps.what.movie")
	case v.Kind == media.KindCollection:
		return t.T("gaps.what.collection")
	case v.Season == media.AllOf:
		return t.T("gaps.what.series")
	case v.Episode == media.AllOf:
		return t.T("gaps.what.season", seasonName(t, media.Season{Number: v.Season}))
	}
	text := "S" + pad(v.Season) + "E" + pad(v.Episode)
	if v.PartName != "" {
		text += " · " + v.PartName
	}
	return text
}

func pad(n int) string {
	if n < 10 {
		return "0" + strconv.Itoa(n)
	}
	return strconv.Itoa(n)
}

func hiddenState(t *i18n.Translator, v library.HiddenGap) string {
	if v.State == library.HiddenMissing {
		if v.Kind == media.KindCollection {
			return plural(t, "gaps.state.movies", v.Count)
		}
		if v.Kind == media.MediaSeries && v.Episode == media.AllOf {
			return plural(t, "gaps.state.missing", v.Count)
		}
		return ""
	}
	return t.T("gaps.state." + v.State)
}

// gapSearchText says how far the regular search is.
func gapSearchText(t *i18n.Translator, s acquisition.GapState) string {
	text := t.T("gapsearch.today", s.Today, s.PerDay)
	if !s.Last.IsZero() {
		text += " " + t.T("survey.last", FormatTimeValue(s.Last))
	}
	if !s.Next.IsZero() {
		text += " " + t.T("gapsearch.next", FormatTimeValue(s.Next))
	}
	return text
}

func gapSearchPause(t *i18n.Translator, s acquisition.GapState) string {
	return surveyPause(t, acquisition.Improvements{Pause: s.Pause})
}

// FoundGroup is what the regular search has found for one title, or one of its seasons.
type FoundGroup struct {
	Title media.Title
	Found []acquisition.Trace
}

// GroupFound puts together what belongs to the same season. If kind is set, only that of one
// title or season is left.
func GroupFound(list []acquisition.Trace, kind string, id int64, season int) []FoundGroup {
	list = slices.Clone(list)
	slices.SortStableFunc(list, func(a, b acquisition.Trace) int {
		return cmp.Or(cmp.Compare(a.Title.Name, b.Title.Name), cmp.Compare(a.Title.TMDBID, b.Title.TMDBID), cmp.Compare(a.Scope.Season, b.Scope.Season), cmp.Compare(a.Scope.Episode, b.Scope.Episode))
	})
	var out []FoundGroup
	for _, q := range list {
		if kind != "" && (q.Title.Kind != kind || q.Title.TMDBID != id || (season > 0 && q.Scope.Season != season)) {
			continue
		}
		if n := len(out); n > 0 && out[n-1].Title.Key() == q.Title.Key() && out[n-1].Found[0].Scope.Season == q.Scope.Season {
			out[n-1].Found = append(out[n-1].Found, q)
			continue
		}
		out = append(out, FoundGroup{q.Title, []acquisition.Trace{q}})
	}
	return out
}

func foundRef(q acquisition.Trace) string {
	season, episode := q.Scope.Season, q.Scope.Episode
	if q.Title.Kind == media.MediaMovie {
		season = media.AllOf
	}
	if episode == 0 {
		episode = media.AllOf
	}
	return hideRef(q.Title.Kind, q.Title.TMDBID, season, episode)
}

// foundPath leads to everything that was found for a season.
func foundPath(c chain.Chain) string {
	return link("/releases", "kind", kindParam(c.Title.Kind), "id", strconv.FormatInt(c.Title.TMDBID, 10), "season", strconv.Itoa(c.Scope.Season)) + "#found"
}

func mayHide(ctx context.Context) bool {
	return Can(ctx, domain.Download) && Can(ctx, domain.LibraryView)
}

// future reports whether hiding also covers what is yet to come: everything but a movie or a
// single episode does.
func (c HideChoice) future() bool {
	return !strings.HasPrefix(c.Ref, media.MediaMovie+":") && strings.Count(c.Ref, ":") < 3
}
