package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/i18n"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/scheduler"
	"github.com/daknoblo/MediaManager/internal/web"
)

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	s.render(w, s.withChains(r), web.Dashboard(s.dashboardData(r)))
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	level, ok := logFilter(w, r)
	if !ok {
		return
	}
	d := web.LogPageData{
		LogCapacity: s.logs.Capacity(),
		Level:       level,
		Layout:      s.layout(r, web.NavLogs),
		Logs:        web.BuildLogViews(s.logs.Entries(), level),
		Activities:  s.activityViews(r.Context()),
		Diagnostics: s.diagnostics(r.Context()),
	}
	var err error
	if d.Tasks, err = s.tasks.Recent(r.Context(), 15); err != nil {
		s.log.Error("tasks unavailable", "err", err)
	}
	s.render(w, r, web.Logs(d))
}

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, web.Stats(s.statsData(r)))
}

func (s *Server) statsData(r *http.Request) web.StatsData {
	t := s.translator(r)
	ctx := r.Context()
	v := s.scanView(ctx)
	run := v.Run
	state := s.viewDataState(v)
	layout := s.layout(r, web.NavStats)
	if v.Err != nil {
		return web.StatsData{Layout: layout, DataState: web.DataUnavailable}
	}
	var findings []media.Finding
	if run != nil {
		var err error
		findings, err = s.library.Findings(ctx, run)
		if err != nil {
			s.log.Error("statistics findings unavailable", "err", err)
			return web.StatsData{Layout: layout, DataState: web.DataUnavailable}
		}
	}
	libTypes := map[string]string{}
	for _, src := range v.Settings.Sources {
		for _, l := range src.Libraries {
			libTypes[media.Qualify(src.ID, l.ID)] = l.Type
		}
	}
	history, historyErr := s.library.History(ctx, 20)
	if historyErr != nil {
		s.log.Error("statistics history unavailable", "err", historyErr)
	}
	d := web.BuildStats(t, web.StatsInput{
		Run:         run,
		Findings:    findings,
		LibTypes:    libTypes,
		History:     history,
		JellyfinURL: "",
	})
	d.Layout = layout
	d.HistoryUnavailable = historyErr != nil
	d.DataState = state
	d.Unconfirmed = d.Unconfirmed || (d.DataState != web.DataReady && d.DataState != web.DataIncomplete) ||
		v.Catalog.UnknownInventory || v.Catalog.StaleInventory
	if d.Unconfirmed {
		d.EpisodePct = -1
		for i := range d.Libraries {
			d.Libraries[i].Completeness = -1
		}
		for i := range d.Completion {
			d.Completion[i].Pct = -1
			for j := range d.Completion[i].Cells {
				d.Completion[i].Cells[j].Fill = "bg-slate-700"
				d.Completion[i].Cells[j].Hint = t.T("sources.incomplete")
			}
		}
		for i := range d.Facts {
			if d.Facts[i].Label == t.T("stats.factEpisodeCompletion") {
				d.Facts[i].Value = "—"
			}
		}
	}
	return d
}

func (s *Server) handleSuggestions(w http.ResponseWriter, r *http.Request) {
	if s.suggestionsConfigured() && !s.suggest.Running() && s.suggest.NeedsRefresh(r.Context()) {
		s.suggest.Generate()
	}
	d := s.suggestionsData(r)
	var err error
	if d.ForYou, err = s.personalSuggestions(r); err != nil {
		s.planningFailed(w, r, err)
		return
	}
	r = s.withWished(r)
	s.render(w, r.WithContext(s.withUnwanted(r)), web.Suggestions(d))
}

// withUnwanted lets general suggestions leave out what the person knows already.
func (s *Server) withUnwanted(r *http.Request) context.Context {
	keys, err := s.planning.Unwanted(r.Context(), auth.ActorFrom(r.Context()))
	if err != nil {
		s.log.Error("known titles unavailable", "err", err)
		return r.Context()
	}
	return web.WithUnwanted(r.Context(), keys)
}

