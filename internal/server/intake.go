package server

import (
	"cmp"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/daknoblo/MediaManager/internal/audit"
	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/clearing"
	"github.com/daknoblo/MediaManager/internal/disk"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/sorting"
	"github.com/daknoblo/MediaManager/internal/titles"
	"github.com/daknoblo/MediaManager/internal/web"
)

// takeoverPath takes a copy of the database of AutoFileMover, which is larger than other
// requests.
const takeoverPath = "/settings/sorting/import"

// intakeErrors maps the reasons a request about sorting fails to codes for display.
var intakeErrors = []struct {
	err  error
	code string
}{
	{clearing.ErrNothing, "nothing"},
	{clearing.ErrTooMany, "tooMany"},
	{clearing.ErrUnread, "unread"},
	{clearing.ErrSlow, "slow"},
	{clearing.ErrPhrase, "phrase"},
	{clearing.ErrChanged, "changed"},
	{clearing.ErrBusy, "titleBusy"},
	{clearing.ErrInvalid, "invalid"},
	{fileops.ErrMisplaced, "misplaced"},
	{sorting.ErrChanged, "changed"},
	{fileops.ErrStale, "stale"},
	{sorting.ErrLast, "last"},
	{sorting.ErrMisplaced, "misplaced"},
	{sorting.ErrBusy, "busy"},
	{sorting.ErrForeign, "foreign"},
	{sorting.ErrNoAI, "noAI"},
	{errShowAgain, "again"},
	{sorting.ErrTaken, "taken"},
	{sorting.ErrMixed, "mixed"},
	{sorting.ErrInvalid, "invalid"},
	{inventory.ErrInvalid, "invalid"},
	{fileops.ErrPlan, "invalid"},
	{inventory.ErrNotConfigured, "notConfigured"},
	{titles.ErrNotFound, "gone"},
	{titles.ErrBusy, "lookup"},
	{library.ErrLookup, "lookup"},
	{domain.ErrNotFound, "gone"},
	{disk.ErrRoot, "drive"},
	{disk.ErrTimeout, "drive"},
	{disk.ErrIO, "drive"},
	{disk.ErrMissing, "changed"},
	{disk.ErrDenied, "drive"},
	{disk.ErrLink, "invalid"},
}

func (s *Server) intakeCode(r *http.Request, err error) string {
	for _, known := range intakeErrors {
		if errors.Is(err, known.err) {
			return known.code
		}
	}
	if r.Context().Err() == nil {
		s.log.Error("request about sorting failed", "page", r.URL.Path, "err", err)
	}
	return "failed"
}

func (s *Server) intakeFailed(w http.ResponseWriter, r *http.Request, err error) {
	t := s.translator(r)
	if errors.Is(err, domain.ErrForbidden) {
		http.Error(w, t.T("notice.forbidden.message"), http.StatusForbidden)
		return
	}
	code, status := s.intakeCode(r, err), http.StatusBadRequest
	switch code {
	case "failed":
		status = http.StatusInternalServerError
	case "gone":
		status = http.StatusNotFound
	}
	noteOutcome(r, outcomeOf(status), code)
	s.notice(w, r, status, web.NoticeData{T: t, AssetVersion: s.assetVer, Title: t.T("intake.error"), Message: t.T("intake.error." + code), Home: true})
}

// finishIntake ends a change with a redirect that says how it went.
func (s *Server) finishIntake(w http.ResponseWriter, r *http.Request, target, done string, err error) {
	if errors.Is(err, domain.ErrForbidden) {
		s.intakeFailed(w, r, err)
		return
	}
	u, _ := url.Parse(target)
	q := u.Query()
	if err != nil {
		code, status := s.intakeCode(r, err), http.StatusBadRequest
		if code == "failed" {
			status = http.StatusInternalServerError
		}
		noteOutcome(r, outcomeOf(status), code)
		q.Set("error", code)
	} else if done != "" {
		q.Set("done", done)
	}
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusSeeOther)
}

