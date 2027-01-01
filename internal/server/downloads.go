package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/ai"
	"github.com/daknoblo/MediaManager/internal/audit"
	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/planning"
	"github.com/daknoblo/MediaManager/internal/web"
)

// downloadErrors maps the reasons a request about downloads fails to codes for
// display.
var downloadErrors = []struct {
	err  error
	code string
}{
	{errSure, "sure"},
	{acquisition.ErrActive, "active"},
	{acquisition.ErrLoaded, "loaded"},
	{acquisition.ErrUnsure, "unsure"},
	{acquisition.ErrStale, "stale"},
	{acquisition.ErrGrabs, "grabs"},
	{acquisition.ErrKeyNeeded, "keyNeeded"},
	{acquisition.ErrState, "state"},
	{acquisition.ErrOffline, "offline"},
	{acquisition.ErrUnchanged, "unchanged"},
	{acquisition.ErrFiles, "files"},
	{acquisition.ErrNotConfigured, "notConfigured"},
	{planning.ErrNotConfigured, "noTMDB"},
	{acquisition.ErrTerm, "term"},
	{acquisition.ErrTermNumber, "termNumber"},
	{acquisition.ErrInvalid, "invalid"},
	{planning.ErrInvalid, "invalid"},
	{planning.ErrNotFound, "gone"},
	{planning.ErrBusy, "busy"},
	{library.ErrBusy, "busy"},
	{library.ErrLookup, "lookup"},
	{domain.ErrNotFound, "gone"},
}

func (s *Server) downloadsCode(r *http.Request, err error) string {
	for _, known := range downloadErrors {
		if errors.Is(err, known.err) {
			return known.code
		}
	}
	if r.Context().Err() == nil {
		s.log.Error("request about downloads failed", "page", r.URL.Path, "err", err)
	}
	return "failed"
}

func (s *Server) downloadsFailed(w http.ResponseWriter, r *http.Request, err error) {
	t := s.translator(r)
	if errors.Is(err, domain.ErrForbidden) {
		http.Error(w, t.T("notice.forbidden.message"), http.StatusForbidden)
		return
	}
	code, status := s.downloadsCode(r, err), http.StatusBadRequest
	switch code {
	case "failed":
		status = http.StatusInternalServerError
	case "gone":
		status = http.StatusNotFound
	}
	noteOutcome(r, outcomeOf(status), code)
	s.notice(w, r, status, web.NoticeData{T: t, AssetVersion: s.assetVer, Title: t.T("files.error"), Message: t.T("dl.error." + code), Home: true})
}

// finishDownloads ends a change with a redirect that says how it went. A reason means
// that nothing happened because it is only shown.
func (s *Server) finishDownloads(w http.ResponseWriter, r *http.Request, target, done, reason string, err error) {
	if errors.Is(err, domain.ErrForbidden) {
		s.downloadsFailed(w, r, err)
		return
	}
	u, _ := url.Parse(target)
	q := u.Query()
	switch {
	case err != nil:
		code, status := s.downloadsCode(r, err), http.StatusBadRequest
		if code == "failed" {
			status = http.StatusInternalServerError
		}
		noteOutcome(r, outcomeOf(status), code)
		q.Set("error", code)
	case reason == fileops.AgentsMayNotDelete:
		noteOutcome(r, audit.Preview, reason)
		q.Set("done", "agentsMayNotDelete")
	case reason == fileops.ReadOnly:
		noteOutcome(r, audit.Preview, reason)
		q.Set("done", "readOnly")
	case reason != "":
		noteOutcome(r, audit.Preview, reason)
		q.Set("done", "preview")
	default:
		q.Set("done", done)
	}
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusSeeOther)
}

// downloadsFeedback reads the result of the last change from the address.
func downloadsFeedback(q url.Values) web.Feedback {
	f := web.Feedback{}
	if done := q.Get("done"); slices.Contains(web.DownloadsDone, done) {
		f.Done = done
	}
	if code := q.Get("error"); code != "" {
		f.Error = "failed"
		for _, known := range downloadErrors {
			if known.code == code {
				f.Error = code
			}
		}
	}
	return f
}

