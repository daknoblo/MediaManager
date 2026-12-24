package server

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/history"
	"github.com/daknoblo/MediaManager/internal/importers"
	"github.com/daknoblo/MediaManager/internal/importers/table"
	"github.com/daknoblo/MediaManager/internal/web"
)

// importPath takes files, which are larger than any other request.
const importPath = "/history/import"

// maxUpload leaves room for the other fields of the form.
const maxUpload = importers.MaxBytes + 64<<10

// historyErrors maps the reasons a request about the history fails to codes for
// display. None of them says anything about a title.
var historyErrors = []struct {
	err  error
	code string
}{
	{importers.ErrFormat, "format"},
	{importers.ErrTooLarge, "tooLarge"},
	{importers.ErrEmpty, "empty"},
	{importers.ErrDates, "dates"},
	{history.ErrNothingNew, "nothingNew"},
	{domain.ErrImportOpen, "open"},
	{history.ErrNotConfigured, "notConfigured"},
	{history.ErrBusy, "busy"},
	{history.ErrServer, "server"},
	{domain.ErrNotFound, "gone"},
	{history.ErrInvalid, "invalid"},
}

func (s *Server) historyCode(r *http.Request, err error) string {
	for _, known := range historyErrors {
		if errors.Is(err, known.err) {
			return known.code
		}
	}
	if r.Context().Err() == nil {
		s.log.Error("history request failed", "page", requestLabel(r), "err", err)
	}
	return "failed"
}

func (s *Server) historyFailed(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, domain.ErrForbidden) {
		http.Error(w, s.translator(r).T("notice.forbidden.message"), http.StatusForbidden)
		return
	}
	code := s.historyCode(r, err)
	status := http.StatusBadRequest
	switch code {
	case "failed":
		status = http.StatusInternalServerError
	case "gone":
		status = http.StatusNotFound
	case "busy":
		status = http.StatusTooManyRequests
	}
	http.Error(w, s.translator(r).T("history.error."+code), status)
}

func pageNumber(q url.Values) int {
	n, _ := strconv.Atoi(q.Get("page"))
	return max(1, n)
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	d := web.HistoryData{Message: q.Get("done")}
	if code := q.Get("error"); code != "" {
		d.Error = "failed"
		for _, known := range historyErrors {
			if known.code == code {
				d.Error = code
			}
		}
	}
	s.renderHistory(w, r, d)
}

func (s *Server) renderHistory(w http.ResponseWriter, r *http.Request, d web.HistoryData) {
	ctx, actor, q := r.Context(), auth.ActorFrom(r.Context()), r.URL.Query()
	d.Layout, d.Configured = s.layout(r, web.NavHistory), s.history.Configured()
	var err error
	if d.Overview, err = s.history.Overview(ctx, actor); err != nil {
		s.historyFailed(w, r, err)
		return
	}
	if d.List, err = s.history.Watched(ctx, actor, mediaKind(q.Get("kind")), q.Get("q"), pageNumber(q)); err != nil {
		s.historyFailed(w, r, err)
		return
	}
	s.render(w, r, web.History(d))
}

// handlePartialHistory shows the progress of the open import.
func (s *Server) handlePartialHistory(w http.ResponseWriter, r *http.Request) {
	o, err := s.history.Overview(r.Context(), auth.ActorFrom(r.Context()))
	if err != nil {
		s.historyFailed(w, r, err)
		return
	}
	s.renderPartialPlain(w, r.WithContext(web.WithMutationEpoch(r.Context(), s.cfg.Gate().Token())), web.ImportState(s.translator(r), o))
}

// handleImport reads the file from memory; it is never written anywhere.
func (s *Server) handleImport(w http.ResponseWriter, r *http.Request) {
	back := func(code string) {
		noteOutcome(r, outcomeOf(http.StatusBadRequest), code)
		http.Redirect(w, r, "/history?error="+code+"#import", http.StatusSeeOther)
	}
	upload, _, err := r.FormFile("file")
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			back("tooLarge")
			return
		}
		back("format")
		return
	}
	defer upload.Close()
	data, err := io.ReadAll(io.LimitReader(upload, importers.MaxBytes+1))
	if err != nil {
		back("format")
		return
	}
	options := importers.Options{Profile: r.FormValue("profile"), Columns: tableColumns(r), From: r.FormValue("from")}
	if order := r.FormValue("dates"); order == "day" || order == "month" {
		first := order == "day"
		options.DayFirst = &first
	}
	result, err := s.history.Import(r.Context(), auth.ActorFrom(r.Context()), data, options)
	var profiles *importers.ProfilesError
	var columns *table.ColumnsError
	switch {
	case err == nil:
		http.Redirect(w, r, "/history#import", http.StatusSeeOther)
	case errors.Is(err, domain.ErrForbidden):
		s.historyFailed(w, r, err)
	case errors.As(err, &profiles):
		noteOutcome(r, outcomeOf(http.StatusBadRequest), "profiles")
		s.renderHistory(w, r, web.HistoryData{Profiles: profiles.Profiles})
	case errors.As(err, &columns):
		noteOutcome(r, outcomeOf(http.StatusBadRequest), "columns")
		s.renderHistory(w, r, web.HistoryData{Table: columns})
	case errors.Is(err, importers.ErrDates):
		noteOutcome(r, outcomeOf(http.StatusBadRequest), "dates")
		d := web.HistoryData{AskDates: true}
		if options.Columns != nil {
			// The answers so far stay, only the file has to be chosen again.
			if d.Table = table.Ask(data); d.Table != nil {
				d.Table.Guess, d.From = options.Columns, options.From
			}
		}
		s.renderHistory(w, r, d)
	case errors.Is(err, history.ErrNothingNew):
		http.Redirect(w, r, "/history?done=nothingNew&known="+strconv.Itoa(result.Known)+"#import", http.StatusSeeOther)
	default:
		back(s.historyCode(r, err))
	}
}

