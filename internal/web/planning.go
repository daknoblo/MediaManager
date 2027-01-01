package web

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/chain"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/i18n"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/planning"
	"github.com/daknoblo/MediaManager/internal/sorting"
	"github.com/daknoblo/MediaManager/internal/wishes"
)

// TitleCard is a title in a list or grid.
type TitleCard struct {
	Kind     string
	ID       int64
	Name     string
	Year     string
	Poster   string
	Rating   string
	Overview string
	Status   domain.WatchStatus
	Owned    bool
	State    string // completeness, only for accounts that may see the library
	Note     string
	Files    *library.FileSummary // only for accounts that may see the library
}

// Path is the address of the title page, empty for unresolved titles.
func (c TitleCard) Path() string {
	if c.ID == 0 {
		return ""
	}
	return media.TitlePath(c.Kind, c.ID)
}

func posterSized(path, size string) string {
	if path == "" {
		return ""
	}
	return "https://image.tmdb.org/t/p/" + size + path
}

func yearText(date string, year int) string {
	if len(date) >= 4 {
		return date[:4]
	}
	if year > 0 {
		return strconv.Itoa(year)
	}
	return ""
}

func ratingText(v float64) string {
	if v <= 0 {
		return ""
	}
	return fmt.Sprintf("%.1f", v)
}

func statusKey(s domain.WatchStatus) string { return "watch." + string(s) }

func statusColor(s domain.WatchStatus) string {
	switch s {
	case domain.StatusWatching:
		return "bg-indigo-500/20 text-indigo-200"
	case domain.StatusPlanned:
		return "bg-sky-500/20 text-sky-200"
	case domain.StatusWatched:
		return "bg-emerald-500/20 text-emerald-200"
	default:
		return "bg-slate-700 text-slate-300"
	}
}

func kindLabel(t *i18n.Translator, kind string) string {
	if kind == media.MediaSeries {
		return t.T("sources.series")
	}
	return t.T("sources.movie")
}

// kindParam is the kind of a title in addresses.
func kindParam(kind string) string {
	if strings.EqualFold(kind, media.MediaSeries) { // or media.Series
		return "tv"
	}
	return "movie"
}

// link builds an address from pairs of keys and values and leaves out empty
// values.
func link(path string, pairs ...string) string {
	q := url.Values{}
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i+1] != "" {
			q.Set(pairs[i], pairs[i+1])
		}
	}
	if len(q) == 0 {
		return path
	}
	return path + "?" + q.Encode()
}