func (s *Server) handleDownloads(w http.ResponseWriter, r *http.Request) {
	v, err := s.acquire.Overview(r.Context(), auth.ActorFrom(r.Context()), true)
	if err != nil {
		s.downloadsFailed(w, r, err)
		return
	}
	s.render(w, r, web.Downloads(web.DownloadsData{Layout: s.layout(r, web.NavDownloads), Overview: v, Feedback: downloadsFeedback(r.URL.Query())}))
}

// plainLayout is enough for parts of a page.
func (s *Server) plainLayout(r *http.Request) web.Layout { return web.Layout{T: s.translator(r)} }

func (s *Server) handlePartialDownloads(w http.ResponseWriter, r *http.Request) {
	v, err := s.acquire.Overview(r.Context(), auth.ActorFrom(r.Context()), true)
	if err != nil {
		s.downloadsFailed(w, r, err)
		return
	}
	r = r.WithContext(web.WithMutationEpoch(r.Context(), s.cfg.Gate().Token()))
	s.renderPartialPlain(w, r, web.DownloadsLive(web.DownloadsData{Layout: s.plainLayout(r), Overview: v}))
}

func (s *Server) handleControlDownloads(w http.ResponseWriter, r *http.Request) {
	f := r.PostForm
	c := acquisition.Command{Action: fileops.Action(f.Get("action")), All: f.Get("all") == "1", Priority: f.Get("priority")}
	if job := f.Get("job"); job != "" {
		c.Jobs = []string{job}
	}
	if id, err := strconv.ParseInt(f.Get("download"), 10, 64); err == nil {
		c.Downloads = []int64{id}
	}
	var out acquisition.Outcome
	err := acquisition.ErrInvalid
	switch {
	case c.All && c.Action == fileops.Remove && f.Get("sure") != "1":
	case !c.All && len(c.Jobs)+len(c.Downloads) != 1:
	default:
		out, err = s.acquire.Control(r.Context(), auth.ActorFrom(r.Context()), c)
	}
	noteOutcomeOf(r, err, out.Reason, string(c.Action))
	done := "changed"
	switch {
	case out.Unchanged > 0:
		done = "partly"
	case c.Action == fileops.Remove:
		done = "removed"
	}
	s.finishDownloads(w, r, "/downloads", done, out.Reason, err)
}

// noteOutcomeOf records what kind of change was carried out.
func noteOutcomeOf(r *http.Request, err error, reason, detail string) {
	if err == nil && reason == "" {
		noteOutcome(r, audit.OK, detail)
	}
}

// fromProgress is the page that shows how something goes on, if somebody comes from there.
func fromProgress(r *http.Request) string {
	if back := safeReturnPath(r); back == "/progress" || strings.HasPrefix(back, "/title/") {
		return back + "#progress"
	}
	return "/downloads"
}

func (s *Server) handleRetryDownload(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	var reason string
	if err == nil {
		reason, err = s.acquire.Retry(r.Context(), auth.ActorFrom(r.Context()), id)
	}
	s.finishDownloads(w, r, fromProgress(r), "retried", reason, err)
}

// handlePreviewRemoval shows what would be deleted. The answer can only delete exactly
// that.
func (s *Server) handlePreviewRemoval(w http.ResponseWriter, r *http.Request) {
	plan, err := s.acquire.PreviewRemoval(r.Context(), auth.ActorFrom(r.Context()), r.PostForm["job"], nil)
	if err != nil {
		s.finishDownloads(w, r, "/downloads", "", "", err)
		return
	}
	noteOutcome(r, audit.Preview, plan.Reason)
	s.render(w, r, web.Removal(web.RemovalData{Layout: s.layout(r, web.NavDownloads), Removal: plan}))
}

