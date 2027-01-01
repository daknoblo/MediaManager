// Package server wires the HTTP layer together: routing, request-scoped
// localisation and rendering of the templ-based UI.
package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/activity"
	"github.com/daknoblo/MediaManager/internal/ai"
	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/chain"
	"github.com/daknoblo/MediaManager/internal/clearing"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/finder"
	"github.com/daknoblo/MediaManager/internal/foundry"
	"github.com/daknoblo/MediaManager/internal/history"
	"github.com/daknoblo/MediaManager/internal/i18n"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/logbuf"
	"github.com/daknoblo/MediaManager/internal/planning"
	"github.com/daknoblo/MediaManager/internal/planning/suggest"
	"github.com/daknoblo/MediaManager/internal/refresher"
	"github.com/daknoblo/MediaManager/internal/reset"
	"github.com/daknoblo/MediaManager/internal/scheduler"
	"github.com/daknoblo/MediaManager/internal/sorting"
	"github.com/daknoblo/MediaManager/internal/tasks"
	"github.com/daknoblo/MediaManager/internal/usage"
	"github.com/daknoblo/MediaManager/internal/version"
	"github.com/daknoblo/MediaManager/internal/web"
	"github.com/daknoblo/MediaManager/internal/wishes"
)

const (
	localeCookie = "mm_locale"
	repoURL      = "https://github.com/daknoblo/MediaManager"
)

// Server holds the dependencies shared by all HTTP handlers.
type Server struct {
	cfg             *config.Manager
	library         *library.Service
	resets          *reset.Service
	planning        *planning.Service
	ai              *ai.Service
	history         *history.Service
	wishes          *wishes.Service
	tasks           *tasks.Queue
	files           *inventory.Service
	acquire         *acquisition.Service
	sorting         *sorting.Service
	changes         *fileops.Files
	usage           *usage.Service
	chain           *chain.Service
	clearing        *clearing.Service
	finder          *finder.Service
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
	access          *Access
	refusals        *refusalLog
	uploads         chan struct{} // files that are in memory
}

// Services are the parts of the application the HTTP layer talks to.
type Services struct {
	Library   *library.Service
	Resets    *reset.Service
	Usage     *usage.Service
	Scheduler *scheduler.Scheduler
	Suggest   *suggest.Service
	Planning  *planning.Service
	AI        *ai.Service
	History   *history.Service
	Wishes    *wishes.Service
	Tasks     *tasks.Queue
	Files     *inventory.Service

	Acquisition *acquisition.Service
	Sorting     *sorting.Service
	Changes     *fileops.Files
	Chain       *chain.Service
	Clearing    *clearing.Service
}

// New constructs a Server.
func New(cfg *config.Manager, services Services, logs *logbuf.Buffer, catalog *i18n.Catalog, log *slog.Logger, logLevel *slog.LevelVar, activities ...*activity.Tracker) *Server {
	info := version.Get()
	s := &Server{
		cfg:      cfg,
		library:  services.Library,
		resets:   services.Resets,
		usage:    services.Usage,
		sched:    services.Scheduler,
		suggest:  services.Suggest,
		planning: services.Planning,
		ai:       services.AI,
		history:  services.History,
		wishes:   services.Wishes,
		tasks:    services.Tasks,
		files:    services.Files,
		acquire:  services.Acquisition,
		sorting:  services.Sorting,
		changes:  services.Changes,
		chain:    services.Chain,
		clearing: services.Clearing,
		logs:     logs,
		catalog:  catalog,
		log:      log,
		logLevel: logLevel,
		info:     info,
		assetVer: computeAssetVersion(info),
		uploads:  make(chan struct{}, uploadsAtOnce),
	}
	if len(activities) > 0 {
		s.activities = activities[0]
	}
	if s.ai == nil {
		s.ai = ai.New(cfg, foundry.Identity{}, log)
	}
	s.finder = s.newFinder()
	return s
}

