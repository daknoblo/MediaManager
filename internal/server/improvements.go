package server

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/web"
)

// improvementsPage is the list of one purpose.
func improvementsPage(purpose domain.Purpose) string {
	if purpose == domain.PurposeBetter {
		return "/improvements?show=better"
	}
	return "/improvements"
}

func purposeShown(value string) domain.Purpose {
	if value == string(domain.PurposeBetter) {
		return domain.PurposeBetter
	}
	return domain.PurposeSmaller
}

func (s *Server) handleImprovements(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	d := web.ImprovementsData{Purpose: purposeShown(q.Get("show")), Page: pageNumber(q), Feedback: downloadsFeedback(q)}
	var err error
	if d.State, err = s.acquire.Improvements(r.Context(), auth.ActorFrom(r.Context())); err != nil {
		s.downloadsFailed(w, r, err)
		return
	}
	if q.Get("show") == "" && d.State.Smaller == 0 && d.State.Better > 0 {
		d.Purpose = domain.PurposeBetter
	}
	d.Layout = s.layout(r, web.NavImprovements)
	s.render(w, r, web.Improvements(d))
}

func (s *Server) handleDismissImprovement(w http.ResponseWriter, r *http.Request) {
	f := r.PostForm
	kind := mediaKind(f.Get("kind"))
	id, err := strconv.ParseInt(f.Get("id"), 10, 64)
	season, seasonErr := strconv.Atoi(f.Get("season"))
	if kind == "" || err != nil || seasonErr != nil {
		err = acquisition.ErrInvalid
	} else {
		err = s.acquire.Dismiss(r.Context(), auth.ActorFrom(r.Context()), kind, id, season)
	}
	s.finishDownloads(w, r, improvementsPage(purposeShown(f.Get("show"))), "hidden", "", err)
}

func (s *Server) handleSaveSurvey(w http.ResponseWriter, r *http.Request) {
	n, err := strconv.Atoi(strings.TrimSpace(r.PostForm.Get("per_day")))
	if err != nil {
		err = acquisition.ErrInvalid
	} else {
		err = s.acquire.SetSurvey(r.Context(), auth.ActorFrom(r.Context()), config.SurveySettings{Enabled: r.PostForm.Get("enabled") == "1", PerDay: n})
	}
	noteOutcomeOf(r, err, "", "survey "+onOff(r.PostForm.Get("enabled") == "1"))
	s.finishDownloads(w, r, "/settings/downloads", "saved", "", err)
}

func onOff(v bool) string {
	if v {
		return "on"
	}
	return "off"
}