func number(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

// longDate renders an ISO date with its weekday.
func longDate(t *i18n.Translator, iso string) string {
	d, ok := parseUpcomingDate(iso)
	if !ok {
		return iso
	}
	return t.T("weekday."+strconv.Itoa(int(d.Weekday()))) + ", " + fullDate(t, iso)
}

// fullDate renders an ISO date with its year.
func fullDate(t *i18n.Translator, iso string) string {
	d, ok := parseUpcomingDate(iso)
	if !ok {
		return iso
	}
	return dateLabel(t, d) + " " + strconv.Itoa(d.Year())
}

func countdown(t *i18n.Translator, iso string) string {
	d, ok := parseUpcomingDate(iso)
	if !ok {
		return ""
	}
	return upcomingCountdown(t, d, dayOf(time.Now()))
}

// WatchlistData is the model of the personal list.
type WatchlistData struct {
	Layout     Layout
	Entries    []planning.Entry
	Status     domain.WatchStatus // selected, empty for all
	Kind       string
	Configured bool
	Next       map[string]string // date of the next release by title key
}

func (d WatchlistData) count(s domain.WatchStatus) int {
	n := 0
	for _, e := range d.Entries {
		if s == "" || e.Status == s {
			n++
		}
	}
	return n
}

func (d WatchlistData) with(s domain.WatchStatus) []planning.Entry {
	var out []planning.Entry
	for _, e := range d.Entries {
		if e.Status == s && (d.Kind == "" || e.Title.Kind == d.Kind) {
			out = append(out, e)
		}
	}
	return out
}

func (d WatchlistData) sections() []domain.WatchStatus {
	if d.Status != "" {
		return []domain.WatchStatus{d.Status}
	}
	return domain.WatchStatuses
}

func entryCard(t *i18n.Translator, e planning.Entry, next string) TitleCard {
	c := TitleCard{Kind: e.Title.Kind, ID: e.Title.TMDBID, Name: e.Title.Name, Year: yearText(e.Title.ReleaseDate, e.Title.Year), Poster: e.Title.Poster,
		Rating: ratingText(e.Title.Rating), Status: e.Status, Owned: e.Owned}
	if next != "" {
		c.Note = t.T("watchlist.next", fullDate(t, next))
	}
	return c
}

// CalendarData is the model of the calendar.
type CalendarData struct {
	Layout     Layout
	Query      planning.CalendarQuery
	Events     []planning.Event
	Configured bool
	Region     string
}

// EventDay groups the entries of one day.
type EventDay struct {
	Date   string
	Events []planning.Event
}

// EventMonth groups the days of one month.
type EventMonth struct {
	Label string
	Days  []EventDay
}

func (d CalendarData) months() []EventMonth {
	var out []EventMonth
	last := ""
	for _, e := range d.Events {
		at, ok := parseUpcomingDate(e.Date)
		if !ok {
			continue
		}
		label := d.Layout.T.T("month.long."+strconv.Itoa(int(at.Month()))) + " " + strconv.Itoa(at.Year())
		if len(out) == 0 || out[len(out)-1].Label != label {
			out = append(out, EventMonth{Label: label})
			last = ""
		}
		m := &out[len(out)-1]
		if e.Date != last {
			m.Days = append(m.Days, EventDay{Date: e.Date})
			last = e.Date
		}
		day := &m.Days[len(m.Days)-1]
		day.Events = append(day.Events, e)
	}
	return out
}

func (d CalendarData) url(kind, scope string, days int) string {
	return link("/calendar", "kind", kind, "scope", scope, "days", strconv.Itoa(days))
}

// EventText describes what is released.
func EventText(t *i18n.Translator, e planning.Event) string {
	switch {
	case e.Season > 0 && e.LastNumber > e.FirstNumber:
		return t.T("stats.upcomingSeasonRange", e.Season, e.FirstNumber, e.LastNumber)
	case e.Season > 0:
		text := t.T("stats.upcomingSeasonEpisode", e.Season, e.FirstNumber)
		if e.EpisodeName != "" {
			text += " · " + e.EpisodeName
		}
		return text
	case e.Release != "":
		return t.T("release." + e.Release)
	default:
		return t.T("release.any")
	}
}

// ProvidersData is the model of the page where people choose their services.
type ProvidersData struct {
	Layout     Layout
	Groups     []planning.ProviderGroup
	All        []domain.Provider // for corrections, only with the settings permission
	Region     string
	Loading    bool
	Configured bool
	Message    string
}

// providersShown is how many services are listed before the rest is folded.
const providersShown = 24

// split returns chosen and prominent services first and the rest separately.
func (d ProvidersData) split() (first, rest []planning.ProviderGroup) {
	for _, g := range d.Groups {
		if g.Subscribed || g.Wanted {
			first = append(first, g)
		}
	}
	for _, g := range d.Groups {
		switch {
		case g.Subscribed || g.Wanted || !g.Active:
		case len(first) < providersShown:
			first = append(first, g)
		default:
			rest = append(rest, g)
		}
	}
	return first, rest
}

func memberNames(g planning.ProviderGroup) string {
	var names []string
	for _, p := range g.Members {
		if p.Active && p.Name != g.Name {
			names = append(names, p.Name)
		}
	}
	return strings.Join(names, ", ")
}

// groupNames lists the groups a provider can be moved to.
func (d ProvidersData) groupNames() []planning.ProviderGroup { return d.Groups }

// DiscoverData is the model of the discover page.
type DiscoverData struct {
	Layout     Layout
	Result     planning.Result
	Configured bool
	ErrorKey   string
}

func cards(titles []planning.Found) []TitleCard {
	out := make([]TitleCard, 0, len(titles))
	for _, f := range titles {
		out = append(out, TitleCard{Kind: f.Kind, ID: f.TMDBID, Name: f.Name, Year: yearText(f.Date, 0), Poster: f.Poster,
			Rating: ratingText(f.Rating), Overview: f.Overview, Status: f.Status, Owned: f.Owned})
	}
	return out
}

// DiscoverURL is the address of a discover list. "f" marks a submitted filter,
// so that switched-off boxes are told apart from a first visit.
func DiscoverURL(f planning.Filter) string {
	flag := func(on bool) string {
		if on {
			return "1"
		}
		return ""
	}
	rating := ""
	if f.MinRating > 0 {
		rating = strconv.FormatFloat(f.MinRating, 'f', -1, 64)
	}
	sort := f.Sort
	if sort == planning.SortPopular {
		sort = ""
	}
	kind := ""
	if f.Kind != "" {
		kind = kindParam(f.Kind)
	}
	page := ""
	if f.Page > 1 {
		page = strconv.Itoa(f.Page)
	}
	return link("/discover", "f", "1", "kind", kind, "genre", number(f.Genre), "from", number(f.YearFrom), "to", number(f.YearTo),
		"rating", rating, "provider", f.Provider, "subscribed", flag(f.Subscribed), "new", flag(f.New), "sort", sort,
		"owned", flag(f.HideOwned), "watched", flag(f.HideWatched), "dropped", flag(f.HideAbandoned), "page", page)
}

func (d DiscoverData) with(change func(*planning.Filter)) string {
	f := d.Result.Filter
	f.Page = 1
	change(&f)
	return DiscoverURL(f)
}

func (d DiscoverData) page(n int) string {
	f := d.Result.Filter
	f.Page = n
	return DiscoverURL(f)
}

// TitleData is the model of a title page.
type TitleData struct {
	Layout  Layout
	Detail  planning.Detail
	Season  int            // open season, negative for none
	Library *library.State // only for accounts that may see the library
	Files   inventory.TitleFiles
	Back    string
	Region  string

	// Loading is set if somebody can search for releases here.
	Loading  bool
	Term     string // what somebody has chosen to search for it by
	Progress TitleProgressData
	History  []chain.Event // only for accounts that may see the library

	Wishes     []wishes.Stored // own active wishes for the title
	WishNotice WishNotice
	Feedback   Feedback
	Hiding     Feedback      // about gaps that do not count
	Move       *sorting.Move // set if files still have the name a person gave the title
	Linked     bool          // that has just happened
	Removal    TitleRemoval
}

// offerKinds orders the kinds of offers on the title page.
var offerKinds = []string{media.OfferFlatrate, media.OfferFree, media.OfferAds, media.OfferRent, media.OfferBuy}

func (d TitleData) offers(kind string) []planning.Offer {
	var out []planning.Offer
	for _, o := range d.Detail.Offers {
		if o.Kind == kind {
			out = append(out, o)
		}
	}
	return out
}

func (d TitleData) genres() string {
	names := make([]string, 0, len(d.Detail.Title.Genres))
	for _, g := range d.Detail.Title.Genres {
		names = append(names, g.Name)
	}
	return strings.Join(names, ", ")
}

// onlyHidden reports whether the title only exists in folders for administrators, so
// that it counts as missing for everybody else.
func (d TitleData) onlyHidden() bool {
	if d.Detail.Owned || len(d.Files.Rows) == 0 {
		return false
	}
	return !slices.ContainsFunc(d.Files.Rows, func(r inventory.Row) bool { return !r.AdminOnly })
}

// ownedEpisodes returns how many episodes of a season are owned.
func (d TitleData) ownedEpisodes(season int) (int, bool) {
	if d.Library == nil || d.Library.Stat == nil {
		return 0, false
	}
	for _, sn := range d.Library.Stat.Seasons {
		if sn.Number == season {
			return sn.Episodes, true
		}
	}
	return 0, true
}

// hasGap reports whether released episodes of a season are missing. Announced
// ones are not a gap.
func (d TitleData) hasGap(season int) bool {
	if d.Library == nil {
		return false
	}
	for _, f := range d.Library.Findings {
		if f.SeasonNumber != nil && *f.SeasonNumber == season {
			return true
		}
	}
	return false
}

// hideWhole is the choice to hide all of a title, or nil if nothing of it can be missing.
func (d TitleData) hideWhole() *HideChoice {
	v, s := d.Detail.Title, d.Library
	switch {
	case v.Kind == media.MediaSeries:
		return &HideChoice{hideRef(v.Kind, v.TMDBID, media.AllOf, media.AllOf), d.Layout.T.T("gaps.hideWhole")}
	case s.Series != "" || len(s.Findings) > 0:
		return &HideChoice{hideRef(v.Kind, v.TMDBID, media.AllOf, media.AllOf), d.Layout.T.T("gaps.hideMovie")}
	}
	return nil
}

func (d TitleData) wholeHidden() bool {
	return slices.ContainsFunc(d.Library.Hidden, func(v library.HiddenGap) bool { return v.Season == media.AllOf })
}

func seasonName(t *i18n.Translator, sn media.Season) string {
	if sn.Number == 0 {
		return t.T("title.specials")
	}
	return t.T("title.season", sn.Number)
}

// TitlesData is the model of the list of owned titles.
type TitlesData struct {
	Layout  Layout
	List    library.List
	Sources bool // a media server is configured
}

func (d TitlesData) url(kind string, page int) string {
	return link("/library", "q", d.List.Query.Query, "kind", kind, "page", number(page))
}

func (d TitlesData) cards() []TitleCard {
	out := make([]TitleCard, 0, len(d.List.Titles))
	for _, l := range d.List.Titles {
		c := TitleCard{Kind: l.Kind, ID: l.TMDBID, Name: l.Name, Year: yearText("", l.Year), Poster: l.Poster, Owned: true, State: l.State, Files: l.Files}
		if l.Files != nil && l.Files.Hidden {
			c.Owned, c.State = false, ""
			if c.Poster == "" {
				c.Poster = l.Files.Poster
			}
		}
		out = append(out, c)
	}
	return out
}

// StartData is the model of the start page.
type StartData struct {
	Layout     Layout
	Events     []planning.Event // the next days, own list only
	Watching   []planning.Entry
	Planned    int
	Configured bool
	Status     *StatusView // only for accounts that may see the library

	Suggested   []planning.Suggested
	ImportReady bool
	Review      int // groups of imported names to decide about
	Requests    int // wishes waiting for a decision of the viewer
	Decisions   int // new decisions about own wishes

	Live   StartLiveData
	Files  inventory.Totals // only for accounts that may see the library
	Found  acquisition.Improvements
	Gaps   int
	Wishes bool // the viewer may wish for something
}

// StartLiveData is the part of the start page that follows what is going on.
type StartLiveData struct {
	T       *i18n.Translator
	Board   chain.Board
	Outages []Outage
	Notes   []StartNote
	// Plain is set for people who only see how far their own wishes are.
	Plain bool
	// Loads is set if something can be loaded at all.
	Loads bool
}

// StartNote is something that waits for the viewer besides what is on its way.
type StartNote struct{ Href, Text string }

// Outage is something connected that does not answer.
type Outage struct {
	Name    string // of a service, or
	Folder  string
	Problem string
	Since   time.Time
	Href    string // where somebody can do something about it
}

// need is the permission for the page an outage leads to.
func (o Outage) reachable(ctx context.Context) bool {
	if o.Href == "/folders" {
		return Administrator(ctx)
	}
	return Can(ctx, domain.Settings)
}

type statusesKey struct{}

// WithStatuses attaches the own list of the viewer to a render context.
func WithStatuses(ctx context.Context, statuses map[string]domain.WatchStatus) context.Context {
	return context.WithValue(ctx, statusesKey{}, statuses)
}

func statusOf(ctx context.Context, kind string, id int64) domain.WatchStatus {
	statuses, _ := ctx.Value(statusesKey{}).(map[string]domain.WatchStatus)
	return statuses[media.Key(kind, id)]
}

// titleHref leads from a TMDB address to the page of the title.
func titleHref(ctx context.Context, address string) string {
	if target := Target(ctx, address); target.ID > 0 {
		return media.TitlePath(target.Kind, target.ID)
	}
	return address
}

// begun reports whether something is going on with a movie. What comes next stands there
// then, and a second search would only be in the way.
func (d TitleData) begun() bool {
	return d.Detail.Title.Kind == media.MediaMovie && slices.ContainsFunc(d.Progress.Chains, func(c chain.Chain) bool {
		return c.Step != chain.StepWanted && c.Step != chain.StepThere && c.Mood != chain.Idle
	})
}

// present reports whether the viewer knows that something of the title is there.
func (d TitleData) present() bool { return d.Detail.Owned || len(d.Files.Rows) > 0 }