func intakeFeedback(q url.Values) web.Feedback {
	f := web.Feedback{}
	if slices.Contains(web.IntakeDone, q.Get("done")) {
		f.Done = q.Get("done")
	}
	if code := q.Get("error"); code != "" {
		f.Error = "failed"
		if code == "tooLarge" || slices.ContainsFunc(intakeErrors, func(e struct {
			err  error
			code string
		}) bool {
			return e.code == code
		}) {
			f.Error = code
		}
	}
	return f
}

func itemPath(id int64) string { return "/intake/" + strconv.FormatInt(id, 10) }

func (s *Server) handleIntake(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	list, err := s.sorting.List(r.Context(), auth.ActorFrom(r.Context()), q.Get("show"), pageNumber(q), 0)
	if err != nil {
		s.intakeFailed(w, r, err)
		return
	}
	s.render(w, r, web.Intake(web.IntakeData{Layout: s.layout(r, web.NavIntake), List: list, Feedback: intakeFeedback(q)}))
}

func (s *Server) handleIntakeItem(w http.ResponseWriter, r *http.Request) {
	ctx, actor, q := r.Context(), auth.ActorFrom(r.Context()), r.URL.Query()
	id, err := pathID(r)
	d := web.IntakeItemData{Feedback: intakeFeedback(q)}
	if err == nil {
		d.Detail, err = s.sorting.Detail(ctx, actor, id)
	}
	if err != nil {
		s.intakeFailed(w, r, err)
		return
	}
	if q.Has("q") && actor.Can(domain.Sort) {
		d.Searching, d.Kind, d.Query = true, mediaKind(q.Get("kind")), q.Get("q")
		if d.Results, err = s.files.Lookup(ctx, actor, d.Kind, d.Query, 0); err != nil && d.Feedback.Error == "" {
			d.Feedback.Error = s.intakeCode(r, err)
		}
	}
	d.Layout = s.layout(r, web.NavIntake)
	s.render(w, r, web.IntakeItem(d))
}

func (s *Server) handleLookNow(w http.ResponseWriter, r *http.Request) {
	s.sorting.Wake()
	s.finishIntake(w, r, "/intake", "looking", nil)
}

func (s *Server) handleRefreshItem(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err == nil {
		err = s.sorting.Refresh(r.Context(), auth.ActorFrom(r.Context()), id)
	}
	s.finishIntake(w, r, itemPath(id), "refreshed", err)
}

func (s *Server) handleAskItem(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err == nil {
		err = s.sorting.Ask(r.Context(), auth.ActorFrom(r.Context()), id)
	}
	s.finishIntake(w, r, itemPath(id), "asked", err)
}

func (s *Server) handleKeepItem(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	keep := r.PostForm.Get("keep") == "1"
	if err == nil {
		err = s.sorting.Keep(r.Context(), auth.ActorFrom(r.Context()), id, keep)
	}
	done := "kept"
	if !keep {
		done = "refreshed"
	}
	s.finishIntake(w, r, itemPath(id), done, err)
}

func (s *Server) handleItemTitle(w http.ResponseWriter, r *http.Request) {
	ctx, actor := r.Context(), auth.ActorFrom(r.Context())
	id, err := pathID(r)
	kind, number, _ := strings.Cut(r.PostForm.Get("title"), ":")
	switch {
	case err != nil:
	case kind == "automatic":
		err = s.sorting.Forget(ctx, actor, id)
	default:
		tmdb, _ := strconv.ParseInt(number, 10, 64)
		err = s.sorting.Rename(ctx, actor, id, mediaKind(kind), tmdb)
	}
	s.finishIntake(w, r, itemPath(id), "titled", err)
}

