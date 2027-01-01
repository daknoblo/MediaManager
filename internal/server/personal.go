package server

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/planning"
	"github.com/daknoblo/MediaManager/internal/web"
	"github.com/daknoblo/MediaManager/internal/wishes"
)

// personalSuggestions loads the own suggestions as the address asks for them.
func (s *Server) personalSuggestions(r *http.Request) (web.ForYouData, error) {
	q := r.URL.Query()
	d := web.ForYouData{T: s.translator(r), Configured: s.planning.Configured(), Region: s.planning.Region(), Dismissed: q.Get("dismissed")}
	if _, _, ok := titleChoice(d.Dismissed); !ok || d.Dismissed == "ignore" {
		d.Dismissed = ""
	}
	var err error
	d.List, err = s.planning.Suggested(r.Context(), auth.ActorFrom(r.Context()), planning.SuggestionQuery{Kind: mediaKind(q.Get("kind")), Scope: q.Get("scope")})
	return d, err
}

func (s *Server) handlePartialForYou(w http.ResponseWriter, r *http.Request) {
	d, err := s.personalSuggestions(r)
	if err != nil {
		s.planningFailed(w, r, err)
		return
	}
	s.renderPartial(w, s.withWished(r), web.ForYou(d))
}

func (s *Server) handleDismiss(w http.ResponseWriter, r *http.Request) {
	ctx, actor := r.Context(), auth.ActorFrom(r.Context())
	if r.PostForm.Get("all") == "1" {
		if err := s.planning.AllowDismissed(ctx, actor); err != nil {
			s.planningFailed(w, r, err)
			return
		}
		http.Redirect(w, r, "/suggestions", http.StatusSeeOther)
		return
	}
	kind := mediaKind(r.PostForm.Get("kind"))
	id, _ := strconv.ParseInt(r.PostForm.Get("id"), 10, 64)
	undo := r.PostForm.Get("undo") == "1"
	if err := s.planning.Dismiss(ctx, actor, kind, id, !undo); err != nil {
		s.planningFailed(w, r, err)
		return
	}
	if isHTMX(r) && !undo {
		s.renderFragment(w, r, web.DismissedCard(s.translator(r), kind, id))
		return
	}
	target, _ := url.Parse(safeReturnPath(r))
	q := target.Query()
	q.Del("dismissed")
	if !undo {
		q.Set("dismissed", web.TitleChoice(kind, id))
	}
	target.RawQuery = q.Encode()
	http.Redirect(w, r, target.String(), http.StatusSeeOther)
}

// handleAIConsent lets people decide for themselves whether titles they watched
// go to a language model.
func (s *Server) handleAIConsent(w http.ResponseWriter, r *http.Request) {
	allow := r.PostForm.Get("allow") == "1"
	err := s.planning.AllowAI(r.Context(), auth.ActorFrom(r.Context()), allow, r.PostForm.Get("service"))
	if err != nil && !errors.Is(err, planning.ErrServiceChanged) {
		s.planningFailed(w, r, err)
		return
	}
	if err != nil {
		// The page shows the service that is used now and asks again.
		noteOutcome(r, outcomeOf(http.StatusConflict), "serviceChanged")
	} else if allow {
		noteOutcome(r, outcomeOf(http.StatusOK), "given")
	} else {
		noteOutcome(r, outcomeOf(http.StatusOK), "withdrawn")
	}
	target := "/suggestions#ai"
	if safeReturnPath(r) == "/profile" {
		target = "/profile?done=1"
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) handleRate(w http.ResponseWriter, r *http.Request) {
	kind := mediaKind(r.PostForm.Get("kind"))
	id, _ := strconv.ParseInt(r.PostForm.Get("id"), 10, 64)
	value, err := strconv.Atoi(r.PostForm.Get("rating"))
	rating := domain.Rating(value)
	if err != nil {
		err = planning.ErrInvalid
	} else {
		err = s.planning.Rate(r.Context(), auth.ActorFrom(r.Context()), kind, id, rating)
	}
	if !isHTMX(r) {
		if err != nil {
			s.planningFailed(w, r, err)
			return
		}
		redirectBack(w, r)
		return
	}
	t := s.translator(r)
	if err != nil {
		key, code := s.planningError(r, err)
		noteOutcome(r, outcomeOf(code), "")
		s.renderFragment(w, r, web.FailedChange(t, t.T(key)))
		return
	}
	s.renderFragment(w, r, web.RatingButtons(t, kind, id, rating))
}

func (s *Server) handleCheck(w http.ResponseWriter, r *http.Request) {
	check, err := s.planning.CheckSubscriptions(r.Context(), auth.ActorFrom(r.Context()))
	if err != nil {
		s.planningFailed(w, r, err)
		return
	}
	s.render(w, r, web.Check(web.CheckData{Layout: s.layout(r, web.NavCheck), Check: check, Configured: s.planning.Configured(), Open: r.URL.Query().Get("provider")}))
}

// wishErrors maps the reasons a wish is refused to codes for display.
var wishErrors = []struct {
	err  error
	code string
}{
	{wishes.ErrOwned, "owned"},
	{domain.ErrDuplicate, "duplicate"},
	{wishes.ErrListFull, "full"},
	{wishes.ErrCollect, "collect"},
	{wishes.ErrInvalid, "invalid"},
	{domain.ErrNotFound, "gone"},
	{planning.ErrNotFound, "gone"},
	{planning.ErrNotConfigured, "notConfigured"},
	{planning.ErrBusy, "busy"},
}

func (s *Server) wishCode(r *http.Request, err error) string {
	for _, known := range wishErrors {
		if errors.Is(err, known.err) {
			return known.code
		}
	}
	if r.Context().Err() == nil {
		s.log.Error("wish failed", "err", err)
	}
	return "failed"
}

func (s *Server) finishWish(w http.ResponseWriter, r *http.Request, target, done string, err error) {
	if errors.Is(err, domain.ErrForbidden) {
		http.Error(w, s.translator(r).T("notice.forbidden.message"), http.StatusForbidden)
		return
	}
	u, _ := url.Parse(target)
	q := u.Query()
	if err == nil {
		q.Set("wish", done)
	} else {
		code := s.wishCode(r, err)
		status := http.StatusBadRequest
		if code == "failed" {
			status = http.StatusInternalServerError
		}
		if code != "collect" { // the decision itself was saved
			noteOutcome(r, outcomeOf(status), code)
		}
		q.Set("wish-error", code)
	}
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusSeeOther)
}