func (s *Server) handleExecuteRemoval(w http.ResponseWriter, r *http.Request) {
	plan, out, err := s.acquire.ExecuteRemoval(r.Context(), auth.ActorFrom(r.Context()), r.PostForm.Get("plan"))
	var jobs []string
	for _, i := range plan.Items {
		jobs = append(jobs, i.Job)
	}
	noteOutcomeOf(r, err, out.Reason, strings.Join(jobs, ","))
	done := "deleted"
	if len(out.Plans) > 0 && err == nil {
		done = "deleting"
	}
	if out.Unchanged > 0 {
		done = "partly"
	}
	s.finishDownloads(w, r, "/downloads", done, out.Reason, err)
}

func (s *Server) handleReleases(w http.ResponseWriter, r *http.Request) {
	ctx, actor := r.Context(), auth.ActorFrom(r.Context())
	list, err := s.acquire.SearchList(ctx, actor, 50)
	d := web.ReleasesData{Searches: list, Feedback: downloadsFeedback(r.URL.Query())}
	if err == nil {
		var found []acquisition.Trace
		if found, err = s.acquire.FoundForGaps(ctx, actor); err == nil {
			q := r.URL.Query()
			kind := mediaKind(q.Get("kind"))
			id, _ := strconv.ParseInt(q.Get("id"), 10, 64)
			season, _ := strconv.Atoi(q.Get("season"))
			d.Found, d.Some = web.GroupFound(found, kind, id, season), kind != ""
		}
	}
	if err == nil {
		d.Indexers, d.Health, err = s.acquire.Indexers(ctx, actor)
	}
	if err != nil {
		s.downloadsFailed(w, r, err)
		return
	}
	d.Layout = s.layout(r, web.NavReleases)
	s.render(w, r, web.Releases(d))
}

func (s *Server) releaseData(r *http.Request) (web.ReleaseData, error) {
	id, err := pathID(r)
	if err != nil {
		return web.ReleaseData{}, domain.ErrNotFound
	}
	d := web.ReleaseData{Layout: s.plainLayout(r), All: r.URL.Query().Get("all") == "1", Feedback: downloadsFeedback(r.URL.Query())}
	d.Result, err = s.acquire.Result(r.Context(), auth.ActorFrom(r.Context()), id)
	d.Asks = s.acquire.CanAsk()
	return d, err
}

func (s *Server) handleRelease(w http.ResponseWriter, r *http.Request) {
	d, err := s.releaseData(r)
	if err != nil {
		s.downloadsFailed(w, r, err)
		return
	}
	d.Layout = s.layout(r, web.NavReleases)
	s.render(w, r, web.Release(d))
}

func (s *Server) handlePartialRelease(w http.ResponseWriter, r *http.Request) {
	d, err := s.releaseData(r)
	if err != nil {
		s.downloadsFailed(w, r, err)
		return
	}
	r = r.WithContext(web.WithMutationEpoch(r.Context(), s.cfg.Gate().Token()))
	s.renderPartialPlain(w, r, web.ReleaseResult(d))
}

// formNumber reads an optional number; anything else than a number is an error.
func formNumber(f url.Values, name string) (int64, error) {
	text := f.Get(name)
	if text == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return 0, acquisition.ErrInvalid
	}
	return n, nil
}

func formCount(f url.Values, name string) (int, error) {
	if f.Get(name) == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(f.Get(name))
	if err != nil {
		return 0, acquisition.ErrInvalid
	}
	return n, nil
}

func (s *Server) handleStartSearch(w http.ResponseWriter, r *http.Request) {
	f := r.PostForm
	id, err := formNumber(f, "id")
	season, seasonErr := formCount(f, "season")
	episode, episodeErr := formCount(f, "episode")
	file, fileErr := formNumber(f, "file")
	var search int64
	term, keep := chosenTerm(f)
	if err = errors.Join(err, seasonErr, episodeErr, fileErr); err == nil {
		search, err = s.acquire.StartSearch(r.Context(), auth.ActorFrom(r.Context()), acquisition.SearchRequest{Kind: mediaKind(f.Get("kind")), TMDBID: id,
			Scope: domain.Scope{Season: season, Episode: episode}, Purpose: domain.Purpose(f.Get("purpose")), File: file, Term: term, Keep: keep, Again: f.Get("again") == "1"})
	}
	if err != nil {
		target := "/releases"
		if from, fromErr := formNumber(f, "from"); fromErr == nil && from > 0 {
			target += "/" + strconv.FormatInt(from, 10)
		}
		s.finishDownloads(w, r, target, "", "", err)
		return
	}
	noteOutcome(r, audit.OK, "search "+strconv.FormatInt(search, 10))
	http.Redirect(w, r, "/releases/"+strconv.FormatInt(search, 10), http.StatusSeeOther)
}

