package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"golang.org/x/time/rate"

	"github.com/daknoblo/MediaManager/internal/audit"
	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/web"
)

// Access connects sign-in, accounts and the audit log to the server. Without it
// every route that is not public is refused.
type Access struct {
	Gate  *auth.Gate
	Audit *audit.Log
}

// WithAccess installs authentication. Configure before serving requests.
func (s *Server) WithAccess(a *Access) *Server {
	s.access = a
	s.refusals = newRefusalLog()
	return s
}

// refusalLog keeps senders that are not signed in from flooding the log.
type refusalLog struct{ host, token, service, failed rate.Sometimes }

func newRefusalLog() *refusalLog {
	every := func() rate.Sometimes { return rate.Sometimes{First: 1, Interval: 10 * time.Second} }
	return &refusalLog{host: every(), token: every(), service: every(), failed: every()}
}

const accessSignOutURL = "/cdn-cgi/access/logout"

type auditNoteKey struct{}

// auditNote lets a handler refine what the guard records about its request.
type auditNote struct {
	recorded        bool // a service already wrote the entry
	outcome, detail string
}

// markAudited tells the guard that a service already recorded the operation.
func markAudited(r *http.Request) {
	if note, ok := r.Context().Value(auditNoteKey{}).(*auditNote); ok {
		note.recorded = true
	}
}

// noteOutcome reports a failure the response status does not show, such as a
// form rendered again with an error. The first report wins.
func noteOutcome(r *http.Request, outcome, detail string) {
	if note, ok := r.Context().Value(auditNoteKey{}).(*auditNote); ok && note.outcome == "" {
		note.outcome, note.detail = outcome, detail
	}
}

// guard authenticates and authorizes a request before its handler runs.
func (s *Server) guard(rt route) http.Handler {
	if rt.access == accessPublic {
		return rt.handler
	}
	next := s.admission(rt.handler)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.access == nil || s.access.Gate == nil {
			http.Error(w, "sign-in unavailable", http.StatusServiceUnavailable)
			return
		}
		session, err := s.access.Gate.Identify(r)
		if err != nil {
			s.refuse(w, r, err)
			return
		}
		user := session.User
		actor := domain.UserActor(user)
		var denied string
		switch {
		case user.Disabled:
			denied = "disabled"
		case user.Waiting():
			denied = "waiting"
		case rt.access == accessAdmin && !actor.Administrator():
			denied = "forbidden"
		case rt.access != accessMember && rt.access != accessAdmin && !user.Can(rt.access):
			denied = "forbidden"
		}
		if denied != "" {
			if r.Method == http.MethodPost {
				_ = r.ParseForm() // names the object of the rejected operation
			}
			s.record(r, actor, rt, audit.Rejected, denied)
			s.deny(w, r, user, denied)
			return
		}

		viewer := web.Viewer{User: user, Emergency: session.Emergency}
		if s.access.Gate.Mode == auth.ModeAccess && !session.Emergency {
			viewer.SignOutURL = accessSignOutURL
		}
		if user.Can(domain.Users) {
			if n, err := s.access.Gate.Accounts.Waiting(r.Context()); err == nil {
				viewer.Waiting = n
			}
		}
		if s.wishes != nil && (user.Can(domain.Wish) || user.Can(domain.WishApprove)) {
			if c, err := s.wishes.Counts(r.Context(), actor); err == nil {
				viewer.Wishes = c.Open + c.Unseen
			}
		}
		if s.sorting != nil && user.Can(domain.Sort) {
			if n, err := s.sorting.Waiting(r.Context(), actor); err == nil {
				viewer.Intake = n
			}
		}
		if s.sorting != nil && user.Can(domain.LibraryView) {
			viewer.Trial = r.URL.Path == "/intake/compare" || s.sorting.Trial(r.Context(), actor)
		}
		w.Header().Set("Cache-Control", "private, no-cache")
		note := &auditNote{}
		ctx := context.WithValue(r.Context(), auditNoteKey{}, note)
		ctx = auth.WithActor(web.WithViewer(ctx, viewer), actor)
		r = r.WithContext(ctx)
		if rt.action == "" {
			next.ServeHTTP(w, r)
			return
		}
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		if note.recorded {
			return
		}
		if note.outcome == "" {
			note.outcome = outcomeOf(rec.status)
		}
		s.record(r, actor, rt, note.outcome, note.detail)
	})
}

func outcomeOf(status int) string {
	switch {
	case status >= 500:
		return audit.Failed
	case status >= 400:
		return audit.Rejected
	default:
		return audit.OK
	}
}

