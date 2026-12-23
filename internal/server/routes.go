package server

import (
	"io/fs"
	"net/http"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/web"
)

// Access levels besides the permissions. A route without any level is denied.
const (
	accessPublic domain.Permission = "public" // no sign-in
	accessMember domain.Permission = "member" // any approved account
)

// route declares a handler together with the right it needs. Actions of routes
// that change something or export data are written to the audit log.
type route struct {
	pattern string
	access  domain.Permission
	action  string
	handler http.HandlerFunc
}

// routes is the complete list of endpoints; nothing is registered elsewhere.
func (s *Server) routes() []route {
	staticSub, _ := fs.Sub(web.StaticFS, "assets/static")
	static := cacheControl(http.StripPrefix("/static/", http.FileServerFS(staticSub)))
	const (
		member   = accessMember
		view     = domain.LibraryView
		sortP    = domain.Sort
		download = domain.Download
		settings = domain.Settings
		users    = domain.Users
	)
	return []route{
		{"GET /static/", accessPublic, "", static.ServeHTTP},
		{"GET /healthz", accessPublic, "", s.handleHealth},
		{"GET /auth/link", accessPublic, "", s.handleLoginLink},

		{"GET /{$}", member, "", s.handleStart},
		{"GET /watchlist", member, "", s.handleWatchlist},
		{"POST /watchlist", member, "watchlist.update", s.handleSetStatus},
		{"GET /calendar", member, "", s.handleCalendar},
		{"GET /discover", member, "", s.handleDiscover},
		{"GET /providers", member, "", s.handleProviders},
		{"POST /providers", member, "providers.choose", s.handleChooseProviders},
		{"GET /title/{kind}/{id}", member, "", s.handleTitle},
		{"GET /library", member, "", s.handleTitles},
		{"GET /suggestions", member, "", s.handleSuggestions},
		{"POST /suggestions/generate", member, "suggestions.generate", s.handleGenerateSuggestions},
		{"GET /partials/suggestions", member, "", s.handlePartialSuggestions},
		{"GET /collection", member, "", s.handleCollection},
		{"GET /about", member, "", s.handleAbout},
		{"GET /profile", member, "", s.handleProfile},
		{"POST /profile", member, "profile.update", s.handleSaveProfile},
		{"POST /auth/logout", member, "auth.logout", s.handleLogout},

		{"GET /gaps", view, "", s.withScanView(s.handleDashboard)},
		{"GET /stats", view, "", s.withScanView(s.handleStats)},
		{"GET /logs", view, "", s.handleLogs},
		{"GET /partials/status", view, "", s.handlePartialStatus},
		{"GET /partials/findings", view, "", s.withScanView(s.handlePartialFindings)},
		{"GET /partials/series-flow", view, "", s.handlePartialSeriesDetail},
		{"GET /partials/upcoming", view, "", s.handlePartialUpcoming},
		{"GET /partials/activity", view, "", s.handlePartialActivity},
		{"GET /partials/health-indicator", view, "", s.handleHealthIndicator},
		{"GET /partials/diagnostics", view, "", s.handleDiagnostics},

		{"POST /scan", sortP, "scan.start", s.handleScan},
		{"POST /activity/{job}/start", sortP, "activity.start", s.handleStartActivity},
		{"POST /sources/{id}/scan", sortP, "source.scan", s.handleScanSource},

		{"POST /collection/add", download, "collection.add", s.handleWatchAdd},
		{"POST /collection/remove", download, "collection.remove", s.handleWatchRemove},

		{"GET /settings", settings, "", s.handleSettings},
		{"POST /settings", settings, "settings.save", s.handleSaveSettings},
		{"POST /settings/reset", settings, "data.reset", s.handleReset},
		{"POST /settings/ai/refresh", settings, "ai.discover", s.handleRefreshAI},
		{"GET /partials/ai", settings, "", s.handlePartialAI},
		{"GET /sources", settings, "", s.handleSources},
		{"POST /sources", settings, "source.add", s.handleAddSource},
		{"POST /sources/{id}", settings, "source.update", s.handleUpdateSource},
		{"POST /sources/{id}/remove", settings, "source.remove", s.handleRemoveSource},
		{"POST /sources/{id}/libraries", settings, "source.libraries", s.handleSourceLibraries},
		{"POST /sources/{id}/test", settings, "source.test", s.handleTestSource},
		{"GET /export/settings", settings, "export.settings", s.handleExportSettings},
		{"GET /export/sync", settings, "export.sync", s.handleExportSync},
		{"POST /providers/{id}/group", settings, "providers.group", s.handleProviderGroup},
		{"GET /partials/log", settings, "", s.handlePartialLog},
		{"GET /audit", settings, "", s.handleAudit},

		{"GET /users", users, "", s.handleUsers},
		{"POST /users", users, "user.create", s.handleAddUser},
		{"POST /users/{id}", users, "user.update", s.handleUpdateUser},
		{"POST /users/{id}/delete", users, "user.delete", s.handleDeleteUser},
		{"POST /roles", users, "role.create", s.handleCreateRole},
		{"POST /roles/{id}", users, "role.update", s.handleUpdateRole},
		{"POST /roles/{id}/delete", users, "role.delete", s.handleDeleteRole},
	}
}

// Handler builds the HTTP routing tree.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, rt := range s.routes() {
		mux.Handle(rt.pattern, s.guard(rt))
	}
	// CrossOriginProtection rejects unsafe (state-changing) cross-origin browser
	// requests based on Sec-Fetch-Site / Origin, which protects every POST route
	// against CSRF without needing per-form tokens.
	csrf := http.NewCrossOriginProtection()
	return logRequests(s.log, securityHeaders(limitRequestBody(csrf.Handler(mux))))
}