func (s *Server) newFinder() *finder.Service {
	return finder.New(finder.Parts{Library: s.library, Files: s.files, Names: s.library.Names, Planning: s.planning, Wishes: s.wishes, Chain: s.chain})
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

// The language a signed-in account chose wins over the saved default.
func (s *Server) locale(r *http.Request) string {
	if locale := web.ViewerFrom(r.Context()).User.Locale; locale != "" {
		return locale
	}
	return config.NormalizeLocale(s.cfg.Get().Locale)
}

func (s *Server) translator(r *http.Request) *i18n.Translator {
	return s.catalog.For(s.locale(r))
}

func (s *Server) layout(r *http.Request, active string) web.Layout {
	t := s.translator(r)
	settings := s.cfg.Get()
	entries, _, err := s.library.Tracked(r.Context())
	count := len(entries)
	if err != nil {
		s.log.Error("setup collection lookup failed", "err", err)
		count = -1
	}
	notices := setupNotices(settings, count, s.library.HasFolders(r.Context()))
	var ring web.Ring
	if web.Can(r.Context(), domain.LibraryView) {
		ring = s.ring(r.Context())
	}
	return web.Layout{
		SetupNotices:   notices,
		Region:         regionHint(settings, t.Locale()),
		Ring:           ring,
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
		s.log.Error("render failed", "path", requestLabel(r), "err", err)
	}
}

// renderFragment answers a change made without reloading the page.
func (s *Server) renderFragment(w http.ResponseWriter, r *http.Request, comp templ.Component) {
	r = r.WithContext(web.WithMutationEpoch(r.Context(), s.cfg.Gate().Token()))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := comp.Render(r.Context(), w); err != nil {
		s.log.Error("render failed", "path", requestLabel(r), "err", err)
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
	if actor := auth.ActorFrom(ctx); actor.Member() && s.planning != nil {
		statuses, err := s.planning.Statuses(ctx, actor)
		if err != nil {
			s.log.Error("personal list unavailable", "err", err)
		}
		ctx = web.WithStatuses(ctx, statuses)
	}
	if v, ok := ctx.Value(scanViewKey{}).(*library.View); ok {
		if v.Err != nil {
			s.log.Error("inventory presentation failed", "err", v.Err)
			return r.WithContext(ctx)
		}
		return r.WithContext(web.WithProvenance(ctx, v.Catalog, v.Saved))
	}
	catalog, run, err := s.library.Presentation(ctx)
	if err != nil {
		s.log.Error("inventory presentation failed", "err", err)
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

// uploadsAtOnce bounds the memory for files: each is kept there until it is stored.
const (
	uploadsAtOnce = 2
	uploadWait    = 20 * time.Second
)

type restKey struct{}

// discardRest reads what is left of a file that is too large. Browsers show an
// error of their own instead of the answer while they are still sending.
func discardRest(r *http.Request) {
	if body, ok := r.Context().Value(restKey{}).(io.Reader); ok {
		_, _ = io.CopyN(io.Discard, body, 8*maxUpload)
	}
}

// limitRequestBody caps the body of state-changing requests so a malicious or
// broken client cannot exhaust memory via ParseForm.
func limitRequestBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
		default:
			limit := int64(maxRequestBody)
			if upload, ok := uploads[r.URL.Path]; ok {
				limit = upload.limit
				r = r.WithContext(context.WithValue(r.Context(), restKey{}, r.Body))
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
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
			r.Method, requestLabel(r), rec.status, time.Since(start).Round(time.Millisecond)))
	})
}

// requestLabel names a request in logs. Which titles somebody opens is nobody
// else's business, so their numbers are left out.
func requestLabel(r *http.Request) string {
	for _, prefix := range []string{"/title/", "/partials/title/", "/history/review/"} {
		if strings.HasPrefix(r.URL.Path, prefix) {
			return prefix + "…"
		}
	}
	return r.URL.Path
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