// chosenTerm reads what to ask indexers for. A suggestion somebody has pressed comes after the
// field. Without a change it is an ordinary search, which also asks by number, unless somebody
// wants to remember the term now.
func chosenTerm(f url.Values) (term string, keep bool) {
	for _, v := range f["term"] {
		if v = strings.TrimSpace(v); v != "" {
			term = v
		}
	}
	keep = f.Get("keep") == "1"
	if (!keep || f.Get("kept") == "1") && strings.EqualFold(term, strings.TrimSpace(f.Get("plain"))) {
		return "", false
	}
	return term, keep
}

// handleTermNames suggests terms made of all names TMDB knows for a title.
func (s *Server) handleTermNames(w http.ResponseWriter, r *http.Request) {
	s.suggestTerms(w, r, "tmdb", s.acquire.OtherNames)
}

// handleAskTerm lets a language model suggest terms.
func (s *Server) handleAskTerm(w http.ResponseWriter, r *http.Request) {
	s.suggestTerms(w, r, "ai", s.acquire.AskTerm)
}

func (s *Server) suggestTerms(w http.ResponseWriter, r *http.Request, source string, ask func(context.Context, domain.Actor, int64) ([]string, error)) {
	d, err := s.releaseData(r)
	if err != nil {
		s.downloadsFailed(w, r, err)
		return
	}
	d.Names.Asked = source
	if d.Names.List, err = ask(r.Context(), auth.ActorFrom(r.Context()), d.Result.ID); err != nil {
		s.log.Warn("no terms could be suggested", "source", source, "problem", ai.Problem(err))
		d.Names.Problem = true
	}
	if r.Method == http.MethodPost {
		noteOutcome(r, audit.OK, source)
	}
	if r.Header.Get("HX-Request") == "true" {
		s.renderFragment(w, r, web.TermNames(d))
		return
	}
	d.Layout = s.layout(r, web.NavReleases)
	s.render(w, r, web.Release(d))
}

func (s *Server) handleForgetTerm(w http.ResponseWriter, r *http.Request) {
	f := r.PostForm
	id, err := formNumber(f, "id")
	kind := mediaKind(f.Get("kind"))
	if err == nil {
		err = s.acquire.ForgetTerm(r.Context(), auth.ActorFrom(r.Context()), kind, id)
	}
	target := media.TitlePath(kind, id)
	if from, fromErr := formNumber(f, "from"); fromErr == nil && from > 0 {
		target = "/releases/" + strconv.FormatInt(from, 10)
	}
	s.finishDownloads(w, r, target, "termForgotten", "", err)
}

func (s *Server) handleCancelSearch(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err == nil {
		err = s.acquire.CancelSearch(r.Context(), auth.ActorFrom(r.Context()), id)
	}
	s.finishDownloads(w, r, "/releases/"+strconv.FormatInt(id, 10), "cancelled", "", err)
}

