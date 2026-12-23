package server

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/daknoblo/MediaManager/internal/audit"
	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/web"
)

const auditPageSize = 200

// handleLoginLink redeems an emergency link on the direct port.
func (s *Server) handleLoginLink(w http.ResponseWriter, r *http.Request) {
	if s.access == nil || s.access.Gate == nil {
		http.Error(w, "sign-in unavailable", http.StatusServiceUnavailable)
		return
	}
	t := s.catalog.For(s.anonymousLocale(r))
	d := web.NoticeData{T: t, AssetVersion: s.assetVer, Title: t.T("notice.link.title")}
	if auth.ViaCloudflare(r) {
		d.Message = t.T("notice.link.direct")
		s.notice(w, r, http.StatusForbidden, d)
		return
	}
	if !s.access.Gate.Hosts.Allowed(r.Host) {
		s.refuse(w, r, auth.ErrHost)
		return
	}
	session, err := s.access.Gate.Accounts.RedeemLoginLink(r.Context(), r.URL.Query().Get("token"), auth.ClientAddr(r))
	if err != nil {
		if !errors.Is(err, domain.ErrNotFound) {
			s.logFailure(r, "sign-in link failed", err)
		}
		d.Message = t.T("notice.link.message")
		s.notice(w, r, http.StatusForbidden, d)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: auth.SessionCookie, Value: session, Path: "/",
		MaxAge: int(auth.SessionTTL.Seconds()), HttpOnly: true, Secure: isSecureRequest(r), SameSite: http.SameSiteLaxMode})
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(auth.SessionCookie); err == nil {
		if err := s.access.Gate.Accounts.EndSession(r.Context(), c.Value); err != nil {
			s.log.Error("sign-out failed", "err", err)
		}
	}
	http.SetCookie(w, &http.Cookie{Name: auth.SessionCookie, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: isSecureRequest(r), SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) profileData(r *http.Request) web.ProfileData {
	d := web.ProfileData{Layout: s.layout(r, web.NavProfile), Tokens: s.profileTokens(r)}
	if r.URL.Query().Get("done") != "" {
		d.Message = s.translator(r).T("profile.saved")
	}
	var err error
	if d.Service, d.ServiceID, d.Consent, err = s.planning.AIConsent(r.Context(), auth.ActorFrom(r.Context())); err != nil {
		s.log.Error("AI consent unavailable", "err", err)
	}
	return d
}

func (s *Server) handleProfile(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, web.Profile(s.profileData(r)))
}