// suggestionCooldown limits how often accounts without the settings permission
// can spend TMDB requests and AI calls on new suggestions.
const suggestionCooldown = 10 * time.Minute

func (s *Server) handleGenerateSuggestions(w http.ResponseWriter, r *http.Request) {
	if what := r.PostForm.Get("what"); what == "mine" || what == "ai" {
		if err := s.planning.RebuildSuggestions(r.Context(), auth.ActorFrom(r.Context()), what == "ai"); err != nil {
			s.planningFailed(w, r, err)
			return
		}
		redirectBack(w, r)
		return
	}
	recent := time.Since(s.suggest.LastAttempt()) < suggestionCooldown
	if s.suggestionsConfigured() && (!recent || auth.ActorFrom(r.Context()).Can(domain.Settings)) {
		s.suggest.Generate()
	}
	if r.Header.Get("HX-Request") != "true" {
		http.Redirect(w, r, "/suggestions", http.StatusSeeOther)
		return
	}
	s.render(w, s.withWished(r.WithContext(s.withUnwanted(r))), web.SuggestionsContent(s.suggestionsData(r)))
}

func (s *Server) handlePartialSuggestions(w http.ResponseWriter, r *http.Request) {
	s.renderPartial(w, s.withWished(r.WithContext(s.withUnwanted(r))), web.SuggestionsContent(s.suggestionsData(r)))
}

func (s *Server) suggestionsConfigured() bool {
	return scanConfigured(s.cfg.Get())
}

// scanConfigured reports whether TMDB metadata can be requested. Media servers
// are optional because the virtual collection can be used independently.
func scanConfigured(settings config.Settings) bool {
	return settings.TMDB.APIKey != ""
}

// dataState explains why a view might have nothing to show, so an empty list is
// never presented as a statement about the library.
func (s *Server) dataState(ctx context.Context) string {
	return s.viewDataState(s.scanView(ctx))
}

func (s *Server) viewDataState(v *library.View) string {
	if v.Err != nil {
		return web.DataUnavailable
	}
	if !scanConfigured(v.Settings) {
		return web.DataUnconfigured
	}
	if run := v.Run; run != nil {
		if run.Metadata.Basis == "" {
			return web.DataLegacy
		}
		if run.Metadata.Pending || len(v.Catalog.Warnings) > 0 || len(run.Metadata.Warnings) > 0 {
			return web.DataIncomplete
		}
		return web.DataReady
	}
	if s.sched.Status().State == scheduler.StateRunning {
		return web.DataScanning
	}
	return web.DataNeverScanned
}

func (s *Server) suggestionsData(r *http.Request) web.SuggestionsData {
	res, _ := s.suggest.Result()
	return web.SuggestionsData{
		Layout:     s.layout(r, web.NavSuggestions),
		Running:    s.suggest.Running(),
		Configured: s.suggestionsConfigured(),
		Result:     res,
	}
}

func (s *Server) handleAbout(w http.ResponseWriter, r *http.Request) {
	dbPath := s.cfg.Path()
	dbSize := fileSize(dbPath) + fileSize(dbPath+"-wal") + fileSize(dbPath+"-shm")
	d := web.AboutData{
		Layout:    s.layout(r, web.NavAbout),
		Version:   s.info.Version,
		DBSize:    web.HumanSize(dbSize),
		GoVersion: s.info.GoVer,
		Repo:      repoURL,
	}
	// Every stable version, including patches, has a release page.
	if s.info.IsRelease() {
		d.VersionURL = repoURL + "/releases/tag/" + s.info.Version
		d.Ref = s.info.Version
		d.RefURL = repoURL + "/tree/" + s.info.Version
		d.RefIsTag = true
	} else {
		commit := s.info.Commit
		if len(commit) > 10 {
			d.Ref = commit[:10]
		} else {
			d.Ref = commit
		}
		if commit != "" && commit != "unknown" {
			d.RefURL = repoURL + "/commit/" + commit
		}
	}
	s.render(w, r, web.About(d))
}