// orderOf reads what a person chose for each file. The files are numbered in the form,
// their paths come along.
func orderOf(f url.Values) (sorting.Order, error) {
	o := sorting.Order{Signature: f.Get("signature"), Dir: f.Get("dir"), Files: map[string]sorting.FileChoice{}, Shown: map[string]string{}}
	var err error
	if o.Folder, err = strconv.ParseInt(f.Get("folder"), 10, 64); err != nil && f.Get("folder") != "" {
		return o, sorting.ErrInvalid
	}
	for i, path := range f["path"] {
		at := "." + strconv.Itoa(i)
		c := sorting.FileChoice{Action: f.Get("action" + at), Clash: f.Get("clash" + at)}
		if f.Has("episodes" + at) {
			season, err := strconv.Atoi(strings.TrimSpace(f.Get("season" + at)))
			episodes := episodeNumbers(f.Get("episodes" + at))
			if err != nil || len(episodes) == 0 {
				if c.Action == sorting.ActionMove {
					return o, sorting.ErrInvalid
				}
			} else {
				c.Number, c.Season, c.Episodes = true, season, episodes
			}
		}
		o.Files[path], o.Shown[path] = c, f.Get("target"+at)
	}
	return o, nil
}

func (s *Server) handleSortItem(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	var o sorting.Order
	if err == nil {
		o, err = orderOf(r.PostForm)
	}
	var out sorting.Outcome
	if err == nil {
		out, err = s.sorting.Sort(r.Context(), auth.ActorFrom(r.Context()), id, o)
	}
	if err != nil {
		s.finishIntake(w, r, itemPath(id), "", err)
		return
	}
	done := ""
	switch {
	case out.Reason != "":
		noteOutcome(r, audit.Preview, out.Reason)
	case !out.Started:
		noteOutcome(r, audit.Preview, "confirmation needed")
	default:
		done = "started"
		noteOutcome(r, audit.OK, "plan "+out.Plan.ID)
	}
	if also := r.PostForm["also"]; len(also) > 0 && (out.Started || out.Reason != "") {
		// The rest of a series. What did not work stays in the list.
		if err := s.sortTogether(r, also); err != nil {
			s.finishIntake(w, r, "/intake", "", err)
			return
		}
		s.finishIntake(w, r, "/intake", cmp.Or(done, "preview"), nil)
		return
	}
	s.finishIntake(w, r, "/plans/"+out.Plan.ID, done, nil)
}

func (s *Server) handleRemoveVersions(w http.ResponseWriter, r *http.Request) {
	var ids []int64
	var err error
	for _, v := range r.PostForm["file"] {
		id, convErr := strconv.ParseInt(v, 10, 64)
		if convErr != nil {
			err = sorting.ErrInvalid
		}
		ids = append(ids, id)
	}
	var plan domain.Plan
	if err == nil {
		plan, _, err = s.sorting.RemoveVersions(r.Context(), auth.ActorFrom(r.Context()), ids)
	}
	if err != nil {
		s.intakeFailed(w, r, err)
		return
	}
	noteOutcome(r, audit.Preview, "plan "+plan.ID)
	s.finishIntake(w, r, "/plans/"+plan.ID, "", nil)
}

// planPath reports whether an address can belong to a plan.
func planID(r *http.Request) string {
	id := r.PathValue("id")
	if len(id) > 64 || strings.Trim(id, "abcdefghijklmnopqrstuvwxyz0123456789") != "" {
		return ""
	}
	return id
}

func (s *Server) handlePlan(w http.ResponseWriter, r *http.Request) {
	ctx, actor := r.Context(), auth.ActorFrom(r.Context())
	plan, err := s.changes.Plan(ctx, actor, planID(r))
	if err != nil {
		s.intakeFailed(w, r, err)
		return
	}
	d := web.PlanData{Plan: plan, Feedback: intakeFeedback(r.URL.Query())}
	if plan.State == domain.PlanOpen {
		if d.Reason, err = s.changes.Reason(ctx, actor, plan); err != nil && !errors.Is(err, domain.ErrForbidden) {
			s.intakeFailed(w, r, err)
			return
		}
		d.Forbidden = err != nil
	}
	if plan.Kind == domain.PlanTitles && s.clearing != nil {
		about, err := s.clearing.Shown(ctx, actor, plan)
		if err != nil {
			s.intakeFailed(w, r, err)
			return
		}
		d.Removal = &about
	}
	nav := web.NavChanges
	if plan.State == domain.PlanOpen && plan.Kind == domain.PlanVersions {
		nav = web.NavVersions
	}
	if plan.State == domain.PlanOpen && plan.Kind == domain.PlanTitles {
		nav = web.NavCleanup
	}
	d.Layout = s.layout(r, nav)
	s.render(w, r, web.Plan(d))
}

