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
	accessAdmin  domain.Permission = "admin"  // administrators, no permission can replace that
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
		admin    = accessAdmin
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
		{"GET /search", member, "", s.handleSearch},
		{"GET /partials/search", member, "", s.handlePartialSearch},
		{"GET /partials/search/more", member, "", s.handlePartialSearchMore},
		{"GET /providers", member, "", s.handleProviders},
		{"POST /providers", member, "providers.choose", s.handleChooseProviders},
		{"GET /providers/check", member, "", s.handleCheck},
		{"GET /title/{kind}/{id}", member, "", s.handleTitle},
		{"GET /title/own/{id}", member, "", s.handleOwnTitle},
		{"POST /title/own/{id}/link", sortP, "title.link", s.handleLinkTitle},
		{"POST /title/{kind}/{id}/folder", sortP, "title.folder", s.handleTitleFolder},
		{"GET /partials/title/{kind}/{id}", member, "", s.handlePartialTitle},
		{"GET /partials/start", member, "", s.handlePartialStart},
		{"POST /ratings", member, "rating.update", s.handleRate},
		{"GET /history", member, "", s.handleHistory},
		{"POST " + importPath, member, "history.import", s.handleImport},
		{"POST /history/apply", member, "history.apply", s.handleApplyImport},
		{"POST /history/discard", member, "history.discard", s.handleDiscardImport},
		{"GET /history/review", member, "", s.handleReview},
		{"POST /history/review", member, "history.review", s.handleSaveReview},
		{"GET /history/review/{id}", member, "", s.handleReviewSearch},
		{"GET /history/matches", member, "", s.handleMatches},
		{"POST /history/settings", member, "history.settings", s.handleHistorySettings},
		{"POST /history/delete", member, "history.delete", s.handleDeleteHistory},
		{"GET /history/export", member, "history.export", s.handleExportHistory},
		{"GET /partials/history", member, "", s.handlePartialHistory},
		{"GET /library", member, "", s.handleTitles},
		{"GET /suggestions", member, "", s.handleSuggestions},
		{"POST /suggestions/generate", member, "suggestions.generate", s.handleGenerateSuggestions},
		{"GET /partials/suggestions", member, "", s.handlePartialSuggestions},
		{"GET /partials/for-you", member, "", s.handlePartialForYou},
		{"POST /suggestions/dismiss", member, "suggestions.dismiss", s.handleDismiss},
		{"POST /suggestions/ai", member, "ai.consent", s.handleAIConsent},
		{"GET /wishes", member, "", s.handleWishes},
		{"POST /wishes", domain.Wish, "wish.create", s.handleCreateWish},
		{"POST /wishes/{id}/withdraw", member, "wish.withdraw", s.handleWithdrawWish},
		{"POST /wishes/{id}/decide", domain.WishApprove, "wish.decide", s.handleDecideWish},
		{"GET /collection", member, "", s.handleCollection},
		{"GET /about", member, "", s.handleAbout},
		{"GET /profile", member, "", s.handleProfile},
		{"POST /profile", member, "profile.update", s.handleSaveProfile},
		{"POST /tokens", member, "token.create", s.handleCreateToken},
		{"POST /tokens/{id}", member, "token.update", s.handleChangeToken},
		{"POST /tokens/{id}/revoke", member, "token.revoke", s.handleRevokeToken},
		{"POST /auth/logout", member, "auth.logout", s.handleLogout},

		{"GET /gaps", view, "", s.withScanView(s.handleDashboard)},
		{"GET /gaps/hidden", view, "", s.handleHiddenGaps},
		{"POST /gaps/hide", download, "gaps.hide", s.handleHideGaps},
		{"POST /gaps/show", download, "gaps.show", s.handleShowGaps},
		{"GET /stats", view, "", s.withScanView(s.handleStats)},
		{"GET /stats/storage", view, "", s.handleStorage},
		{"GET " + storageImportPath, admin, "", s.handleStorageImport},
		{"POST " + storageImportPath, admin, "storage.import", s.handleUploadStorage},
		{"POST " + storageImportPath + "/apply", admin, "storage.apply", s.handleApplyStorage},
		{"POST " + storageImportPath + "/forget", admin, "storage.forget", s.handleForgetStorage},
		{"GET /logs", view, "", s.handleLogs},
		{"GET /partials/status", view, "", s.handlePartialStatus},
		{"GET /partials/findings", view, "", s.withScanView(s.handlePartialFindings)},
		{"GET /partials/series-flow", view, "", s.handlePartialSeriesDetail},
		{"GET /partials/upcoming", view, "", s.handlePartialUpcoming},
		{"GET /partials/activity", view, "", s.handlePartialActivity},
		{"GET /partials/health-indicator", view, "", s.handleHealthIndicator},
		{"GET /partials/diagnostics", view, "", s.handleDiagnostics},

		{"GET /files", view, "", s.handleFiles},
		{"GET /files/{id}", view, "", s.handleFile},
		{"GET /files/review", view, "", s.handleFileReview},
		{"GET /files/differences", view, "", s.handleDifferences},
		{"GET /partials/files", view, "", s.handlePartialFiles},
		{"GET /versions", view, "", s.handleVersions},
		{"GET /files/{id}/assign", sortP, "", s.handleChooseTitle},
		{"POST /files/{id}/assign", sortP, "files.assign", s.handleAssignFile},
		{"POST /files/{id}/name", sortP, "files.name", s.handleNameFile},
		{"POST /files/scan", sortP, "files.scan", s.handleScanFiles},
		{"POST /files/scan/cancel", sortP, "files.cancel", s.handleCancelScanFiles},
		{"POST /versions/ask", sortP, "quality.ask", s.handleAskAdvice},
		{"POST /versions/removal", domain.Delete, "versions.preview", s.handleRemoveVersions},

		{"GET /intake", view, "", s.handleIntake},
		{"GET /intake/{id}", view, "", s.handleIntakeItem},
		{"POST /intake/look", sortP, "intake.look", s.handleLookNow},
		{"POST /intake/{id}/refresh", sortP, "intake.refresh", s.handleRefreshItem},
		{"POST /intake/{id}/title", sortP, "intake.title", s.handleItemTitle},
		{"POST /intake/{id}/name", sortP, "intake.name", s.handleNameItem},
		{"GET /intake/folders", sortP, "", s.handleIntakeFolders},
		{"POST /intake/{id}/ask", sortP, "intake.ask", s.handleAskItem},
		{"POST /intake/{id}/keep", sortP, "intake.keep", s.handleKeepItem},
		{"POST /intake/{id}/sort", sortP, "intake.sort", s.handleSortItem},
		{"GET /intake/compare", view, "", s.handleComparison},
		{"POST /intake/compare/clear", admin, "intake.clear", s.handleClearComparison},
		{"GET /cleanup", view, "", s.handleCleanup},
		{"POST /cleanup/keep", domain.Delete, "cleanup.keep", s.handleKeepTitles},
		{"POST /titles/removal", domain.Delete, "titles.preview", s.handlePreviewTitles},
		{"POST /plans/{id}/titles", domain.Delete, "titles.delete", s.handleDeleteTitles},
		{"GET /changes", view, "", s.handleChanges},
		{"POST /changes/return", sortP, "files.return", s.handleGiveBack},
		{"GET /plans/{id}", view, "", s.handlePlan},
		// Which permission a plan needs depends on what is in it. internal/fileops decides.
		{"POST /plans/{id}/confirm", view, "files.confirm", s.handleConfirmPlan},

		{"POST /scan", sortP, "scan.start", s.handleScan},
		{"POST /activity/{job}/start", sortP, "activity.start", s.handleStartActivity},
		{"POST /sources/{id}/scan", sortP, "source.scan", s.handleScanSource},

		{"POST /collection/add", download, "collection.add", s.handleWatchAdd},
		{"POST /collection/remove", download, "collection.remove", s.handleWatchRemove},
		{"POST " + collectionPath, download, "collection.import", s.handleCollectionImport},

		{"GET /progress", view, "", s.handleProgress},
		{"GET /partials/progress", view, "", s.handlePartialProgress},
		{"GET /downloads", view, "", s.handleDownloads},
		{"GET /partials/downloads", view, "", s.handlePartialDownloads},
		{"POST /downloads", download, "downloads.confirm", s.handleConfirmDownload},
		{"POST /downloads/control", download, "downloads.control", s.handleControlDownloads},
		{"POST /downloads/{id}/retry", download, "downloads.retry", s.handleRetryDownload},
		{"POST /downloads/removal", domain.Delete, "downloads.preview", s.handlePreviewRemoval},
		{"POST /downloads/removal/execute", domain.Delete, "downloads.delete", s.handleExecuteRemoval},
		{"GET /releases", download, "", s.handleReleases},
		{"GET /releases/{id}", download, "", s.handleRelease},
		{"GET /partials/releases/{id}", download, "", s.handlePartialRelease},
		{"POST /releases", download, "releases.search", s.handleStartSearch},
		{"GET /releases/{id}/names", download, "", s.handleTermNames},
		{"POST /releases/{id}/ask", download, "releases.ask", s.handleAskTerm},
		{"POST /releases/forget", download, "releases.forget", s.handleForgetTerm},
		{"POST /releases/{id}/cancel", download, "releases.cancel", s.handleCancelSearch},
		{"POST /releases/{id}/dismiss", download, "releases.dismiss", s.handleDismissFound},
		{"GET /improvements", download, "", s.handleImprovements},
		{"POST /improvements/dismiss", download, "improvements.dismiss", s.handleDismissImprovement},

		{"GET /settings", settings, "", s.handleSettings},
		{"GET /settings/downloads", settings, "", s.handleConnections},
		{"POST /settings/downloads/sabnzbd", settings, "sabnzbd.save", s.handleSaveSABnzbd},
		{"POST /settings/downloads/prowlarr", settings, "prowlarr.save", s.handleSaveProwlarr},
		{"POST /settings/downloads/survey", settings, "survey.save", s.handleSaveSurvey},
		{"POST /settings/downloads/gaps", settings, "gaps.save", s.handleSaveGapSearch},
		{"GET /settings/safety", settings, "", s.handleSafety},
		{"POST /settings/safety", settings, "safety.save", s.handleSaveSafety},
		{"GET /settings/sorting", settings, "", s.handleSortingSettings},
		{"POST /settings/sorting", settings, "sorting.save", s.handleSaveSorting},
		{"POST /settings/sorting/notes", admin, "sorting.note", s.handleSaveNote},
		{"GET " + takeoverPath, admin, "", s.handleTakeover},
		{"POST " + takeoverPath, admin, "sorting.import", s.handleUploadTakeover},
		{"POST " + takeoverPath + "/apply", admin, "sorting.apply", s.handleApplyTakeover},
		{"POST /settings", settings, "settings.save", s.handleSaveSettings},
		{"POST /settings/reset", settings, "data.reset", s.handleReset},
		{"POST /settings/region", settings, "settings.region", s.handleRegion},
		{"POST /settings/ai/refresh", settings, "ai.discover", s.handleRefreshAI},
		{"GET /partials/ai", settings, "", s.handlePartialAI},
		{"GET /sources", settings, "", s.handleSources},
		{"POST /sources", settings, "source.add", s.handleAddSource},
		{"POST /sources/{id}", settings, "source.update", s.handleUpdateSource},
		{"POST /sources/{id}/remove", settings, "source.remove", s.handleRemoveSource},
		{"POST /sources/{id}/libraries", settings, "source.libraries", s.handleSourceLibraries},
		{"POST /sources/{id}/test", settings, "source.test", s.handleTestSource},
		{"GET /quality", settings, "", s.handleQuality},
		{"POST /quality", settings, "quality.save", s.handleSaveQuality},
		{"GET /export/settings", settings, "export.settings", s.handleExportSettings},
		{"GET /export/sync", settings, "export.sync", s.handleExportSync},
		{"POST /providers/{id}/group", settings, "providers.group", s.handleProviderGroup},
		{"GET /partials/log", settings, "", s.handlePartialLog},
		{"GET /audit", settings, "", s.handleAudit},

		{"GET /folders", admin, "", s.handleFolders},
		{"POST /folders", admin, "folder.add", s.handleAddFolder},
		{"POST /folders/interval", admin, "folder.interval", s.handleFolderInterval},
		{"POST /folders/{id}", admin, "folder.update", s.handleUpdateFolder},
		{"POST /folders/{id}/remove", admin, "folder.remove", s.handleRemoveFolder},
		{"POST /folders/{id}/accept", admin, "folder.accept", s.handleAcceptMissing},

		{"GET /users", users, "", s.handleUsers},
		{"POST /users", users, "user.create", s.handleAddUser},
		{"POST /users/{id}", users, "user.update", s.handleUpdateUser},
		{"POST /users/{id}/delete", users, "user.delete", s.handleDeleteUser},
		{"GET /users/{id}/media-server", users, "", s.handleMediaServerUser},
		{"POST /users/{id}/media-server", users, "user.media_server", s.handleLinkMediaServer},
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