// tableColumns reads what somebody has said about the columns of a table, or nil if nobody
// was asked.
func tableColumns(r *http.Request) map[string]int {
	if r.FormValue("from") == "" {
		return nil
	}
	out := map[string]int{}
	for _, m := range table.Meanings {
		if n, err := strconv.Atoi(r.FormValue("column_" + m)); err == nil {
			out[m] = n
		}
	}
	return out
}

func (s *Server) finishHistory(w http.ResponseWriter, r *http.Request, target, done string, err error) {
	if err == nil {
		http.Redirect(w, r, target+"?done="+done, http.StatusSeeOther)
		return
	}
	if errors.Is(err, domain.ErrForbidden) {
		s.historyFailed(w, r, err)
		return
	}
	code := s.historyCode(r, err)
	outcome := http.StatusBadRequest
	if code == "failed" {
		outcome = http.StatusInternalServerError
	}
	noteOutcome(r, outcomeOf(outcome), code)
	http.Redirect(w, r, target+"?error="+code, http.StatusSeeOther)
}

func (s *Server) handleApplyImport(w http.ResponseWriter, r *http.Request) {
	err := s.history.Apply(r.Context(), auth.ActorFrom(r.Context()), r.PostForm.Get("statuses") == "1")
	s.finishHistory(w, r, "/history", "applied", err)
}

func (s *Server) handleDiscardImport(w http.ResponseWriter, r *http.Request) {
	s.finishHistory(w, r, "/history", "discarded", s.history.Discard(r.Context(), auth.ActorFrom(r.Context())))
}

func (s *Server) handleHistorySettings(w http.ResponseWriter, r *http.Request) {
	err := s.history.Configure(r.Context(), auth.ActorFrom(r.Context()), r.PostForm.Get("statuses") == "1", r.PostForm.Get("jellyfin") == "1")
	s.finishHistory(w, r, "/history", "saved", err)
}

func (s *Server) handleDeleteHistory(w http.ResponseWriter, r *http.Request) {
	if r.PostForm.Get("confirm") != "yes" {
		http.Error(w, "explicit confirmation required", http.StatusBadRequest)
		return
	}
	s.finishHistory(w, r, "/history", "deleted", s.history.Delete(r.Context(), auth.ActorFrom(r.Context())))
}