func fileSize(path string) int64 {
	if fi, err := os.Stat(path); err == nil {
		return fi.Size()
	}
	return 0
}

func (s *Server) handleScan(w http.ResponseWriter, r *http.Request) {
	s.sched.Trigger()
	t := s.translator(r)
	s.render(w, r, web.StatusCard(t, s.statusView(r.Context(), t)))
}

func (s *Server) handlePartialStatus(w http.ResponseWriter, r *http.Request) {
	t := s.translator(r)
	s.renderPartial(w, r, web.StatusCard(t, s.statusView(r.Context(), t)))
}

func (s *Server) handlePartialFindings(w http.ResponseWriter, r *http.Request) {
	t := s.translator(r)
	sortKey := web.NormalizeSort(r.URL.Query().Get("sort"))
	dir := web.NormalizeDir(r.URL.Query().Get("dir"))
	rows, state := s.findingRows(r.Context(), t, sortKey, dir)
	s.renderPartial(w, s.withChains(r), web.FindingsTable(t, rows, sortKey, dir, state))
}

func (s *Server) handlePartialLog(w http.ResponseWriter, r *http.Request) {
	level, ok := logFilter(w, r)
	if !ok {
		return
	}
	t := s.translator(r)
	s.renderPartialPlain(w, r, web.LogPanel(t, web.BuildLogViews(s.logs.Entries(), level), level))
}

func logFilter(w http.ResponseWriter, r *http.Request) (string, bool) {
	level := r.URL.Query().Get("level")
	switch level {
	case "", "DEBUG", "INFO", "WARN", "ERROR":
		return level, true
	default:
		http.Error(w, "invalid log level filter", http.StatusBadRequest)
		return "", false
	}
}

func (s *Server) handlePartialSeriesDetail(w http.ResponseWriter, r *http.Request) {
	t := s.translator(r)
	run, _ := s.currentRun(r.Context())
	detail := web.BuildSeriesDetail(t, run, r.URL.Query().Get("series"), "")
	s.render(w, r, web.SeriesDetailCharts(t, detail))
}

func (s *Server) handlePartialUpcoming(w http.ResponseWriter, r *http.Request) {
	t := s.translator(r)
	ctx := r.Context()
	run, _ := s.currentRun(ctx)
	q := web.NormalizeUpcomingQuery(
		r.URL.Query().Get("direction"),
		r.URL.Query().Get("range"),
		r.URL.Query().Get("type"),
	)
	// The retrospective is derived from the gaps, so they are only loaded when
	// that direction is actually requested.
	var findings []media.Finding
	if q.IsPast() && run != nil {
		findings, _ = s.library.Findings(ctx, run)
	}
	s.render(w, r, web.UpcomingContent(t, web.BuildUpcomingSection(t, run, findings, q)))
}

func (s *Server) dashboardData(r *http.Request) web.DashboardData {
	t := s.translator(r)
	sortKey := web.NormalizeSort(r.URL.Query().Get("sort"))
	dir := web.NormalizeDir(r.URL.Query().Get("dir"))
	rows, state := s.findingRows(r.Context(), t, sortKey, dir)
	actor := auth.ActorFrom(r.Context())
	hidden, err := s.library.Hidden(r.Context(), actor)
	if err != nil {
		s.log.Error("hidden gaps unavailable", "err", err)
	}
	var search *acquisition.GapState
	if s.acquire != nil {
		if v, err := s.acquire.GapState(r.Context(), actor); err != nil {
			s.log.Error("state of the search for gaps unavailable", "err", err)
		} else {
			search = &v
		}
	}
	return web.DashboardData{
		Hidden:    len(hidden),
		Search:    search,
		Feedback:  gapsFeedback(r.URL.Query()),
		Layout:    s.layout(r, web.NavDashboard),
		Status:    s.statusView(r.Context(), t),
		Findings:  rows,
		Libraries: s.libraryFilters(t),
		Logs:      web.BuildLogViews(s.logs.Entries()),
		Sort:      sortKey,
		Dir:       dir,
		DataState: state,
	}
}

