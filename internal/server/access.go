package server

import (
	"context"
	"errors"
	"net/http"
	"strings"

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
	return s
}

const accessSignOutURL = "/cdn-cgi/access/logout"

type auditedKey struct{}

// markAudited tells the guard that a service already recorded the operation.
func markAudited(r *http.Request) {
	if done, ok := r.Context().Value(auditedKey{}).(*bool); ok {
		*done = true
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
		case rt.access != accessMember && !user.Can(rt.access):
			denied = "forbidden"
		}
		if denied != "" {
			if r.Method == http.MethodPost {
				s.record(r, actor, rt, audit.Rejected, denied)
			}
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
		done := false
		ctx := context.WithValue(r.Context(), auditedKey{}, &done)
		ctx = auth.WithActor(web.WithViewer(ctx, viewer), actor)
		r = r.WithContext(ctx)
		if rt.action == "" {
			next.ServeHTTP(w, r)
			return
		}
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		if !done {
			outcome := audit.OK
			switch {
			case rec.status >= 500:
				outcome = audit.Failed
			case rec.status >= 400:
				outcome = audit.Rejected
			}
			s.record(r, actor, rt, outcome, "")
		}
	})
}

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
		s.log.Warn("request with unexpected host refused", "host", r.Host)
	case errors.As(err, &service):
		status = http.StatusForbidden
		d.Title, d.Message = t.T("notice.service.title"), t.T("notice.service.message")
		s.log.Warn("service token refused on the web interface", "path", r.URL.Path)
		s.access.Audit.Record(r.Context(), domain.Actor{Type: domain.ActorService, Label: service.ClientID},
			audit.Event{Action: "auth.service_token", Outcome: audit.Rejected})
	case errors.Is(err, auth.ErrNoCredentials), errors.Is(err, auth.ErrInvalidToken):
		if errors.Is(err, auth.ErrInvalidToken) {
			s.log.Warn("Access token rejected", "err", err)
		}
		d.Title, d.Message = t.T("notice.signin.title"), t.T("notice.signin.message")
	default:
		status = http.StatusInternalServerError
		d.Title, d.Message = t.T("notice.error.title"), t.T("notice.error.message")
		s.log.Error("sign-in failed", "err", err)
	}
	s.notice(w, r, status, d)
}

// deny answers signed-in accounts that may not use a route.
func (s *Server) deny(w http.ResponseWriter, r *http.Request, user domain.User, reason string) {
	locale := user.Locale
	if locale == "" {
		locale = s.anonymousLocale(r)
	}
	t := s.catalog.For(locale)
	d := web.NoticeData{T: t, AssetVersion: s.assetVer, Email: user.Email,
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
		s.log.Error("render failed", "path", r.URL.Path, "err", err)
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