func (s *Server) handleSaveProfile(w http.ResponseWriter, r *http.Request) {
	locale := r.FormValue("locale")
	if locale == web.ViewerFrom(r.Context()).User.Locale {
		markAudited(r) // nothing changed
		http.Redirect(w, r, "/profile?done=1", http.StatusSeeOther)
		return
	}
	err := s.access.Gate.Accounts.SetLocale(r.Context(), auth.ActorFrom(r.Context()).UserID, locale)
	if err != nil {
		http.Error(w, "invalid language", http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/profile?done=1", http.StatusSeeOther)
}

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) {
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	entries, err := s.access.Audit.Entries(r.Context(), max(before, 0), auditPageSize)
	if err != nil {
		s.log.Error("audit log unavailable", "err", err)
		http.Error(w, s.translator(r).T("sources.storeError"), http.StatusInternalServerError)
		return
	}
	s.render(w, r, web.Audit(web.AuditData{Layout: s.layout(r, web.NavAudit), Entries: entries, More: len(entries) == auditPageSize}))
}

// userErrors maps service errors to the message keys shown on the users page.
var userErrors = []struct {
	err  error
	code string
}{
	{domain.ErrLastAdmin, "lastAdmin"},
	{domain.ErrDuplicate, "duplicate"},
	{domain.ErrRoleInUse, "inUse"},
	{domain.ErrBuiltinRole, "builtin"},
	{domain.ErrNotFound, "notFound"},
	{auth.ErrInvalidInput, "invalid"},
	{auth.ErrEscalation, "escalation"},
}

func (s *Server) handleUsers(w http.ResponseWriter, r *http.Request) {
	actor := auth.ActorFrom(r.Context())
	users, err := s.access.Gate.Accounts.Users(r.Context(), actor)
	var roles []domain.Role
	if err == nil {
		roles, err = s.access.Gate.Accounts.Roles(r.Context(), actor)
	}
	if err != nil {
		s.log.Error("accounts unavailable", "err", err)
		http.Error(w, s.translator(r).T("sources.storeError"), http.StatusInternalServerError)
		return
	}
	t := s.translator(r)
	d := web.UsersData{Layout: s.layout(r, web.NavUsers), Users: users, Roles: roles, Administrator: actor.Administrator()}
	if d.Administrator {
		if d.Links, err = s.history.Links(r.Context(), actor); err != nil {
			s.log.Error("media server accounts unavailable", "err", err)
		}
	}
	if d.Tokens, err = s.access.Gate.Accounts.AllTokens(r.Context(), actor); err != nil {
		s.log.Error("tokens unavailable", "err", err)
	}
	q := r.URL.Query()
	switch code := q.Get("error"); {
	case code != "":
		d.IsError, d.Message = true, t.T("users.error.failed")
		for _, known := range userErrors {
			if known.code == code {
				d.Message = t.T("users.error." + code)
			}
		}
	case q.Get("done") != "":
		d.Message = t.T("users.done")
	}
	s.render(w, r, web.Users(d))
}

// finishUserChange redirects back to the users page with the outcome.
func (s *Server) finishUserChange(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case err == nil:
		// The service recorded the change with its details.
		markAudited(r)
		http.Redirect(w, r, "/users?done=1", http.StatusSeeOther)
	case errors.Is(err, auth.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	default:
		code := "failed"
		for _, known := range userErrors {
			if errors.Is(err, known.err) {
				code = known.code
			}
		}
		if code == "failed" {
			s.log.Error("account change failed", "err", err)
		}
		outcome := audit.Rejected
		if code == "failed" {
			outcome = audit.Failed
		}
		noteOutcome(r, outcome, code)
		http.Redirect(w, r, "/users?error="+code, http.StatusSeeOther)
	}
}

func formRole(r *http.Request) (*int64, error) {
	value := r.FormValue("role")
	if value == "" {
		return nil, nil
	}
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return nil, auth.ErrInvalidInput
	}
	return &id, nil
}

func pathID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return 0, domain.ErrNotFound
	}
	return id, nil
}

func formPermissions(r *http.Request) []domain.Permission {
	var out []domain.Permission
	for _, p := range r.PostForm["permission"] {
		out = append(out, domain.Permission(p))
	}
	return out
}

func (s *Server) handleAddUser(w http.ResponseWriter, r *http.Request) {
	role, err := formRole(r)
	if err == nil {
		err = s.access.Gate.Accounts.AddUser(r.Context(), auth.ActorFrom(r.Context()), r.FormValue("email"), r.FormValue("name"), role)
	}
	s.finishUserChange(w, r, err)
}

func (s *Server) handleUpdateUser(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	var role *int64
	if err == nil {
		role, err = formRole(r)
	}
	if err == nil {
		err = s.access.Gate.Accounts.UpdateUser(r.Context(), auth.ActorFrom(r.Context()), id,
			domain.UserChange{Name: r.FormValue("name"), RoleID: role, Disabled: r.FormValue("disabled") == "yes"})
	}
	s.finishUserChange(w, r, err)
}

func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	if r.FormValue("confirm") != "yes" {
		http.Error(w, "explicit confirmation required", http.StatusBadRequest)
		return
	}
	id, err := pathID(r)
	if err == nil {
		err = s.access.Gate.Accounts.DeleteUser(r.Context(), auth.ActorFrom(r.Context()), id)
	}
	s.finishUserChange(w, r, err)
}

func (s *Server) handleCreateRole(w http.ResponseWriter, r *http.Request) {
	s.finishUserChange(w, r, s.access.Gate.Accounts.CreateRole(r.Context(), auth.ActorFrom(r.Context()), r.FormValue("name"), formPermissions(r)))
}

func (s *Server) handleUpdateRole(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err == nil {
		err = s.access.Gate.Accounts.UpdateRole(r.Context(), auth.ActorFrom(r.Context()), id, r.FormValue("name"), formPermissions(r))
	}
	s.finishUserChange(w, r, err)
}

func (s *Server) handleDeleteRole(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err == nil {
		err = s.access.Gate.Accounts.DeleteRole(r.Context(), auth.ActorFrom(r.Context()), id)
	}
	s.finishUserChange(w, r, err)
}