func (s *Server) handleConfirmPlan(w http.ResponseWriter, r *http.Request) {
	id := planID(r)
	_, reason, err := s.sorting.Confirm(r.Context(), auth.ActorFrom(r.Context()), id)
	done := "started"
	if err == nil && reason != "" {
		noteOutcome(r, audit.Preview, reason)
		done = "preview"
	}
	target := "/plans/" + id
	if errors.Is(err, domain.ErrNotFound) {
		target = "/changes"
	}
	s.finishIntake(w, r, target, done, err)
}

const changesPerPage = 50

func (s *Server) handleChanges(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page := min(pageNumber(q), 100_000)
	list, total, err := s.changes.Changes(r.Context(), auth.ActorFrom(r.Context()), (page-1)*changesPerPage, changesPerPage)
	if err != nil {
		s.intakeFailed(w, r, err)
		return
	}
	strays, err := s.changes.Strays(r.Context(), auth.ActorFrom(r.Context()))
	if err != nil {
		s.intakeFailed(w, r, err)
		return
	}
	balance, err := s.changes.Balance(r.Context(), auth.ActorFrom(r.Context()))
	if err != nil {
		s.intakeFailed(w, r, err)
		return
	}
	s.render(w, r, web.Changes(web.ChangesData{Layout: s.layout(r, web.NavChanges), Balance: balance, List: list, Strays: strays, Number: page, Pages: max(1, (total+changesPerPage-1)/changesPerPage), Feedback: intakeFeedback(q)}))
}

func (s *Server) handleGiveBack(w http.ResponseWriter, r *http.Request) {
	reason, err := s.changes.GiveBack(r.Context(), auth.ActorFrom(r.Context()), r.PostForm.Get("path"))
	done := "returned"
	if reason != "" {
		noteOutcome(r, audit.Preview, reason)
		done = "preview"
	}
	s.finishIntake(w, r, "/changes", done, err)
}

func (s *Server) handleComparison(w http.ResponseWriter, r *http.Request) {
	ctx, q := r.Context(), r.URL.Query()
	outcome := q.Get("outcome")
	if outcome != "open" && !slices.Contains(sorting.Outcomes, outcome) {
		outcome = ""
	}
	c, err := s.sorting.Comparison(ctx, auth.ActorFrom(ctx), outcome, pageNumber(q))
	if err != nil {
		s.intakeFailed(w, r, err)
		return
	}
	s.render(w, r, web.Comparison(web.ComparisonData{Layout: s.layout(r, web.NavCompare), Result: c, Preview: s.sorting.Preview(ctx), Feedback: intakeFeedback(q)}))
}

func (s *Server) handleClearComparison(w http.ResponseWriter, r *http.Request) {
	err := sorting.ErrInvalid
	if r.PostForm.Get("sure") == "1" {
		err = s.sorting.ClearComparison(r.Context(), auth.ActorFrom(r.Context()))
	}
	s.finishIntake(w, r, "/intake/compare", "cleared", err)
}

func (s *Server) handleSortingSettings(w http.ResponseWriter, r *http.Request) {
	ctx, actor := r.Context(), auth.ActorFrom(r.Context())
	d := web.SortingData{Feedback: intakeFeedback(r.URL.Query()), Service: s.ai.Destination(), Preview: s.sorting.Preview(ctx)}
	var err error
	if d.Settings, err = s.sorting.Settings(ctx); err == nil && actor.Administrator() {
		d.Notes, err = s.sorting.Notes(ctx, actor)
	}
	if err != nil {
		s.intakeFailed(w, r, err)
		return
	}
	// Whoever agreed to another service has to agree again.
	d.Settings.UseAI = d.Settings.UseAI && d.Settings.AIService == s.ai.DestinationID()
	d.Layout = s.layout(r, web.NavSettings)
	s.render(w, r, web.SortingSettings(d))
}

