package web

import (
	"slices"
	"strconv"
	"time"

	"github.com/daknoblo/MediaManager/internal/clearing"
	"github.com/daknoblo/MediaManager/internal/i18n"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/media"
)

// CleanupData is the model of the list of titles that might go.
type CleanupData struct {
	Layout   Layout
	List     clearing.List
	Feedback Feedback
}

func (d CleanupData) min() string {
	if d.List.Query.Least <= 0 {
		return ""
	}
	return strconv.FormatFloat(float64(d.List.Query.Least)/1e9, 'f', -1, 64)
}

// address is the page with one thing changed.
func (d CleanupData) address(change func(*clearing.Query)) string {
	q := d.List.Query
	q.Page = 1
	change(&q)
	kept, page, kind := "", "", ""
	if q.Kept {
		kept = "1"
	}
	if q.Page > 1 {
		page = strconv.Itoa(q.Page)
	}
	if q.Kind != "" {
		kind = formKind(q.Kind)
	}
	sort := q.Sort
	if sort == clearing.SortSize {
		sort = ""
	}
	return link("/cleanup", "kind", kind, "reason", q.Reason, "min", d.min(), "sort", sort, "kept", kept, "page", page)
}

func formKind(kind string) string {
	if kind == media.MediaSeries {
		return "tv"
	}
	return kind
}

// cleanupReason explains why a title is in the list, with what it rests on.
func cleanupReason(t *i18n.Translator, v clearing.Suggestion, reason string) string {
	switch reason {
	case clearing.ReasonSeen:
		return t.T("cleanup.why.seen", shortDate(t, v.Seen))
	case clearing.ReasonNever:
		return t.T("cleanup.why.never", fullDate(t, v.Since.Format(time.DateOnly)))
	case clearing.ReasonAbandoned:
		if v.Of > 0 && v.Seen != "" {
			return t.T("cleanup.why.abandoned", min(v.Units, v.Of), v.Of, shortDate(t, v.Seen))
		}
		return t.T("cleanup.why.dropped")
	case clearing.ReasonBad:
		if v.Dislike {
			return t.T("cleanup.why.dislike")
		}
		return t.T("cleanup.why.bad", ratingText(v.Rating))
	default:
		return t.T("cleanup.why.large")
	}
}

// TitleRemoval is what the page of a title offers to people who may delete.
type TitleRemoval struct {
	clearing.Target
	Allowed bool
	Kept    bool // it is never suggested
}

// seasonsThere returns the seasons the library has files of.
func seasonsThere(files inventory.TitleFiles) []int {
	var out []int
	for _, r := range files.Rows {
		if r.Role.Library() && r.Name.Kind.Main() && r.TitleKind == media.MediaSeries && !slices.Contains(out, r.Season) {
			out = append(out, r.Season)
		}
	}
	slices.Sort(out)
	return out
}

func inLibrary(files inventory.TitleFiles) bool {
	return slices.ContainsFunc(files.Rows, func(r inventory.Row) bool { return r.Role.Library() && r.Name.Kind.Main() })
}

// removalName names a title or season of a plan.
func removalName(t *i18n.Translator, v clearing.Title) string {
	out := v.Name
	if v.Year > 0 {
		out += " (" + strconv.Itoa(v.Year) + ")"
	}
	if v.Season != media.AllOf {
		out += " · " + seasonText(t, v.Season)
	}
	return out
}

func seasonText(t *i18n.Translator, n int) string {
	if n == 0 {
		return t.T("cleanup.specials")
	}
	return t.T("cleanup.season", n)
}

func removalHides(r clearing.Removal) bool {
	return slices.ContainsFunc(r.Titles, func(v clearing.Title) bool { return v.Hidable })
}

func removalTotal(r clearing.Removal) (files int, bytes int64) {
	for _, v := range r.Titles {
		files += v.Files
		bytes += v.Bytes
	}
	return files, bytes
}
