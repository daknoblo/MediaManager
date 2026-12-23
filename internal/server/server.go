// Package server wires the HTTP layer together: routing, request-scoped
// localisation and rendering of the templ-based UI.
package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"

	"github.com/daknoblo/MediaManager/internal/activity"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/i18n"
	"github.com/daknoblo/MediaManager/internal/logbuf"
	"github.com/daknoblo/MediaManager/internal/planning/suggest"
	"github.com/daknoblo/MediaManager/internal/refresher"
	"github.com/daknoblo/MediaManager/internal/scheduler"
	"github.com/daknoblo/MediaManager/internal/source"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/version"
	"github.com/daknoblo/MediaManager/internal/web"
)

const (
	localeCookie = "mm_locale"
	repoURL      = "https://github.com/daknoblo/MediaManager"
)

// Server holds the dependencies shared by all HTTP handlers.
type Server struct {
	cfg             *config.Manager
	store           *store.Store
	sched           *scheduler.Scheduler
	suggest         *suggest.Service
	refresher       *refresher.Refresher
	logs            *logbuf.Buffer
	catalog         *i18n.Catalog
	log             *slog.Logger
	logLevel        *slog.LevelVar
	info            version.Info
	assetVer        string
	activities      *activity.Tracker
	diagnosticCache diagnosticCache
}

// New constructs a Server.
func New(cfg *config.Manager, st *store.Store, sched *scheduler.Scheduler, sug *suggest.Service, logs *logbuf.Buffer, catalog *i18n.Catalog, log *slog.Logger, logLevel *slog.LevelVar, activities ...*activity.Tracker) *Server {
	info := version.Get()
	s := &Server{
		cfg:      cfg,
		store:    st,
		sched:    sched,
		suggest:  sug,
		logs:     logs,
		catalog:  catalog,
		log:      log,
		logLevel: logLevel,
		info:     info,
		assetVer: computeAssetVersion(info),
	}
	if len(activities) > 0 {
		s.activities = activities[0]
	}
	return s
}

// WithRefresher connects manual cache actions to the managed worker.
// Configure before serving requests.
func (s *Server) WithRefresher(r *refresher.Refresher) *Server {
	s.refresher = r
	return s
}

// computeAssetVersion returns a token used to cache-bust static assets. It uses
// the build commit/version when available and falls back to the process start
// time so each container start serves fresh assets during development.
func computeAssetVersion(info version.Info) string {
	if info.Commit != "" && info.Commit != "unknown" {
		return info.Commit
	}
	if info.Version != "" && info.Version != "dev" {
		return info.Version
	}
	return strconv.FormatInt(time.Now().Unix(), 10)
}