// handleConfirmDownload loads a release somebody has chosen. Sending the form twice
// loads it once.
func (s *Server) handleConfirmDownload(w http.ResponseWriter, r *http.Request) {
	f := r.PostForm
	id, err := formNumber(f, "release")
	target := "/downloads"
	if search, searchErr := formNumber(f, "search"); searchErr == nil && search > 0 {
		target = "/releases/" + strconv.FormatInt(search, 10)
	}
	var receipt acquisition.Receipt
	if err == nil {
		receipt, err = s.acquire.Confirm(r.Context(), auth.ActorFrom(r.Context()), id, f.Get("again") == "1", f.Get("sure") == "1")
	}
	done := "loading"
	if err == nil && receipt.Reason == "" {
		target = "/downloads"
		// From here on the page of the title says how far it is.
		if d, _, lookupErr := s.acquire.Download(r.Context(), auth.ActorFrom(r.Context()), receipt.Download); lookupErr == nil {
			target = media.TitlePath(d.Title.Kind, d.Title.TMDBID) + "#progress"
		}
		if !receipt.Fresh {
			done = "existing"
		}
	}
	noteOutcomeOf(r, err, receipt.Reason, "download "+strconv.FormatInt(receipt.Download, 10))
	s.finishDownloads(w, r, target, done, receipt.Reason, err)
}

func (s *Server) handleConnections(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	// Both services are asked while somebody waits only after a change or on request.
	state, err := s.acquire.Connections(r.Context(), auth.ActorFrom(r.Context()), q.Has("check") || q.Has("done"))
	if err != nil {
		s.downloadsFailed(w, r, err)
		return
	}
	s.render(w, r, web.ConnectionSettings(web.ConnectionsData{Layout: s.layout(r, web.NavSettings), State: state, Settings: s.cfg.Get().Downloads, Feedback: downloadsFeedback(r.URL.Query())}))
}

func (s *Server) handleSaveSABnzbd(w http.ResponseWriter, r *http.Request) {
	f := r.PostForm
	err := s.acquire.Configure(r.Context(), auth.ActorFrom(r.Context()), acquisition.Setup{
		SABnzbd: &acquisition.Connection{URL: f.Get("url"), APIKey: f.Get("key")}, Category: f.Get("category")})
	s.finishDownloads(w, r, "/settings/downloads", "saved", "", err)
}

func (s *Server) handleSaveProwlarr(w http.ResponseWriter, r *http.Request) {
	f := r.PostForm
	reserve, err := strconv.Atoi(strings.TrimSpace(f.Get("reserve")))
	if err != nil {
		err = acquisition.ErrInvalid
	} else {
		err = s.acquire.Configure(r.Context(), auth.ActorFrom(r.Context()), acquisition.Setup{
			Prowlarr: &acquisition.Connection{URL: f.Get("url"), APIKey: f.Get("key")}, Reserve: reserve})
	}
	s.finishDownloads(w, r, "/settings/downloads", "saved", "", err)
}

func (s *Server) handleSafety(w http.ResponseWriter, r *http.Request) {
	d := web.SafetyData{Layout: s.layout(r, web.NavSettings), Safety: s.acquire.Safety(), Feedback: downloadsFeedback(r.URL.Query())}
	d.ReadOnly = s.changes != nil && s.changes.ReadOnly(r.Context())
	s.render(w, r, web.SafetySettings(d))
}

// errSure reports that nobody agreed to files being changed.
var errSure = errors.New("this has to be confirmed")

func (s *Server) handleSaveSafety(w http.ResponseWriter, r *http.Request) {
	v := config.SafetySettings{WhatIf: r.PostForm.Get("what_if") == "1", AgentsMayDelete: r.PostForm.Get("agents_delete") == "1", LoadInPreview: r.PostForm.Get("load") == "1"}
	err := errSure
	if v.WhatIf || !s.acquire.Safety().WhatIf || r.PostForm.Get("sure") == "1" {
		err = s.acquire.SetSafety(r.Context(), auth.ActorFrom(r.Context()), v)
	}
	noteOutcomeOf(r, err, "", "what-if "+onOff(v.WhatIf)+", loading in preview "+onOff(v.LoadInPreview)+", programs may delete "+onOff(v.AgentsMayDelete))
	s.finishDownloads(w, r, "/settings/safety", "saved", "", err)
}

