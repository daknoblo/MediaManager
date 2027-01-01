package web

import (
	"context"
	"strconv"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/finder"
	"github.com/daknoblo/MediaManager/internal/i18n"
	"github.com/daknoblo/MediaManager/internal/media"
)

// SearchData is the model of the one search over all titles.
type SearchData struct {
	Layout   Layout
	Text     string
	Own      finder.Result
	More     finder.Result // from TMDB
	Asked    bool          // TMDB was asked
	Problem  string        // code of why TMDB gave nothing
	Loading  bool          // the viewer can search for releases
	Failed   bool          // not even what is there could be read
	TooShort bool
}

// empty reports whether nothing was found at all.
func (d SearchData) empty() bool { return len(d.Own.Hits)+len(d.More.Hits) == 0 }

func findURL(text string) string { return link("/search", "q", text) }

// What somebody can do next about a title.
const (
	nextOpen   = "open"
	nextFollow = "follow"
	nextSearch = "search"
	nextWish   = "wish"
)

// nextStep says what the viewer can do about a title. Looking for a release comes before a
// wish: whoever may do both needs nobody else.
func nextStep(ctx context.Context, h finder.Hit, loading bool) string {
	lacks := h.State != finder.There || (h.Has != nil && !*h.Has)
	switch {
	case h.Way != nil:
		return nextFollow
	case media.Own(h.TMDBID) || !lacks || h.Hidden:
		return nextOpen
	case loading && Can(ctx, domain.Download):
		return nextSearch
	case Can(ctx, domain.Wish) && !h.Wished && h.State != finder.There:
		return nextWish
	}
	return nextOpen
}

// hitPath is the page of a title, at the place where the next step is.
func hitPath(h finder.Hit, next string) string {
	path := media.TitlePath(h.Kind, h.TMDBID)
	season := ""
	if h.Scope.Season > 0 {
		season = "?season=" + strconv.Itoa(h.Scope.Season)
	}
	switch {
	case next == nextFollow:
		return path + season + "#progress"
	case next == nextWish:
		return path + season + "#wish"
	case season != "":
		return path + season + "#seasons"
	case next == nextSearch:
		return path + "#search"
	}
	return path
}

func partName(t *i18n.Translator, h finder.Hit) string {
	if h.Scope.Episode == 0 && h.Scope.Season == 0 {
		return ""
	}
	return scopeText(t, h.Kind, h.Scope)
}