// wishNotice reads the outcome of the last change from the address.
func wishNotice(q url.Values) web.WishNotice {
	n := web.WishNotice{}
	switch done := q.Get("wish"); done {
	case "created", "withdrawn", "decided":
		n.Done = done
	}
	if code := q.Get("wish-error"); code != "" {
		n.Error = "failed"
		for _, known := range wishErrors {
			if known.code == code {
				n.Error = code
			}
		}
	}
	return n
}

func (s *Server) handleWishes(w http.ResponseWriter, r *http.Request) {
	ctx, actor, q := r.Context(), auth.ActorFrom(r.Context()), r.URL.Query()
	d := web.WishesData{Layout: s.layout(r, web.NavWishes), Notice: wishNotice(q), State: domain.WishOpen}
	var err error
	if d.Mine, err = s.wishes.Mine(ctx, actor); err == nil && actor.Can(domain.WishApprove) {
		if state := domain.WishState(q.Get("state")); state == domain.WishApproved || state == domain.WishRejected || state == domain.WishFulfilled {
			d.State = state
		}
		d.Requests, err = s.wishes.Requests(ctx, actor, d.State)
		if err == nil && actor.Can(domain.LibraryView) {
			d.Hidden, err = s.library.Hidden(ctx, actor)
		}
	}
	d.Chains = s.chains(r)
	if err != nil {
		s.log.Error("wishes unavailable", "err", err)
		http.Error(w, s.translator(r).T("sources.storeError"), http.StatusInternalServerError)
		return
	}
	s.render(w, r, web.Wishes(d))
	if err := s.wishes.MarkSeen(ctx, actor, d.Mine); err != nil {
		s.log.Error("wishes could not be marked as seen", "err", err)
	}
}

// withWished lets cards offer a wish, or say that there is one.
func (s *Server) withWished(r *http.Request) *http.Request {
	actor := auth.ActorFrom(r.Context())
	if !actor.Can(domain.Wish) {
		return r
	}
	keys, err := s.wishes.Active(r.Context(), actor)
	if err != nil {
		s.log.Error("own wishes unavailable", "err", err)
		return r
	}
	return r.WithContext(web.WithWished(r.Context(), keys))
}