// Handler builds the HTTP routing tree.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	staticSub, _ := fs.Sub(web.StaticFS, "assets/static")
	mux.Handle("GET /static/", cacheControl(http.StripPrefix("/static/", http.FileServerFS(staticSub))))

	mux.HandleFunc("GET /healthz", s.handleHealth)

	mux.HandleFunc("GET /{$}", s.withScanView(s.handleDashboard))
	mux.HandleFunc("GET /stats", s.withScanView(s.handleStats))
	mux.HandleFunc("GET /suggestions", s.handleSuggestions)
	mux.HandleFunc("POST /suggestions/generate", s.handleGenerateSuggestions)
	mux.HandleFunc("GET /partials/suggestions", s.handlePartialSuggestions)
	mux.HandleFunc("GET /logs", s.handleLogs)
	mux.HandleFunc("POST /activity/{job}/start", s.handleStartActivity)
	mux.HandleFunc("GET /settings", s.handleSettings)
	mux.HandleFunc("POST /settings", s.handleSaveSettings)
	mux.HandleFunc("POST /settings/reset", s.handleReset)
	mux.HandleFunc("GET /sources", s.handleSources)
	mux.HandleFunc("POST /sources", s.handleAddSource)
	mux.HandleFunc("POST /sources/{id}", s.handleUpdateSource)
	mux.HandleFunc("POST /sources/{id}/remove", s.handleRemoveSource)
	mux.HandleFunc("POST /sources/{id}/libraries", s.handleSourceLibraries)
	mux.HandleFunc("POST /sources/{id}/test", s.handleTestSource)
	mux.HandleFunc("POST /sources/{id}/scan", s.handleScanSource)
	mux.HandleFunc("GET /collection", s.handleCollection)
	mux.HandleFunc("POST /collection/add", s.handleWatchAdd)
	mux.HandleFunc("POST /collection/remove", s.handleWatchRemove)
	mux.HandleFunc("GET /about", s.handleAbout)

	mux.HandleFunc("POST /scan", s.handleScan)

	mux.HandleFunc("GET /partials/status", s.handlePartialStatus)
	mux.HandleFunc("GET /partials/findings", s.withScanView(s.handlePartialFindings))
	mux.HandleFunc("GET /partials/log", s.handlePartialLog)
	mux.HandleFunc("GET /partials/activity", s.handlePartialActivity)
	mux.HandleFunc("GET /partials/health-indicator", s.handleHealthIndicator)
	mux.HandleFunc("GET /partials/diagnostics", s.handleDiagnostics)
	mux.HandleFunc("GET /partials/series-flow", s.handlePartialSeriesDetail)
	mux.HandleFunc("GET /partials/upcoming", s.handlePartialUpcoming)

	mux.HandleFunc("GET /export/settings", s.handleExportSettings)
	mux.HandleFunc("GET /export/sync", s.handleExportSync)

	// CrossOriginProtection rejects unsafe (state-changing) cross-origin browser
	// requests based on Sec-Fetch-Site / Origin, which protects every POST route
	// against CSRF without needing per-form tokens.
	csrf := http.NewCrossOriginProtection()
	return logRequests(s.log, securityHeaders(limitRequestBody(csrf.Handler(s.admission(mux)))))
}

// The saved interface setting is authoritative for every client and partial.
func (s *Server) locale(_ *http.Request) string {
	return config.NormalizeLocale(s.cfg.Get().Locale)
}

func (s *Server) translator(r *http.Request) *i18n.Translator {
	return s.catalog.For(s.locale(r))
}

func (s *Server) layout(r *http.Request, active string) web.Layout {
	t := s.translator(r)
	settings := s.cfg.Get()
	entries, _, err := s.store.VirtualEntries(r.Context())
	count := len(entries)
	if err != nil {
		s.log.Error("setup collection lookup failed", "err", err)
		count = -1
	}
	notices := setupNotices(settings, count)
	return web.Layout{
		SetupNotices:   notices,
		HealthSeverity: s.diagnostics(r.Context()).Severity,
		T:              t,
		Active:         active,
		Version:        s.info.Version,
		AssetVersion:   s.assetVer,
		Repo:           repoURL,
		KeysUnreadable: s.cfg.KeysUnreadable(),
		Languages:      web.LanguageOptions(t.Locale()),
	}
}

// render writes a templ component as an HTML response.
func (s *Server) render(w http.ResponseWriter, r *http.Request, comp templ.Component) {
	r = s.provenanceRequest(r)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := comp.Render(r.Context(), w); err != nil {
		s.log.Error("render failed", "path", r.URL.Path, "err", err)
	}
}

// viewTagHeader carries a fingerprint of a polled partial in both directions:
// the client echoes the fingerprint it currently displays, the server answers
// with the fingerprint of the freshly rendered markup.
const viewTagHeader = "X-MM-View"

// renderPartial renders a polled partial and answers 204 No Content when the
// markup is identical to what the client already shows. htmx skips the swap on
// 204, so background polling no longer replaces unchanged DOM (which made the
// dashboard flicker and jump while reading).
func (s *Server) renderPartial(w http.ResponseWriter, r *http.Request, comp templ.Component) {
	r = s.provenanceRequest(r)
	s.renderPartialPlain(w, r, comp)
}

