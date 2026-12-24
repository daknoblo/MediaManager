package web

import (
	"strconv"
	"strings"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/history"
	"github.com/daknoblo/MediaManager/internal/i18n"
	"github.com/daknoblo/MediaManager/internal/importers"
	"github.com/daknoblo/MediaManager/internal/importers/table"
	"github.com/daknoblo/MediaManager/internal/media"
)

// HistoryData is the model of the page about the own history.
type HistoryData struct {
	Layout     Layout
	Overview   history.Overview
	List       history.Page[history.Seen]
	Configured bool
	Message    string // code of what was done
	Error      string // code of a problem
	Profiles   []string
	AskDates   bool
	Table      *table.ColumnsError // what its columns mean is asked
	From       string              // where the table is from
}

var historyMessages = map[string]bool{"applied": true, "discarded": true, "saved": true, "deleted": true, "nothingNew": true}

func (d HistoryData) message() string {
	if historyMessages[d.Message] {
		return d.Layout.T.T("history.done." + d.Message)
	}
	return ""
}

func (d HistoryData) url(kind string, page int) string {
	if kind != "" {
		kind = kindParam(kind)
	}
	n := ""
	if page > 1 {
		n = strconv.Itoa(page)
	}
	return link("/history", "q", d.List.Query, "kind", kind, "page", n) + "#watched"
}

// from is the service a table is from, as far as somebody has said it.
func (d HistoryData) from() string {
	if d.From != "" {
		return d.From
	}
	return "table"
}

// chosen reports whether a column is taken for a meaning so far.
func (d HistoryData) chosen(meaning string, column int) bool {
	at, ok := d.Table.Guess[meaning]
	return ok && at == column
}

// columnName names a column, also if the table does not.
func columnName(t *i18n.Translator, name string, at int) string {
	if name == "" {
		return t.T("import.columnNumber", at+1)
	}
	return name
}

// maxUploadText is the largest file in megabytes.
func maxUploadText() int { return importers.MaxBytes >> 20 }

// importTotal is how many names the open import and earlier ones have, and how
// many of them were looked up.
func importTotal(o history.Overview) (done, total int) {
	for _, n := range o.Counts.Titles {
		total += n
	}
	return total - o.Open, total
}

func seenText(t *i18n.Translator, s history.Seen) string {
	if s.Title.Kind == media.MediaMovie {
		if s.Times > 1 {
			return t.T("history.times", s.Times)
		}
		return ""
	}
	return plural(t, "history.episodes", s.Units)
}

// plural picks the text for one or several.
// Plural picks the text for a number.
func Plural(t *i18n.Translator, key string, n int) string { return plural(t, key, n) }

func plural(t *i18n.Translator, key string, n int) string {
	if n == 1 {
		return t.T(key + ".one")
	}
	return t.T(key, n)
}

func period(t *i18n.Translator, first, last string) string {
	if first == last {
		return shortDate(t, last)
	}
	return shortDate(t, first) + " – " + shortDate(t, last)
}

// shortDate renders an ISO date without its weekday.
func shortDate(t *i18n.Translator, iso string) string {
	if iso == "" {
		return t.T("history.unknownDate")
	}
	return fullDate(t, iso)
}

// ReviewData is the model of the list of names to decide about.
type ReviewData struct {
	Layout  Layout
	List    history.Page[history.Group]
	Split   bool
	Changed int
}

func (d ReviewData) url(page int, split bool) string {
	n, s := "", ""
	if page > 1 {
		n = strconv.Itoa(page)
	}
	if split {
		s = "1"
	}
	return link("/history/review", "page", n, "split", s)
}

// groupKey lists the names of a card for the form.
func groupKey(g history.Group) string {
	ids := make([]string, 0, len(g.Names))
	for _, n := range g.Names {
		ids = append(ids, strconv.FormatInt(n.ID, 10))
	}
	return strings.Join(ids, ",")
}

func groupTitle(g history.Group) string {
	name := g.Names[0].Name
	if len(g.Names) == 1 {
		return name
	}
	first, _, _ := strings.Cut(name, ":")
	return first
}

func pickName(g history.Group) string { return "pick-" + strconv.FormatInt(g.Names[0].ID, 10) }

// chosen reports whether a candidate is preselected.
func chosen(g history.Group, c history.Candidate) bool {
	likely, ok := g.Likely()
	return ok && likely.Kind == c.Kind && likely.TMDBID == c.TMDBID
}

// TitleChoice names a title in forms.
func TitleChoice(kind string, id int64) string {
	return kindParam(kind) + ":" + strconv.FormatInt(id, 10)
}

// ReviewSearchData is the model of the search for one imported name.
type ReviewSearchData struct {
	Layout      Layout
	Name        history.ImportTitle
	Query       string
	Results     []history.Candidate
	All         string // other names the choice also counts for
	FromMatches bool
	Error       string
}

func (d ReviewSearchData) card() string {
	if d.All != "" {
		return d.All
	}
	return strconv.FormatInt(d.Name.ID, 10)
}

func (d ReviewSearchData) back() string {
	if d.FromMatches {
		return "/history/matches"
	}
	return "/history/review"
}

func searchURL(id int64, all, query string, fromMatches bool) string {
	back := ""
	if fromMatches {
		back = "matches"
	}
	return link("/history/review/"+strconv.FormatInt(id, 10), "all", all, "q", query, "back", back)
}

// MatchesData is the model of the list of recognized names.
type MatchesData struct {
	Layout  Layout
	List    history.Page[history.ImportTitle]
	Changed int
}

func (d MatchesData) url(page int) string {
	n := ""
	if page > 1 {
		n = strconv.Itoa(page)
	}
	return link("/history/matches", "q", d.List.Query, "page", n)
}

func confidenceText(t *i18n.Translator, m history.ImportTitle) string {
	switch {
	case m.Decided:
		return t.T("review.decided")
	case m.Confidence >= 0.95:
		return t.T("review.certain")
	default:
		return t.T("review.probable")
	}
}

// ServerLinkData is the model of the page that links a person with accounts of
// media servers.
type ServerLinkData struct {
	Layout  Layout
	User    domain.User
	Servers []history.ServerAccounts
	Links   []history.ServerLink
	Error   bool
}

func (d ServerLinkData) linked(source string) string {
	for _, l := range d.Links {
		if l.SourceID == source {
			return l.External
		}
	}
	return ""
}

// suggestedAccount returns the account with the same name as the person. It is
// only proposed, never chosen.
func (d ServerLinkData) suggestedAccount(s history.ServerAccounts) string {
	local, _, _ := strings.Cut(d.User.Email, "@")
	for _, a := range s.Accounts {
		if strings.EqualFold(a.Name, d.User.Name) || strings.EqualFold(a.Name, local) {
			return a.Name
		}
	}
	return ""
}
