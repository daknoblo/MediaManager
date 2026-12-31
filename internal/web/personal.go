package web

import (
	"context"
	"github.com/daknoblo/MediaManager/internal/library"
	"slices"
	"strings"

	"github.com/daknoblo/MediaManager/internal/chain"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/i18n"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/planning"
	"github.com/daknoblo/MediaManager/internal/wishes"
)

// RegionHint says that offers and dates of another country are shown.
type RegionHint struct {
	Region        string
	Suggested     string
	Rate          float64
	SuggestedRate float64 // 0 if the current rate is fine
}

// ForYouData is the model of the personal suggestions.
type ForYouData struct {
	T          *i18n.Translator
	List       planning.Suggestions
	Configured bool
	Region     string
	Dismissed  string // title that was just dismissed, for undoing it
}

func (d ForYouData) url(kind, scope string) string {
	if kind != "" {
		kind = kindParam(kind)
	}
	return link("/suggestions", "kind", kind, "scope", scope)
}

// partial is the address that shows progress with the same filter.
func (d ForYouData) partial() string {
	return "/partials/for-you" + strings.TrimPrefix(d.url(d.List.Query.Kind, d.List.Query.Scope), "/suggestions")
}

// suggestionsShown is how many suggestions are visible at once.
const suggestionsShown = 15

func suggestedCard(s planning.Suggested) TitleCard {
	return TitleCard{Kind: s.Kind, ID: s.TMDBID, Name: s.Name, Year: yearText(s.Date, 0), Poster: s.Poster, Rating: ratingText(s.Rating)}
}

func reasonText(t *i18n.Translator, r planning.Reason) string {
	separator := ", "
	if r.Code != planning.ReasonGenres {
		separator = " " + t.T("reason.and") + " "
	}
	return t.T("reason."+r.Code, strings.Join(r.Names, separator))
}

// splitChoice reads what TitleChoice wrote.
func splitChoice(choice string) (kind, id string) {
	kind, id, _ = strings.Cut(choice, ":")
	return kind, id
}

type unwantedKey struct{}

// WithUnwanted attaches the keys of titles that general suggestions leave out for
// the viewer.
func WithUnwanted(ctx context.Context, keys map[string]bool) context.Context {
	return context.WithValue(ctx, unwantedKey{}, keys)
}

func unwanted(ctx context.Context, kind string, id int64) bool {
	keys, _ := ctx.Value(unwantedKey{}).(map[string]bool)
	return id > 0 && keys[media.Key(kind, id)]
}

// ratings in the order they are offered.
var ratings = []domain.Rating{domain.RatingFavorite, domain.RatingLike, domain.RatingDislike}

func ratingKey(r domain.Rating) string {
	switch r {
	case domain.RatingFavorite:
		return "rating.favorite"
	case domain.RatingLike:
		return "rating.like"
	default:
		return "rating.dislike"
	}
}

func ratingIcon(r domain.Rating) string {
	switch r {
	case domain.RatingFavorite:
		return "❤"
	case domain.RatingLike:
		return "👍"
	default:
		return "👎"
	}
}

// CheckData is the model of the check of subscriptions.
type CheckData struct {
	Layout     Layout
	Check      planning.Check
	Configured bool
	Open       string // service whose lists are unfolded
}

// checkShown bounds one list of the check.
const checkShown = 60

func shown(items []planning.CheckItem) []planning.CheckItem {
	return items[:min(len(items), checkShown)]
}

func providerNames(offers []planning.Offer) string {
	names := make([]string, 0, len(offers))
	for _, o := range offers {
		names = append(names, o.Provider.Name)
	}
	return strings.Join(names, ", ")
}

// checkNote says why a title matters and where else it is.
func checkNote(t *i18n.Translator, i planning.CheckItem) string {
	var parts []string
	switch {
	case i.Status == domain.StatusPlanned || i.Status == domain.StatusWatching:
		parts = append(parts, t.T(statusKey(i.Status)))
	case i.Relevant:
		parts = append(parts, t.T("check.continues"))
	case i.Title.Kind == media.MediaSeries && i.Status != domain.StatusWatched:
		parts = append(parts, t.T("check.started"))
	default:
		parts = append(parts, t.T("check.watched"))
	}
	if len(i.Instead) > 0 {
		parts = append(parts, t.T("check.instead", providerNames(i.Instead)))
	} else if len(i.Elsewhere) > 0 {
		parts = append(parts, t.T("check.elsewhere", providerNames(i.Elsewhere)))
	}
	return strings.Join(parts, " · ")
}

// WishNotice is the outcome of the last change of a wish.
type WishNotice struct {
	Done  string
	Error string
}

// WishesData is the model of the page with wishes.
type WishesData struct {
	Layout   Layout
	Notice   WishNotice
	Mine     []wishes.Wish
	Requests []wishes.Request
	State    domain.WishState // of the requests
	Chains   []chain.Chain
	Hidden   []library.HiddenGap // gaps that do not count, for people who decide
}

// hidden returns the hidden gap a wish is about, or nil.
func (d WishesData) hidden(w wishes.Stored) *library.HiddenGap {
	for i, v := range d.Hidden {
		if v.Kind == w.Title.Kind && v.TMDBID == w.Title.TMDBID && (v.Season == media.AllOf || w.Season == 0 || v.Season == w.Season) {
			return &d.Hidden[i]
		}
	}
	return nil
}

// chain returns how far a wish is, or nil.
func (d WishesData) chain(w wishes.Stored) *chain.Chain {
	return chain.For(d.Chains, w.Title.Kind, w.Title.TMDBID, domain.Scope{Season: w.Season})
}

func wishScope(t *i18n.Translator, w wishes.Stored) string {
	if w.Title.Kind == media.MediaMovie {
		return t.T("sources.movie")
	}
	if w.Season == 0 {
		return t.T("wish.wholeSeries")
	}
	return t.T("title.season", w.Season)
}

// wishedWhole reports whether nothing is left to wish for.
func wishedWhole(list []wishes.Stored) bool {
	return slices.ContainsFunc(list, func(w wishes.Stored) bool { return w.Season == 0 })
}

type wishedKey struct{}

// WithWished says for which titles the viewer has an active wish.
func WithWished(ctx context.Context, keys map[string]bool) context.Context {
	return context.WithValue(ctx, wishedKey{}, keys)
}

func wishedFrom(ctx context.Context) (map[string]bool, bool) {
	keys, ok := ctx.Value(wishedKey{}).(map[string]bool)
	return keys, ok
}

func wishColor(s domain.WishState) string {
	switch s {
	case domain.WishApproved:
		return "bg-emerald-500/20 text-emerald-200"
	case domain.WishRejected:
		return "bg-rose-500/20 text-rose-200"
	case domain.WishFulfilled:
		return "bg-sky-500/20 text-sky-200"
	case domain.WishOpen:
		return "bg-amber-500/20 text-amber-200"
	default:
		return ""
	}
}

func wishers(r wishes.Request) string {
	names := make([]string, 0, len(r.Wishes))
	for _, w := range r.Wishes {
		names = append(names, w.User)
	}
	return strings.Join(names, ", ")
}

// wishSeasons returns the seasons that can be wished for.
func wishSeasons(t media.Title) []media.Season {
	var out []media.Season
	for _, sn := range t.Seasons {
		if sn.Number > 0 {
			out = append(out, sn)
		}
	}
	return out
}