// Text-only polled components do not need catalog/link enrichment.
func (s *Server) renderPartialPlain(w http.ResponseWriter, r *http.Request, comp templ.Component) {
	var buf bytes.Buffer
	if err := comp.Render(r.Context(), &buf); err != nil {
		s.log.Error("render failed", "path", r.URL.Path, "err", err)
		http.Error(w, "render failed", http.StatusInternalServerError)
		return
	}

	sum := sha256.Sum256(buf.Bytes())
	tag := hex.EncodeToString(sum[:16])
	w.Header().Set(viewTagHeader, tag)
	if r.Header.Get(viewTagHeader) == tag {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) provenanceRequest(r *http.Request) *http.Request {
	ctx := web.WithActionTranslator(r.Context(), s.translator(r))
	ctx = web.WithMutationEpoch(ctx, s.cfg.Gate().Token())
	if v, ok := ctx.Value(scanViewKey{}).(*scanView); ok {
		if v.err != nil {
			s.log.Error("scan presentation failed", "err", v.err)
			return r.WithContext(ctx)
		}
		return r.WithContext(web.WithProvenance(ctx, v.catalog, v.saved))
	}
	catalog, err := source.Catalog(ctx, s.store, s.cfg.Get(), false, nil)
	if err != nil {
		s.log.Error("catalog presentation failed", "err", err)
		return r.WithContext(ctx)
	}
	run, err := s.store.LatestSuccessfulRun(ctx)
	if err != nil {
		s.log.Error("scan presentation failed", "err", err)
		return r.WithContext(ctx)
	}
	return r.WithContext(web.WithProvenance(ctx, catalog, run))
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}

func cacheControl(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=86400")
		next.ServeHTTP(w, r)
	})
}

// contentSecurityPolicy locks the page down to same-origin scripts and styles.
// The only external resource is the TMDB poster CDN. No inline scripts, styles
// or event handlers are used, so no 'unsafe-inline' is required.
const contentSecurityPolicy = "default-src 'none'; " +
	"script-src 'self'; " +
	"style-src 'self'; " +
	"img-src 'self' data: https://image.tmdb.org; " +
	"font-src 'self'; " +
	"connect-src 'self'; " +
	"form-action 'self'; " +
	"frame-ancestors 'none'; " +
	"base-uri 'none'"

// securityHeaders applies conservative, framework-independent response headers.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		// same-origin keeps the Referer available for the post-locale redirect
		// while never leaking the URL to third parties.
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), interest-cohort=()")
		if isSecureRequest(r) {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

// maxRequestBody bounds the size of an incoming request body. The largest form
// (settings, including the library list) is far below this.
const maxRequestBody = 1 << 20 // 1 MiB

// limitRequestBody caps the body of state-changing requests so a malicious or
// broken client cannot exhaust memory via ParseForm.
func limitRequestBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
		default:
			r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
		}
		next.ServeHTTP(w, r)
	})
}

// isSecureRequest reports whether the client connection is HTTPS, either
// directly or through a terminating reverse proxy. A spoofed header can only
// make cookies stricter, never weaker.
func isSecureRequest(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func logRequests(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Skip the high-frequency paths before wrapping, so polling partials and
		// static assets cost no extra allocation.
		if skipRequestLog(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		log.Debug(fmt.Sprintf("%s %s \u2192 %d (%s)",
			r.Method, r.URL.Path, rec.status, time.Since(start).Round(time.Millisecond)))
	})
}

// skipRequestLog suppresses high-frequency, low-value requests (static assets,
// the HTMX polling partials and the health check) from the activity log.
func skipRequestLog(path string) bool {
	switch {
	case path == "/healthz":
		return true
	case strings.HasPrefix(path, "/static/"):
		return true
	case strings.HasPrefix(path, "/partials/"):
		return true
	default:
		return false
	}
}

// statusRecorder wraps http.ResponseWriter to capture the response status code.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}
