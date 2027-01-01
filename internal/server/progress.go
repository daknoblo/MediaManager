package server

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strconv"

	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/chain"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/web"
)

// chains returns what is going on, as far as the viewer may know. Pages work without it.
func (s *Server) chains(r *http.Request) []chain.Chain {
	if s.chain == nil {
		return nil
	}
	list, err := s.chain.All(r.Context(), auth.ActorFrom(r.Context()))
	if err != nil && r.Context().Err() == nil {
		s.log.Error("progress unavailable", "err", err)
	}
	return list
}

// withChains lets lists of gaps show what somebody has begun already.
func (s *Server) withChains(r *http.Request) *http.Request {
	return r.WithContext(web.WithChains(r.Context(), s.chains(r)))
}

func (s *Server) changing(r *http.Request) *http.Request {
	return r.WithContext(web.WithMutationEpoch(r.Context(), s.cfg.Gate().Token()))
}

func (s *Server) handleProgress(w http.ResponseWriter, r *http.Request) {
	d := web.ProgressData{Layout: s.layout(r, web.NavProgress), Board: s.chain.Divide(s.chains(r)), Feedback: downloadsFeedback(r.URL.Query())}
	s.render(w, r, web.Progress(d))
}

func (s *Server) handlePartialProgress(w http.ResponseWriter, r *http.Request) {
	r = s.changing(r)
	s.renderPartialPlain(w, r, web.ProgressLive(web.ProgressData{Layout: s.plainLayout(r), Board: s.chain.Divide(s.chains(r))}))
}

// titleProgress is the part of the page of a title that follows what is going on.
func (s *Server) titleProgress(r *http.Request, kind string, id int64) (web.TitleProgressData, error) {
	d := web.TitleProgressData{T: s.translator(r), Kind: kind, ID: id, Search: s.searchable(r)}
	if s.chain == nil {
		return d, nil
	}
	var err error
	d.Chains, err = s.chain.Of(r.Context(), auth.ActorFrom(r.Context()), kind, id)
	return d, err
}

func (s *Server) handlePartialTitle(w http.ResponseWriter, r *http.Request) {
	kind := mediaKind(r.PathValue("kind"))
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if r.PathValue("kind") == "own" && err == nil && id > 0 {
		own, ownErr := s.files.OwnTitle(r.Context(), auth.ActorFrom(r.Context()), -id)
		if ownErr != nil {
			http.NotFound(w, r)
			return
		}
		kind, id = own.Kind, own.TMDBID
	} else if kind == "" || err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	r = s.changing(r)
	d, err := s.titleProgress(r, kind, id)
	if err != nil {
		s.planningFailed(w, r, err)
		return
	}
	if !d.Moving() {
		// It is over: files, gaps and history of the page have changed as well.
		w.Header().Set("HX-Refresh", "true")
	}
	s.renderPartialPlain(w, r, web.TitleProgress(d))
}

// outages lists what does not answer and concerns the viewer.
func (s *Server) outages(ctx context.Context, actor domain.Actor) []web.Outage {
	if !actor.Can(domain.LibraryView) {
		return nil
	}
	var out []web.Outage
	settings := s.cfg.Get()
	if s.acquire != nil {
		sab, indexers := s.acquire.Services()
		if sab.Configured && sab.Problem != "" {
			out = append(out, web.Outage{Name: "SABnzbd", Problem: sab.Problem, Since: sab.Since, Href: "/settings/downloads"})
		}
		if indexers.Configured && indexers.Problem != "" {
			out = append(out, web.Outage{Name: "Prowlarr", Problem: indexers.Problem, Since: indexers.Since, Href: "/settings/downloads"})
		}
	}
	if basis, err := s.library.DiagnosticBasis(ctx); err == nil {
		for _, src := range settings.Sources {
			for _, saved := range basis.Sources {
				if src.Enabled && src.Type != media.Virtual && saved.ID == src.ID && saved.Fingerprint == src.Fingerprint() && saved.Failed {
					out = append(out, web.Outage{Name: src.Name, Problem: domain.ProblemOffline, Since: diagnosticTime(saved.Attempted), Href: "/sources"})
				}
			}
		}
	}
	folders, err := s.files.Troubled(ctx, actor)
	if err != nil {
		s.log.Error("state of media folders unavailable", "err", err)
	}
	seen := map[string]bool{}
	for _, f := range folders {
		seen[f.Path] = true
		out = append(out, web.Outage{Folder: f.Path, Problem: f.Problem, Since: f.AttemptedAt, Href: "/folders"})
	}
	if s.sorting != nil {
		problems, err := s.sorting.Problems(ctx, actor)
		if err != nil {
			s.log.Error("state of download folders unavailable", "err", err)
		}
		for _, path := range slices.Sorted(maps.Keys(problems)) {
			if !seen[path] {
				out = append(out, web.Outage{Folder: path, Problem: problems[path], Href: "/folders"})
			}
		}
	}
	return out
}
