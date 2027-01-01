package server

import (
	"errors"
	"net/http"

	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/finder"
	"github.com/daknoblo/MediaManager/internal/planning"
	"github.com/daknoblo/MediaManager/internal/web"
)

// How many titles the search shows.
const (
	suggestedOwn       = 7
	suggestedElsewhere = 6
	foundOwn           = 50
	foundElsewhere     = 20
)

// handleSearch is the page with all results. It also works without scripts.
func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	d := s.searchOwn(r, foundOwn)
	d.Layout = s.layout(r, "")
	d.Layout.Query = d.Text
	if d.Text != "" && !d.Failed {
		s.searchElsewhere(r, &d, foundOwn, foundElsewhere)
	}
	s.render(w, s.withWished(r), web.Search(d))
}

// handlePartialSearch suggests what is known here while somebody types.
func (s *Server) handlePartialSearch(w http.ResponseWriter, r *http.Request) {
	s.renderFragment(w, r, web.SearchOwn(s.searchOwn(r, suggestedOwn)))
}

// handlePartialSearchMore adds what TMDB knows, once somebody pauses.
func (s *Server) handlePartialSearchMore(w http.ResponseWriter, r *http.Request) {
	d := s.searchOwn(r, suggestedOwn)
	if !d.Failed && finder.Worth(d.Text) {
		s.searchElsewhere(r, &d, suggestedOwn, suggestedElsewhere)
	}
	s.renderFragment(w, r, web.SearchMore(d))
}

func (s *Server) searchOwn(r *http.Request, limit int) web.SearchData {
	d := web.SearchData{Layout: s.plainLayout(r), Loading: s.searchable(r)}
	var err error
	d.Own, err = s.finder.Own(r.Context(), auth.ActorFrom(r.Context()), r.URL.Query().Get("q"), limit)
	d.Text = d.Own.Query.Text
	if err != nil {
		d.Failed = true
		if r.Context().Err() == nil {
			s.log.Error("search failed", "err", err)
		}
	}
	return d
}

func (s *Server) searchElsewhere(r *http.Request, d *web.SearchData, own, limit int) {
	var err error
	d.Asked = true
	d.More, err = s.finder.Elsewhere(r.Context(), auth.ActorFrom(r.Context()), d.Text, own, limit)
	switch {
	case err == nil, errors.Is(err, planning.ErrInvalid):
	case errors.Is(err, domain.ErrForbidden), errors.Is(err, planning.ErrNotConfigured):
		d.Problem = "off"
	case errors.Is(err, planning.ErrBusy):
		d.Problem = "busy"
	default:
		d.Problem = "offline"
		if r.Context().Err() == nil {
			s.log.Warn("TMDB could not be searched", "problem", "no answer")
		}
	}
}