func (s *Server) handleExportHistory(w http.ResponseWriter, r *http.Request) {
	var out bytes.Buffer
	out.WriteString("\uFEFF") // tells spreadsheets about the encoding
	if err := s.history.Export(r.Context(), auth.ActorFrom(r.Context()), &out); err != nil {
		s.historyFailed(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="mediamanager-history-`+time.Now().Format(time.DateOnly)+`.csv"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(out.Bytes())
}

func (s *Server) handleReview(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	d := web.ReviewData{Layout: s.layout(r, web.NavHistory), Split: q.Get("split") == "1"}
	d.Changed, _ = strconv.Atoi(q.Get("changed"))
	var err error
	if d.List, err = s.history.Review(r.Context(), auth.ActorFrom(r.Context()), pageNumber(q), d.Split); err != nil {
		s.historyFailed(w, r, err)
		return
	}
	s.render(w, r, web.Review(d))
}

// titleChoice reads "tv:12", "movie:12" or "ignore".
func titleChoice(value string) (kind string, id int64, ok bool) {
	if value == "ignore" {
		return "", 0, true
	}
	name, number, _ := strings.Cut(value, ":")
	kind = mediaKind(name)
	id, err := strconv.ParseInt(number, 10, 64)
	return kind, id, err == nil && id > 0 && kind != ""
}

// handleSaveReview records the decisions of a whole page at once. Every card
// names the imported names it stands for and the choice made for them.
func (s *Server) handleSaveReview(w http.ResponseWriter, r *http.Request) {
	var decisions []history.Decision
	for _, card := range r.PostForm["card"] {
		first, _, _ := strings.Cut(card, ",")
		value := r.PostForm.Get("pick-" + first)
		if value == "" {
			continue // later
		}
		kind, id, ok := titleChoice(value)
		if !ok {
			s.historyFailed(w, r, history.ErrInvalid)
			return
		}
		d := history.Decision{Kind: kind, TMDBID: id}
		for _, raw := range strings.Split(card, ",") {
			name, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				s.historyFailed(w, r, history.ErrInvalid)
				return
			}
			d.Names = append(d.Names, name)
		}
		decisions = append(decisions, d)
	}
	changed, err := s.history.Decide(r.Context(), auth.ActorFrom(r.Context()), decisions)
	if err != nil {
		s.historyFailed(w, r, err)
		return
	}
	target := "/history/review?changed=" + strconv.Itoa(changed)
	if r.PostForm.Get("split") == "1" {
		target += "&split=1"
	}
	if r.PostForm.Get("back") == "matches" {
		target = "/history/matches?changed=" + strconv.Itoa(changed)
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) handleReviewSearch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	d := web.ReviewSearchData{Layout: s.layout(r, web.NavHistory), Query: strings.TrimSpace(q.Get("q")), All: q.Get("all"), FromMatches: q.Get("back") == "matches"}
	var err error
	d.Name, d.Results, err = s.history.Search(r.Context(), auth.ActorFrom(r.Context()), id, d.Query)
	if errors.Is(err, history.ErrBusy) || errors.Is(err, history.ErrNotConfigured) || errors.Is(err, history.ErrInvalid) {
		d.Error = s.historyCode(r, err)
	} else if err != nil {
		s.historyFailed(w, r, err)
		return
	}
	// Other names of the same card keep belonging together.
	if d.All != "" && !validList(d.All, r.PathValue("id")) {
		d.All = ""
	}
	s.render(w, r, web.ReviewSearch(d))
}

// validList reports whether raw is a list of numbers that starts with first.
func validList(raw, first string) bool {
	parts := strings.Split(raw, ",")
	for _, p := range parts {
		if _, err := strconv.ParseInt(p, 10, 64); err != nil {
			return false
		}
	}
	return parts[0] == first
}

func (s *Server) handleMatches(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	d := web.MatchesData{Layout: s.layout(r, web.NavHistory)}
	d.Changed, _ = strconv.Atoi(q.Get("changed"))
	var err error
	if d.List, err = s.history.Matches(r.Context(), auth.ActorFrom(r.Context()), q.Get("q"), pageNumber(q)); err != nil {
		s.historyFailed(w, r, err)
		return
	}
	s.render(w, r, web.Matches(d))
}

// handleMediaServerUser shows the accounts of the media servers for one person.
// They are loaded only here: the list of users must not wait for a server.
func (s *Server) handleMediaServerUser(w http.ResponseWriter, r *http.Request) {
	ctx, actor := r.Context(), auth.ActorFrom(r.Context())
	id, err := pathID(r)
	var users []domain.User
	if err == nil {
		users, err = s.access.Gate.Accounts.Users(ctx, actor)
	}
	d := web.ServerLinkData{Layout: s.layout(r, web.NavUsers), Error: r.URL.Query().Get("error") != ""}
	if err == nil {
		err = domain.ErrNotFound
		for _, u := range users {
			if u.ID == id {
				d.User, err = u, nil
			}
		}
	}
	if err == nil {
		d.Servers, err = s.history.Accounts(ctx, actor)
	}
	if err == nil {
		links, linkErr := s.history.Links(ctx, actor)
		d.Links, err = links[id], linkErr
	}
	if err != nil {
		s.historyFailed(w, r, err)
		return
	}
	s.render(w, r, web.ServerLink(d))
}

func (s *Server) handleLinkMediaServer(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err == nil {
		err = s.history.Link(r.Context(), auth.ActorFrom(r.Context()), id, r.PostForm.Get("source"), r.PostForm.Get("account"))
	}
	switch {
	case err == nil:
		http.Redirect(w, r, "/users?done=1", http.StatusSeeOther)
	case errors.Is(err, history.ErrServer):
		s.log.Warn("accounts of a media server unavailable", "err", err)
		noteOutcome(r, outcomeOf(http.StatusBadGateway), "")
		http.Redirect(w, r, "/users/"+strconv.FormatInt(id, 10)+"/media-server?error=1", http.StatusSeeOther)
	default:
		s.historyFailed(w, r, err)
	}
}