// libraryFilters lists the enabled, configured libraries for the dashboard filter.
func (s *Server) libraryFilters(t *i18n.Translator) []web.LibraryFilter {
	var out []web.LibraryFilter
	for _, src := range s.cfg.Get().Sources {
		if !src.Enabled {
			continue
		}
		if src.Type != media.Virtual {
			out = append(out, web.LibraryFilter{ID: src.ID, Name: src.Name})
		}
		for _, l := range src.Libraries {
			if l.Enabled {
				out = append(out, web.LibraryFilter{ID: media.Qualify(src.ID, l.ID), Name: src.Name + " · " + l.Name})
			}
		}
	}
	out = append(out, web.LibraryFilter{ID: media.VirtualID, Name: t.T("sources.collection")})
	return out
}

func (s *Server) findingRows(ctx context.Context, t *i18n.Translator, sortKey, dir string) ([]web.FindingRow, string) {
	v := s.scanView(ctx)
	state := s.viewDataState(v)
	if v.Err != nil || v.Run == nil {
		return nil, state
	}
	fs, err := s.library.Findings(ctx, v.Run)
	if err != nil {
		s.log.Error("dashboard findings unavailable", "err", err)
		return nil, web.DataUnavailable
	}
	rows := web.BuildFindingRows(t, fs, web.FindingSources{TMDB: v.Settings.TMDB.APIKey != ""}, v.Run.Media)
	web.SortFindingRows(rows, sortKey, dir)
	return rows, state
}

func (s *Server) statusView(ctx context.Context, t *i18n.Translator) web.StatusView {
	st := s.sched.Status()
	sv := web.StatusView{
		SetupRequired: !scanConfigured(s.cfg.Get()),
		State:         st.State,
		Running:       st.State == scheduler.StateRunning,
		LastError:     st.LastError,
		LastScan:      web.FormatRelative(t, st.LastFinished),
		NextScan:      web.FormatRelative(t, st.NextRun),
	}
	if sv.SetupRequired {
		sv.StateLabel = t.T("dashboard.state.setup")
		sv.NextScan = web.FormatRelative(t, nil)
	} else if sv.Running {
		sv.StateLabel = t.T("dashboard.state.running")
	} else {
		sv.StateLabel = t.T("dashboard.state.idle")
	}

	if sv.Running {
		prog := s.sched.Progress()
		sv.CurrentItem = prog.Current
		if !prog.StartedAt.IsZero() {
			sv.Duration = web.FormatDuration(time.Since(prog.StartedAt))
		}
		done, total := 0, 0
		for _, l := range prog.Libraries {
			done, total = done+l.Scanned, total+l.Total
		}
		sv.ItemsTotal = total
		sv.Remaining = remaining(t, prog.CountingSince, done, total)
		sv.Slow = s.cfg.Get().Scan.TMDBRateLimitRPS < recommendedRate && total-done > 50
		sv.LibrariesScanned = len(prog.Libraries)
		for _, l := range prog.Libraries {
			sv.ItemsScanned += l.Scanned
			sv.MissingTotal += l.Missing
			sv.Libraries = append(sv.Libraries, web.LibraryStatusView{
				Name: web.LibraryDisplayName(t, l.ID, l.Name), Color: web.LibraryColor(l.ID),
				Scanned: l.Scanned, Total: l.Total, Missing: l.Missing,
			})
		}
		return sv
	}

	if run, err := s.currentRun(ctx); err == nil && run != nil {
		open, err := s.gapCount(ctx)
		if err != nil {
			s.log.Error("gaps unavailable", "err", err)
		}
		sv.ItemsScanned = run.ItemsScanned
		sv.LibrariesScanned = run.LibrariesScanned
		sv.MissingTotal = open
		sv.Duration = web.FormatDuration(run.Duration())
		for _, l := range run.Libraries {
			sv.Libraries = append(sv.Libraries, web.LibraryStatusView{
				Name: web.LibraryDisplayName(t, l.ID, l.Name), Color: web.LibraryColor(l.ID),
				Scanned: l.Scanned, Total: l.Total, Missing: l.Missing,
			})
		}
	}
	return sv
}

