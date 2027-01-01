package server

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/daknoblo/MediaManager/internal/audit"
	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/clearing"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/web"
)

func (s *Server) handleCleanup(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ask := clearing.Query{Sort: q.Get("sort"), Kept: q.Get("kept") == "1", Page: pageNumber(q)}
	if kind := q.Get("kind"); kind != "" {
		ask.Kind = mediaKind(kind)
	}
	if slices.Contains(clearing.Reasons, q.Get("reason")) {
		ask.Reason = q.Get("reason")
	}
	if n, err := strconv.ParseFloat(strings.Replace(strings.TrimSpace(q.Get("min")), ",", ".", 1), 64); err == nil && n > 0 && n < 1e6 {
		ask.Least = int64(n * 1e9)
	}
	list, err := s.clearing.List(r.Context(), auth.ActorFrom(r.Context()), ask)
	if err != nil {
		s.intakeFailed(w, r, err)
		return
	}
	s.render(w, r, web.Cleanup(web.CleanupData{Layout: s.layout(r, web.NavCleanup), List: list, Feedback: intakeFeedback(q)}))
}

func targetsOf(list []string) ([]clearing.Target, error) {
	if len(list) > 200 {
		return nil, clearing.ErrTooMany
	}
	var out []clearing.Target
	for _, v := range list {
		t, err := clearing.ParseTarget(v)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

// handleKeepTitles has titles never suggested for deletion again, or takes that back.
func (s *Server) handleKeepTitles(w http.ResponseWriter, r *http.Request) {
	f := r.PostForm
	chosen := f["title"]
	if only := f.Get("only"); only != "" {
		chosen = []string{only} // the button of one line, whatever is ticked elsewhere
	}
	keep := f.Get("keep") != "0"
	targets, err := targetsOf(chosen)
	if err == nil {
		err = s.clearing.Keep(r.Context(), auth.ActorFrom(r.Context()), targets, keep)
	}
	done := "keeps"
	if !keep {
		done = "released"
	}
	back := safeReturnPath(r)
	if back == "/" {
		back = "/cleanup"
	}
	s.finishIntake(w, r, back, done, err)
}

// handlePreviewTitles shows what deleting whole titles would do. Nothing is deleted here.
func (s *Server) handlePreviewTitles(w http.ResponseWriter, r *http.Request) {
	targets, err := targetsOf(r.PostForm["title"])
	var plan domain.Plan
	if err == nil {
		plan, _, err = s.clearing.Preview(r.Context(), auth.ActorFrom(r.Context()), targets)
	}
	if err != nil {
		s.intakeFailed(w, r, err)
		return
	}
	noteOutcome(r, audit.Preview, "plan "+plan.ID)
	s.finishIntake(w, r, "/plans/"+plan.ID, "", nil)
}

// handleDeleteTitles carries out such a plan once the person has confirmed it.
func (s *Server) handleDeleteTitles(w http.ResponseWriter, r *http.Request) {
	id, f := planID(r), r.PostForm
	reason, err := s.clearing.Confirm(r.Context(), auth.ActorFrom(r.Context()), id, f.Get("typed"), s.translator(r).T("cleanup.hiddenNote"), f.Get("hide") == "1")
	done := "started"
	if err == nil && reason != "" {
		noteOutcome(r, audit.Preview, reason)
		done = "preview"
	}
	s.finishIntake(w, r, "/plans/"+id, done, err)
}

// removal is what the page of a title offers to people who may delete.
func (s *Server) removal(ctx context.Context, actor domain.Actor, kind string, id int64) web.TitleRemoval {
	out := web.TitleRemoval{Target: clearing.Target{Kind: kind, TMDBID: id, Season: media.AllOf}}
	if s.clearing == nil || !actor.Can(domain.Delete) || !actor.Can(domain.LibraryView) {
		return out
	}
	var err error
	if out.Kept, err = s.clearing.Kept(ctx, kind, id); err != nil {
		s.log.Error("whether a title is to stay is unknown", "err", err)
		return out
	}
	out.Allowed = true
	return out
}
