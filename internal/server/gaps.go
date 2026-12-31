package server

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/audit"
	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/web"
)

func gapsFeedback(q url.Values) web.Feedback {
	f := web.Feedback{}
	if code := q.Get("gaps"); slices.Contains(web.GapsDone, code) {
		f.Done = code
	} else if code = q.Get("gapsError"); slices.Contains(web.GapsErrors, code) {
		f.Error = code
	}
	return f
}

func (s *Server) handleHiddenGaps(w http.ResponseWriter, r *http.Request) {
	list, err := s.library.Hidden(r.Context(), auth.ActorFrom(r.Context()))
	if err != nil {
		s.log.Error("hidden gaps unavailable", "err", err)
		http.Error(w, s.translator(r).T("sources.storeError"), http.StatusInternalServerError)
		return
	}
	s.render(w, r, web.HiddenGaps(web.HiddenGapsData{Layout: s.layout(r, web.NavDashboard), Groups: web.GroupHidden(list), Total: len(list), Feedback: gapsFeedback(r.URL.Query())}))
}

var gapPages = regexp.MustCompile(`^/(gaps|gaps/hidden|releases(#found)?|title/(movie|series)/[0-9]+)$`)

// finishGaps leads back to the page somebody came from. Nothing else is accepted.
func (s *Server) finishGaps(w http.ResponseWriter, r *http.Request, fallback, done string, err error) {
	if errors.Is(err, domain.ErrForbidden) {
		http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
		return
	}
	back := r.PostForm.Get("back")
	if !gapPages.MatchString(back) {
		back = fallback
	}
	path, fragment, _ := strings.Cut(back, "#")
	q := url.Values{}
	if err != nil {
		code := "failed"
		switch {
		case errors.Is(err, errNothingChosen):
			code = "nothing"
		case errors.Is(err, library.ErrInvalid):
			code = "invalid"
		case errors.Is(err, domain.ErrNotFound):
			code = "gone"
		default:
			s.log.Error("hidden gaps could not be changed", "err", err)
		}
		noteOutcome(r, audit.Failed, code)
		q.Set("gapsError", code)
	} else {
		q.Set("gaps", done)
	}
	target := path + "?" + q.Encode()
	if fragment != "" {
		target += "#" + fragment
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

var errNothingChosen = errors.New("nothing was chosen")

func (s *Server) handleHideGaps(w http.ResponseWriter, r *http.Request) {
	ctx, actor := r.Context(), auth.ActorFrom(r.Context())
	var refs []library.GapRef
	err := errNothingChosen
	for _, text := range r.PostForm["gap"] {
		var ref library.GapRef
		if ref, err = library.ParseGapRef(text); err != nil {
			break
		}
		refs = append(refs, ref)
	}
	if err == nil {
		err = s.library.HideGaps(ctx, actor, refs, r.PostForm.Get("reason"))
	}
	done := "hidden"
	if err == nil {
		names := make([]string, 0, 10)
		for _, ref := range refs[:min(len(refs), 10)] {
			names = append(names, ref.String())
		}
		noteOutcome(r, audit.OK, strconv.Itoa(len(refs))+" "+strings.Join(names, " "))
		// An approved wish comes first, which is worth knowing right away.
		list, listErr := s.library.Hidden(ctx, actor)
		if listErr != nil {
			s.log.Error("hidden gaps unavailable", "err", listErr)
		}
		if slices.ContainsFunc(list, func(v library.HiddenGap) bool {
			return v.State == library.HiddenWished && slices.ContainsFunc(refs, func(ref library.GapRef) bool { return ref.Kind == v.Kind && ref.TMDBID == v.TMDBID })
		}) {
			done = "hiddenWished"
		}
	}
	s.finishGaps(w, r, "/gaps", done, err)
}

func (s *Server) handleShowGaps(w http.ResponseWriter, r *http.Request) {
	var ids []int64
	err := errNothingChosen
	for _, text := range r.PostForm["id"] {
		var id int64
		if id, err = strconv.ParseInt(text, 10, 64); err != nil {
			err = library.ErrInvalid
			break
		}
		ids = append(ids, id)
	}
	if err == nil {
		err = s.library.ShowGaps(r.Context(), auth.ActorFrom(r.Context()), ids)
	}
	if err == nil {
		noteOutcome(r, audit.OK, strconv.Itoa(len(ids)))
	}
	s.finishGaps(w, r, "/gaps/hidden", "shown", err)
}

func (s *Server) handleDismissFound(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		err = domain.ErrNotFound
	} else {
		err = s.acquire.DismissFound(r.Context(), auth.ActorFrom(r.Context()), id)
	}
	s.finishDownloads(w, r, "/releases", "turnedDown", "", err)
}

func (s *Server) handleSaveGapSearch(w http.ResponseWriter, r *http.Request) {
	on := r.PostForm.Get("enabled") == "1"
	n, err := strconv.Atoi(strings.TrimSpace(r.PostForm.Get("per_day")))
	if err != nil {
		err = acquisition.ErrInvalid
	} else {
		err = s.acquire.SetGaps(r.Context(), auth.ActorFrom(r.Context()), config.GapSettings{Enabled: on, PerDay: n})
	}
	noteOutcomeOf(r, err, "", "gap search "+onOff(on))
	s.finishDownloads(w, r, "/settings/downloads", "saved", "", err)
}