// record writes an audit entry. Changes to personal lists are recorded without
// the title: the log says that somebody changed the own list, not how.
func (s *Server) record(r *http.Request, actor domain.Actor, rt route, outcome, detail string) {
	if rt.action == "" {
		return
	}
	e := audit.Event{Action: rt.action, Outcome: outcome, Detail: detail}
	switch {
	case r.PathValue("id") != "":
		e.ObjectType, e.ObjectID, _ = strings.Cut(rt.action, ".")
		e.ObjectID = r.PathValue("id")
	case r.PathValue("job") != "":
		e.ObjectType, e.ObjectID = "job", r.PathValue("job")
	case strings.HasPrefix(rt.action, "collection."):
		e.ObjectType, e.ObjectID = strings.ToLower(r.PostForm.Get("kind")), r.PostForm.Get("id")
	case rt.action == "settings.save":
		e.ObjectType, e.ObjectID = "section", web.SettingsTab(r.PostForm.Get("tab"))
	case rt.action == "data.reset":
		e.ObjectType, e.ObjectID = "scope", r.PostForm.Get("scope")
	}
	if len(e.ObjectID) > 100 {
		e.ObjectID = e.ObjectID[:100]
	}
	s.access.Audit.Record(r.Context(), actor, e)
}

// refuse answers requests whose sender could not be established.
func (s *Server) refuse(w http.ResponseWriter, r *http.Request, err error) {
	t := s.catalog.For(s.anonymousLocale(r))
	d := web.NoticeData{T: t, AssetVersion: s.assetVer}
	status := http.StatusUnauthorized
	var service *auth.ServiceTokenError
	switch {
	case errors.Is(err, auth.ErrNotConfigured):
		status = http.StatusServiceUnavailable
		d.Title, d.Message = t.T("install.title"), t.T("install.message")
		for _, name := range s.access.Gate.Problems {
			d.Items = append(d.Items, web.NoticeItem{Term: name, Text: t.T("install." + name)})
		}
		d.Hint = t.T("install.hint")
		d.Command = "docker exec mediamanager /app/mediamanager user login-link <email>"
	case errors.Is(err, auth.ErrHost):
		status = http.StatusMisdirectedRequest
		d.Title, d.Message = t.T("notice.host.title"), t.T("notice.host.message")
		s.refusals.host.Do(func() {
			s.log.Warn("request with unexpected host refused", "host", r.Host[:min(len(r.Host), 255)])
		})
	case errors.As(err, &service):
		status = http.StatusForbidden
		d.Title, d.Message = t.T("notice.service.title"), t.T("notice.service.message")
		s.refusals.service.Do(func() { s.log.Warn("service token refused on the web interface") })
		s.access.Audit.Record(r.Context(), domain.Actor{Type: domain.ActorService, Label: service.ClientID},
			audit.Event{Action: "auth.service_token", Outcome: audit.Rejected})
	case errors.Is(err, auth.ErrInvalidToken):
		d.Title, d.Message = t.T("notice.token.title"), t.T("notice.token.message")
		s.refusals.token.Do(func() { s.log.Warn("Access token rejected", "err", err) })
	case errors.Is(err, auth.ErrNoCredentials):
		d.Title, d.Message = t.T("notice.signin.title"), t.T("notice.signin.message")
	default:
		status = http.StatusInternalServerError
		d.Title, d.Message = t.T("notice.error.title"), t.T("notice.error.message")
		s.logFailure(r, "sign-in failed", err)
	}
	s.notice(w, r, status, d)
}

// logFailure reports a problem while answering someone who is not signed in.
// Clients that hang up are no problem worth reporting.
func (s *Server) logFailure(r *http.Request, message string, err error) {
	if r.Context().Err() != nil {
		return
	}
	s.refusals.failed.Do(func() { s.log.Error(message, "err", err) })
}

// deny answers signed-in accounts that may not use a route.
func (s *Server) deny(w http.ResponseWriter, r *http.Request, user domain.User, reason string) {
	locale := user.Locale
	if locale == "" {
		locale = s.anonymousLocale(r)
	}
	t := s.catalog.For(locale)
	d := web.NoticeData{T: t, AssetVersion: s.assetVer, Email: user.Email, Home: reason == "forbidden",
		Title: t.T("notice." + reason + ".title"), Message: t.T("notice." + reason + ".message")}
	if s.access.Gate.Mode == auth.ModeAccess {
		d.SignOutURL = accessSignOutURL
	}
	s.notice(w, r, http.StatusForbidden, d)
}

func (s *Server) notice(w http.ResponseWriter, r *http.Request, status int, d web.NoticeData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return
	}
	if err := web.Notice(d).Render(r.Context(), w); err != nil {
		s.logFailure(r, "notice not delivered", err)
	}
}

// anonymousLocale follows the browser for people without their own setting.
func (s *Server) anonymousLocale(r *http.Request) string {
	for _, part := range strings.Split(r.Header.Get("Accept-Language"), ",") {
		tag, _, _ := strings.Cut(strings.TrimSpace(part), ";")
		primary, _, _ := strings.Cut(strings.ToLower(tag), "-")
		if primary != "" && s.catalog.Has(primary) {
			return primary
		}
	}
	return s.cfg.Get().Locale
}