// profileTokens reads the own tokens for programs.
func (s *Server) profileTokens(r *http.Request) web.TokensData {
	var d web.TokensData
	var err error
	actor := auth.ActorFrom(r.Context())
	if d.List, err = s.access.Gate.Accounts.Tokens(r.Context(), actor); err == nil {
		d.Modules, err = s.access.Gate.Accounts.TokenModules(actor)
	}
	if err != nil {
		s.log.Error("tokens unavailable", "err", err)
	}
	return d
}

var tokenErrors = []struct {
	err  error
	code string
}{
	{domain.ErrDuplicate, "duplicate"},
	{auth.ErrTooMany, "many"},
	{auth.ErrInvalidInput, "invalid"},
	{domain.ErrNotFound, "gone"},
}

func (s *Server) tokenCode(err error) string {
	for _, known := range tokenErrors {
		if errors.Is(err, known.err) {
			return known.code
		}
	}
	s.log.Error("token could not be changed", "err", err)
	return "failed"
}

// handleCreateToken shows the new token in its answer. It is stored nowhere, so there
// is no page to come back to.
func (s *Server) handleCreateToken(w http.ResponseWriter, r *http.Request) {
	secret, err := s.access.Gate.Accounts.CreateToken(r.Context(), auth.ActorFrom(r.Context()), r.PostForm.Get("name"), formModules(r), r.PostForm.Get("personal") == "1")
	if errors.Is(err, domain.ErrForbidden) || errors.Is(err, auth.ErrForbidden) {
		http.Error(w, s.translator(r).T("notice.forbidden.message"), http.StatusForbidden)
		return
	}
	d := s.profileData(r)
	if err != nil {
		d.Tokens.Error = s.tokenCode(err)
		noteOutcome(r, outcomeOf(http.StatusBadRequest), d.Tokens.Error)
	} else {
		markAudited(r)
		d.Tokens.New = secret
	}
	w.Header().Set("Cache-Control", "no-store")
	s.render(w, r, web.Profile(d))
}

// handleChangeToken switches modules of an own token. The program keeps its token.
func (s *Server) handleChangeToken(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err == nil {
		err = s.access.Gate.Accounts.ChangeToken(r.Context(), auth.ActorFrom(r.Context()), id, formModules(r))
	}
	if errors.Is(err, auth.ErrForbidden) {
		http.Error(w, s.translator(r).T("notice.forbidden.message"), http.StatusForbidden)
		return
	}
	d := s.profileData(r)
	if err != nil {
		d.Tokens.Error = s.tokenCode(err)
		noteOutcome(r, outcomeOf(http.StatusBadRequest), d.Tokens.Error)
	} else {
		markAudited(r)
		d.Tokens.Changed = true
	}
	s.render(w, r, web.Profile(d))
}

func (s *Server) handleRevokeToken(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err == nil {
		err = s.access.Gate.Accounts.RevokeToken(r.Context(), auth.ActorFrom(r.Context()), id)
	} else {
		err = domain.ErrNotFound
	}
	target := "/profile"
	if r.PostForm.Get("back") == "users" && web.Can(r.Context(), domain.Users) {
		target = "/users"
	}
	switch {
	case err == nil:
		markAudited(r)
	case errors.Is(err, auth.ErrForbidden):
		http.Error(w, s.translator(r).T("notice.forbidden.message"), http.StatusForbidden)
		return
	default:
		noteOutcome(r, outcomeOf(http.StatusBadRequest), s.tokenCode(err))
	}
	http.Redirect(w, r, target+"#tokens", http.StatusSeeOther)
}

// rememberedTerm returns what somebody has chosen to search for a title by.
func (s *Server) rememberedTerm(r *http.Request, searchable bool, kind string, id int64) string {
	if !searchable {
		return ""
	}
	term, err := s.acquire.Remembered(r.Context(), auth.ActorFrom(r.Context()), kind, id)
	if err != nil {
		s.log.Error("search term unavailable", "err", err)
	}
	return term
}

// searchable reports whether the viewer can look for releases.
func (s *Server) searchable(r *http.Request) bool {
	if s.acquire == nil || !web.Can(r.Context(), domain.Download) {
		return false
	}
	_, indexers := s.acquire.Configured()
	return indexers
}
