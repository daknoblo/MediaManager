package server

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/maintenance"
	"github.com/daknoblo/MediaManager/internal/reset"
	"github.com/daknoblo/MediaManager/internal/web"
)

// uploads are the requests that take files, which are larger than all others, with the page
// that says what went wrong.
var uploads = map[string]struct {
	limit  int64
	back   string
	memory int64 // what is larger waits in a file, 0 for everything in memory
}{
	importPath:        {maxUpload, "/history?error=%s#import", 0},
	takeoverPath:      {maxUpload, takeoverPath + "?error=%s", 0},
	collectionPath:    {32 << 20, "/collection?error=%s#import", 0}, // with the whole inventory
	storageImportPath: {maxDatabase, storageImportPath + "?error=%s", 8 << 20},
}

// Readers also hold admission, so an export cannot straddle config/database
// reset boundaries. CSRF and body limits wrap this middleware, not vice versa.
func (s *Server) admission(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/settings/reset" || r.URL.Path == "/healthz" || strings.HasPrefix(r.URL.Path, "/static/") {
			next.ServeHTTP(w, r)
			return
		}
		release, err := s.cfg.Gate().Enter()
		if err != nil {
			if errors.Is(err, maintenance.ErrRecovery) {
				http.Error(w, s.translator(r).T("settings.reset.failed"), http.StatusServiceUnavailable)
			} else {
				http.Error(w, s.translator(r).T("settings.reset.busy"), http.StatusConflict)
			}
			return
		}
		defer release()
		upload, back := uploads[r.URL.Path], uploads[r.URL.Path].back
		if r.Method == http.MethodPost && back != "" {
			// Nothing of a file is read before there is room for it.
			wait := time.NewTimer(uploadWait)
			defer wait.Stop()
			select {
			case s.uploads <- struct{}{}:
				defer func() { <-s.uploads }()
			case <-r.Context().Done():
				return
			case <-wait.C:
				discardRest(r)
				noteOutcome(r, outcomeOf(http.StatusTooManyRequests), "busy")
				http.Redirect(w, r, fmt.Sprintf(back, "busy"), http.StatusSeeOther)
				return
			}
		}
		if r.Method == http.MethodPost {
			// Files stay in memory if the limit of the request is lower.
			defer func() {
				// The server would only do that for its own copy of the request.
				if r.MultipartForm != nil {
					_ = r.MultipartForm.RemoveAll()
				}
			}()
			err := r.ParseForm()
			if err == nil && strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
				memory := upload.memory
				if memory == 0 {
					memory = max(maxUpload, upload.limit)
				}
				err = r.ParseMultipartForm(memory)
			}
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) && back != "" {
				discardRest(r)
				noteOutcome(r, outcomeOf(http.StatusBadRequest), "tooLarge")
				http.Redirect(w, r, fmt.Sprintf(back, "tooLarge"), http.StatusSeeOther)
				return
			}
			if err != nil {
				http.Error(w, "bad request", 400)
				return
			}
			token := r.FormValue("_epoch")
			if token == "" {
				token = r.Header.Get("X-MM-Epoch")
			}
			if err := s.cfg.Gate().Check(token); err != nil {
				http.Error(w, s.translator(r).T("settings.reset.stale"), http.StatusConflict)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleReset(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", 400)
		return
	}
	scope := reset.Scope(r.PostForm.Get("scope"))
	if !scope.Valid() || r.PostForm.Get("confirm") != "yes" || r.PostForm.Get("confirmation") != "RESET" || r.PostForm.Get("_epoch") == "" {
		http.Error(w, s.translator(r).T("settings.reset.confirmError"), http.StatusBadRequest)
		return
	}
	err := s.resets.Apply(r.Context(), scope, r.FormValue("_epoch"), func() {
		s.suggest.Clear()
		s.planning.Forget()
		s.sched.ResetState()
		if s.acquire != nil {
			s.acquire.AfterReset(r.Context())
		}
		if s.sorting != nil {
			s.sorting.AfterReset(r.Context())
		}
		if s.usage != nil {
			s.usage.AfterReset()
		}
		s.activities.Clear()
		s.diagnosticCache.mu.Lock()
		s.diagnosticCache.data = web.DiagnosticsData{}
		s.diagnosticCache.sources = nil
		s.diagnosticCache.run = nil
		s.diagnosticCache.valid = false
		s.diagnosticCache.mu.Unlock()
		if scope == reset.Factory {
			s.logs.Clear()
			s.applyLogLevel(s.cfg.Get().LogLevel)
		}
	})
	if err != nil {
		code, message := http.StatusInternalServerError, s.translator(r).T("settings.reset.failed")
		if errors.Is(err, maintenance.ErrBusy) {
			code, message = http.StatusConflict, s.translator(r).T("settings.reset.busy")
		}
		if errors.Is(err, reset.ErrUnfinished) {
			code, message = http.StatusConflict, s.translator(r).T("settings.reset.unfinished")
		}
		if errors.Is(err, maintenance.ErrStale) {
			code, message = http.StatusConflict, s.translator(r).T("settings.reset.stale")
		}
		s.log.Warn("reset not completed", "scope", scope, "err", err)
		http.Error(w, message, code)
		return
	}
	if scope == reset.Factory {
		for _, name := range []string{localeCookie, localeGenerationCookie} {
			http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: isSecureRequest(r), SameSite: http.SameSiteLaxMode})
		}
	}
	http.Redirect(w, r, "/settings?tab=other&reset="+string(scope), http.StatusSeeOther)
}

const localeGenerationCookie = "mm_locale_generation"
