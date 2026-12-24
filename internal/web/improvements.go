package web

import (
	"slices"
	"strconv"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/i18n"
)

// ImprovementsData is the model of the page about smaller and better releases.
type ImprovementsData struct {
	Layout   Layout
	State    acquisition.Improvements
	Purpose  domain.Purpose // smaller or better
	Page     int
	Feedback Feedback
}

const improvementsPerPage = 25

func (d ImprovementsData) all() []acquisition.Improvement {
	return slices.DeleteFunc(slices.Clone(d.State.List), func(v acquisition.Improvement) bool { return v.Purpose != d.Purpose })
}

func (d ImprovementsData) pages() int {
	return max(1, (len(d.all())+improvementsPerPage-1)/improvementsPerPage)
}

func (d ImprovementsData) number() int { return max(1, min(d.Page, d.pages())) }

func (d ImprovementsData) rows() []acquisition.Improvement {
	all := d.all()
	from := (d.number() - 1) * improvementsPerPage
	return all[from:min(len(all), from+improvementsPerPage)]
}

func (d ImprovementsData) url(n int) string {
	at := "/improvements?page=" + strconv.Itoa(n)
	if d.Purpose == domain.PurposeBetter {
		at += "&show=better"
	}
	return at
}

func onOff(v bool) string {
	if v {
		return "on"
	}
	return "off"
}

// surveyText says how far the survey is today.
func surveyText(t *i18n.Translator, s acquisition.Improvements) string {
	text := t.T("survey.today", s.Today, s.PerDay)
	if !s.Last.IsZero() {
		text += " " + t.T("survey.last", FormatTimeValue(s.Last))
	}
	return text
}

// surveyPause says why nothing is looked for at the moment. That enough was done for a day
// is no trouble and stands beside it already.
func surveyPause(t *i18n.Translator, s acquisition.Improvements) string {
	switch s.Pause {
	case "", acquisition.PauseDone:
		return ""
	case acquisition.PauseSearches, acquisition.PauseLost, domain.ProblemReserve, domain.ProblemQuota:
		return t.T("survey.pause." + s.Pause)
	default:
		return t.T("rel.problem."+s.Pause) + " " + t.T("rel.goesOn")
	}
}