func (s *Server) handleCreateWish(w http.ResponseWriter, r *http.Request) {
	kind := mediaKind(r.PostForm.Get("kind"))
	id, _ := strconv.ParseInt(r.PostForm.Get("id"), 10, 64)
	season, err := strconv.Atoi(r.PostForm.Get("season"))
	if r.PostForm.Get("season") == "" {
		season, err = 0, nil
	}
	if err != nil || kind == "" || id <= 0 {
		http.Error(w, s.translator(r).T("planning.invalid"), http.StatusBadRequest)
		return
	}
	err = s.wishes.Create(r.Context(), auth.ActorFrom(r.Context()), kind, id, season, r.PostForm.Get("note"))
	if isHTMX(r) && !errors.Is(err, domain.ErrForbidden) {
		// A card shows the answer in place of the button.
		t := s.translator(r)
		if err == nil || errors.Is(err, domain.ErrDuplicate) {
			s.renderFragment(w, r, web.Wished(t, kind, id))
			return
		}
		code := s.wishCode(r, err)
		noteOutcome(r, outcomeOf(http.StatusBadRequest), code)
		s.renderFragment(w, r, web.FailedChange(t, t.T("wish.error."+code)))
		return
	}
	s.finishWish(w, r, media.TitlePath(kind, id), "created", err)
}

func (s *Server) handleWithdrawWish(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err == nil {
		err = s.wishes.Withdraw(r.Context(), auth.ActorFrom(r.Context()), id)
	}
	target := "/wishes"
	if back := safeReturnPath(r); strings.HasPrefix(back, "/title/") {
		target = back
	}
	s.finishWish(w, r, target, "withdrawn", err)
}

func (s *Server) handleDecideWish(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	decision := r.PostForm.Get("decision")
	if err == nil && decision != "approve" && decision != "reject" {
		err = wishes.ErrInvalid
	}
	if err == nil {
		err = s.wishes.Decide(r.Context(), auth.ActorFrom(r.Context()), id, decision == "approve", r.PostForm.Get("answer"), r.PostForm.Get("collect") == "1")
		if err == nil || errors.Is(err, wishes.ErrCollect) {
			noteOutcome(r, outcomeOf(http.StatusOK), decision)
			if decision == "approve" && r.PostForm.Get("collect") == "1" {
				s.sched.Recompute() // the virtual collection counts as a gap
			}
		}
	}
	target := "/wishes"
	if state := r.PostForm.Get("state"); state == string(domain.WishApproved) || state == string(domain.WishRejected) {
		target += "?state=" + state
	}
	s.finishWish(w, r, target, "decided", err)
}

// recommendedRate is how many requests per second new installations start with.
var recommendedRate = config.Defaults().Scan.TMDBRateLimitRPS

// germanRegions are the regions that fit a German interface.
var germanRegions = map[string]bool{"DE": true, "AT": true, "CH": true, "LI": true, "LU": true}

// regionHint tells administrators when offers and dates of another country are
// shown. Older installations keep the region they were created with.
func regionHint(settings config.Settings, locale string) *web.RegionHint {
	region := settings.TMDB.Region
	if locale != config.LocaleDE || germanRegions[region] || (region != "" && region == settings.TMDB.RegionConfirmed) {
		return nil
	}
	h := &web.RegionHint{Region: region, Suggested: "DE", Rate: settings.Scan.TMDBRateLimitRPS}
	if h.Rate < recommendedRate {
		h.SuggestedRate = recommendedRate
	}
	return h
}

func (s *Server) regionChanged(r *http.Request) {
	if err := s.planning.RegionChanged(r.Context()); err != nil {
		s.log.Error("offers of the new region are not requested yet", "err", err)
	}
}

func (s *Server) handleRegion(w http.ResponseWriter, r *http.Request) {
	choice := r.PostForm.Get("choice")
	hint := regionHint(s.cfg.Get(), s.locale(r))
	if choice != "apply" && choice != "keep" {
		http.Error(w, s.translator(r).T("planning.invalid"), http.StatusBadRequest)
		return
	}
	if hint != nil {
		if _, err := s.cfg.UpdateGlobals(func(current *config.Settings) error {
			if choice == "keep" {
				current.TMDB.RegionConfirmed = current.TMDB.Region
				return nil
			}
			current.TMDB.Region, current.TMDB.RegionConfirmed = hint.Suggested, ""
			if hint.SuggestedRate > 0 {
				current.Scan.TMDBRateLimitRPS = hint.SuggestedRate
			}
			return nil
		}); err != nil {
			s.log.Error("region could not be saved", "err", err)
			http.Error(w, s.translator(r).T("sources.storeError"), http.StatusInternalServerError)
			return
		}
		if choice == "apply" {
			s.sched.Recompute()
			s.suggest.Invalidate()
			s.regionChanged(r)
		}
	}
	redirectBack(w, r)
}
