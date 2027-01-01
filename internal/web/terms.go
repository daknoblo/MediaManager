package web

import (
	"slices"
	"strings"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/i18n"
)

// names are the suggestions to show: those of the title, and those somebody has asked for.
func (d ReleaseData) names() []string {
	if d.Names.Asked == "tmdb" && !d.Names.Problem {
		return d.Names.List // has the others as well
	}
	out := slices.Clone(d.Names.List)
	for _, v := range d.Result.Terms.Suggested {
		if !slices.ContainsFunc(out, func(o string) bool { return strings.EqualFold(o, v) }) {
			out = append(out, v)
		}
	}
	return out
}

// askedText says what the indexers were asked for.
func askedText(t *i18n.Translator, q acquisition.Search) string {
	byID := slices.ContainsFunc(q.Report, func(s acquisition.SearchStep) bool { return s.ByID })
	switch names := strings.Join(q.Asked, " · "); {
	case len(q.Asked) == 0 && byID:
		return t.T("term.asked.id")
	case len(q.Asked) == 0:
		return t.T("term.asked.nobody")
	case byID:
		return t.T("term.asked.both", names)
	default:
		return t.T("term.asked.name", names)
	}
}