// remaining estimates how long the rest of a scan takes from what it did so far.
func remaining(t *i18n.Translator, since time.Time, done, total int) string {
	if since.IsZero() || done < 5 || done >= total {
		return ""
	}
	left := time.Duration(float64(time.Since(since)) / float64(done) * float64(total-done))
	if left < time.Minute {
		return t.T("scan.lessThanAMinute")
	}
	return t.T("scan.minutes", int(left.Round(time.Minute).Minutes()))
}

func (s *Server) handleExportSettings(w http.ResponseWriter, _ *http.Request) {
	data, err := s.cfg.ExportStored()
	if err != nil {
		http.Error(w, "export failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="mediamanager-settings.json"`)
	_, _ = w.Write(data)
}

func (s *Server) handleExportSync(w http.ResponseWriter, r *http.Request) {
	state, err := s.library.Export(r.Context())
	if err != nil {
		s.log.Error("export failed", "err", err)
		http.Error(w, "export failed", http.StatusInternalServerError)
		return
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		http.Error(w, "export failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="mediamanager-sync-state.json"`)
	_, _ = w.Write(data)
}

// redirectBack returns the user to the page they came from (after a locale
// change), or the dashboard. The Referer is matched against the known set of
// routes and a constant path is used, so a crafted Referer header cannot turn
// this into an open redirect (CWE-601).
func redirectBack(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, safeReturnPath(r), http.StatusSeeOther)
}

// knownRoutes are the pages a change may return to. Mapping to constant values
// keeps the redirect target free of request-derived paths.
var knownRoutes = map[string]string{
	"/sources":    "/settings?tab=media",
	"/collection": "/collection",
	"/":           "/",
	"/profile":    "/profile",
	"/providers":  "/providers",
	"/stats":      "/stats",
	"/logs":       "/logs",
	"/settings":   "/settings",
	"/about":      "/about",
	"/gaps":       "/gaps",
	"/files":      "/files",
	"/versions":   "/versions",
	"/progress":   "/progress",
}

// filteredRoutes keep their filters when a change returns to them.
var filteredRoutes = map[string]string{
	"/watchlist":       "/watchlist",
	"/suggestions":     "/suggestions",
	"/history":         "/history",
	"/providers/check": "/providers/check",
	"/wishes":          "/wishes",
	"/calendar":        "/calendar",
	"/discover":        "/discover",
	"/library":         "/library",
}

func safeReturnPath(r *http.Request) string {
	ref := r.Header.Get("Referer")
	if ref == "" {
		return "/"
	}
	u, err := url.Parse(ref)
	if err != nil || (u.Host != "" && u.Host != r.Host) {
		return "/"
	}
	path := u.EscapedPath()
	if dest, ok := knownRoutes[path]; ok {
		if dest == "/settings" {
			return web.SettingsURL(u.Query().Get("tab"))
		}
		return dest
	}
	if dest, ok := filteredRoutes[path]; ok {
		if q := u.Query().Encode(); q != "" {
			return dest + "?" + q
		}
		return dest
	}
	if parts := strings.Split(path, "/"); len(parts) == 4 && parts[1] == "title" {
		if id, err := strconv.ParseInt(parts[3], 10, 64); err == nil && id > 0 && mediaKind(parts[2]) != "" {
			return media.TitlePath(mediaKind(parts[2]), id)
		}
	}
	return "/"
}