func (s *Server) handleSaveSorting(w http.ResponseWriter, r *http.Request) {
	f := r.PostForm
	threshold, err := strconv.Atoi(strings.TrimSpace(f.Get("threshold")))
	quiet, quietErr := strconv.Atoi(strings.TrimSpace(f.Get("quiet")))
	if err = errors.Join(err, quietErr); err != nil {
		err = sorting.ErrInvalid
	}
	if err == nil {
		err = s.sorting.SetSettings(r.Context(), auth.ActorFrom(r.Context()), sorting.Settings{
			Auto: f.Get("auto") == "1", AutoDelete: f.Get("auto_delete") == "1", Threshold: threshold, Quiet: quiet, Rescan: f.Get("rescan") == "1", UseAI: f.Get("use_ai") == "1",
			Ignore: strings.FieldsFunc(f.Get("ignore"), func(r rune) bool { return r == '\n' || r == '\r' }), Context: f.Get("context"),
		})
	}
	noteOutcomeOf(r, err, "", "automatic "+onOff(f.Get("auto") == "1")+", delete remains "+onOff(f.Get("auto_delete") == "1")+", from "+strconv.Itoa(threshold)+" %")
	s.finishIntake(w, r, "/settings/sorting", "saved", err)
}

func (s *Server) handleSaveNote(w http.ResponseWriter, r *http.Request) {
	err := s.sorting.SetNote(r.Context(), auth.ActorFrom(r.Context()), r.PostForm.Get("path"), r.PostForm.Get("note"))
	s.finishIntake(w, r, "/settings/sorting", "noted", err)
}

func (s *Server) handleTakeover(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, web.Takeover(web.TakeoverData{Layout: s.layout(r, web.NavSettings), Feedback: intakeFeedback(r.URL.Query())}))
}

// handleUploadTakeover reads the copy from memory and shows what is in it.
func (s *Server) handleUploadTakeover(w http.ResponseWriter, r *http.Request) {
	fail := func(err error) { s.finishIntake(w, r, takeoverPath, "", err) }
	read := func(field string) ([]byte, error) {
		upload, _, err := r.FormFile(field)
		if err != nil {
			return nil, err
		}
		defer func() { _ = upload.Close() }()
		return io.ReadAll(io.LimitReader(upload, maxUpload+1))
	}
	data, err := read("file")
	if err != nil {
		fail(sorting.ErrForeign)
		return
	}
	wal, err := read("wal")
	if err != nil && !errors.Is(err, http.ErrMissingFile) {
		fail(sorting.ErrForeign)
		return
	}
	t, err := s.sorting.PreviewTakeover(r.Context(), auth.ActorFrom(r.Context()), data, wal, r.FormValue("prefix"))
	if err != nil {
		fail(err)
		return
	}
	noteOutcome(r, audit.Preview, "")
	s.render(w, r, web.Takeover(web.TakeoverData{Layout: s.layout(r, web.NavSettings), Found: &t}))
}

func (s *Server) handleApplyTakeover(w http.ResponseWriter, r *http.Request) {
	f := r.PostForm
	_, err := s.sorting.ApplyTakeover(r.Context(), auth.ActorFrom(r.Context()), f.Get("id"), sorting.TakeoverChoice{
		Threshold: f.Get("threshold") == "1", Ignore: f.Get("ignore") == "1", Context: f.Get("context") == "1", Notes: f.Get("notes") == "1"})
	target := "/settings/sorting"
	if err != nil {
		target = takeoverPath
	}
	s.finishIntake(w, r, target, "taken", err)
}
