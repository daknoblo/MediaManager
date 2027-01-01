package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/chain"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/planning"
	"github.com/daknoblo/MediaManager/internal/web"
)

// planningError maps an error to a message key and a status. Unexpected errors
// are logged; none of them names a title.
func (s *Server) planningError(r *http.Request, err error) (key string, status int) {
	switch {
	case errors.Is(err, domain.ErrForbidden):
		return "notice.forbidden.message", http.StatusForbidden
	case errors.Is(err, planning.ErrInvalid):
		return "planning.invalid", http.StatusBadRequest
	case errors.Is(err, planning.ErrNotFound):
		return "title.notFound", http.StatusNotFound
	case errors.Is(err, planning.ErrNotConfigured):
		return "planning.notConfigured", http.StatusConflict
	case errors.Is(err, planning.ErrListFull):
		return "planning.listFull", http.StatusConflict
	case errors.Is(err, planning.ErrBusy):
		return "planning.busy", http.StatusTooManyRequests
	default:
		if r.Context().Err() == nil {
			s.log.Error("planning request failed", "page", requestLabel(r), "err", err)
		}
		return "planning.unavailable", http.StatusBadGateway
	}
}

func (s *Server) planningFailed(w http.ResponseWriter, r *http.Request, err error) {
	key, status := s.planningError(r, err)
	http.Error(w, s.translator(r).T(key), status)
}

// mediaKind reads the kind of a title from an address or form.
func mediaKind(value string) string {
	switch value {
	case "movie":
		return media.MediaMovie
	case "tv", media.MediaSeries:
		return media.MediaSeries
	default:
		return ""
	}
}

// handleStart greets everybody with their own plans, and accounts that may see
// the library with its state.
func (s *Server) handleStart(w http.ResponseWriter, r *http.Request) {
	ctx, actor := r.Context(), auth.ActorFrom(r.Context())
	d := web.StartData{Layout: s.layout(r, web.NavStart), Configured: s.planning.Configured()}
	events, err := s.planning.Calendar(ctx, actor, planning.CalendarQuery{Days: 30, Scope: planning.ScopeMine})
	if err != nil {
		s.planningFailed(w, r, err)
		return
	}
	seen := map[string]bool{}
	for _, e := range events {
		if key := media.Key(e.Kind, e.TMDBID); !seen[key] && len(d.Events) < 6 {
			seen[key] = true // the next date of each title is enough here
			d.Events = append(d.Events, e)
		}
	}
	entries, err := s.planning.Watchlist(ctx, actor)
	if err != nil {
		s.planningFailed(w, r, err)
		return
	}
	for _, e := range entries {
		switch {
		case e.Status == domain.StatusPlanned:
			d.Planned++
		case e.Status == domain.StatusWatching && len(d.Watching) < 8:
			d.Watching = append(d.Watching, e)
		}
	}
	suggested, err := s.planning.Suggested(ctx, actor, planning.SuggestionQuery{})
	if err != nil {
		s.planningFailed(w, r, err)
		return
	}
	d.Suggested = suggested.Rules[:min(len(suggested.Rules), 6)]
	d.Wishes = actor.Can(domain.Wish)
	if actor.Can(domain.LibraryView) {
		status := s.statusView(ctx, d.Layout.T)
		d.Status = &status
		if d.Files, err = s.files.Totals(ctx, actor); err != nil {
			s.planningFailed(w, r, err)
			return
		}
		if d.Gaps, err = s.gapCount(ctx); err != nil {
			s.log.Error("gaps unavailable", "err", err)
		}
		if s.acquire != nil && actor.Can(domain.Download) {
			if d.Found, err = s.acquire.Improvements(ctx, actor); err != nil {
				s.log.Error("improvements unavailable", "err", err)
			}
		}
	}
	if d.Live, err = s.startLive(r); err != nil {
		s.planningFailed(w, r, err)
		return
	}
	s.render(w, r, web.Start(d))
}

// gapCount counts what is missing: seasons with gaps and movies.
func (s *Server) gapCount(ctx context.Context) (int, error) {
	run, err := s.library.CurrentRun(ctx)
	if err != nil || run == nil {
		return 0, err
	}
	findings, err := s.library.Findings(ctx, run)
	n := 0
	for _, f := range findings {
		n += web.GapParts(f)
	}
	return n, err
}

// startLive collects what waits for the viewer and what is on its way.
func (s *Server) startLive(r *http.Request) (web.StartLiveData, error) {
	ctx, actor, t := r.Context(), auth.ActorFrom(r.Context()), s.translator(r)
	d := web.StartLiveData{T: t, Plain: !actor.Can(domain.LibraryView), Outages: s.outages(ctx, actor)}
	if s.chain != nil {
		d.Board = s.chain.Divide(s.chains(r))
	}
	if s.acquire != nil && !d.Plain {
		_, d.Loads = s.acquire.Configured()
	}
	note := func(href, text string) { d.Notes = append(d.Notes, web.StartNote{Href: href, Text: text}) }
	overview, err := s.history.Overview(ctx, actor)
	if err != nil {
		return d, err
	}
	switch {
	case overview.Import != nil && overview.Import.State == domain.ImportReady:
		note("/history#import", t.T("start.importReady"))
	case overview.Import == nil && overview.Groups > 0:
		note("/history/review", web.Plural(t, "history.openReview", overview.Groups))
	}
	news, err := s.wishes.Counts(ctx, actor)
	if err != nil {
		return d, err
	}
	asked := 0
	for _, c := range d.Board.Asks {
		if c.State == chain.Asked {
			asked++
		}
	}
	if news.Open > asked {
		note("/wishes", web.Plural(t, "start.openWishes", news.Open))
	}
	if news.Unseen > 0 {
		note("/wishes", web.Plural(t, "start.decisions", news.Unseen))
	}
	if actor.Can(domain.LibraryView) && actor.Can(domain.Sort) {
		files, err := s.files.Totals(ctx, actor)
		if err != nil {
			return d, err
		}
		if files.Review > 0 {
			note("/files/review", web.Plural(t, "start.unclearFiles", files.Review))
		}
	}
	if actor.Can(domain.LibraryView) {
		wrong, err := s.files.ConflictCount(ctx, actor)
		if err != nil {
			return d, err
		}
		if wrong > 0 {
			note("/files/differences#other-year", web.Plural(t, "start.conflicts", wrong))
		}
	}
	if n := web.ViewerFrom(ctx).Waiting; n > 0 {
		note("/users", web.Plural(t, "start.waitingUsers", n))
	}
	return d, nil
}

func (s *Server) handlePartialStart(w http.ResponseWriter, r *http.Request) {
	r = s.changing(r)
	d, err := s.startLive(r)
	if err != nil {
		s.planningFailed(w, r, err)
		return
	}
	s.renderPartialPlain(w, r, web.StartLive(d))
}

func (s *Server) handleWatchlist(w http.ResponseWriter, r *http.Request) {
	ctx, actor := r.Context(), auth.ActorFrom(r.Context())
	d := web.WatchlistData{Layout: s.layout(r, web.NavWatchlist), Configured: s.planning.Configured(),
		Kind: mediaKind(r.URL.Query().Get("kind")), Next: map[string]string{}}
	if status := domain.WatchStatus(r.URL.Query().Get("status")); status.Valid() {
		d.Status = status
	}
	var err error
	if d.Entries, err = s.planning.Watchlist(ctx, actor); err != nil {
		s.planningFailed(w, r, err)
		return
	}
	events, err := s.planning.Calendar(ctx, actor, planning.CalendarQuery{Days: 365, Scope: planning.ScopeMine})
	if err != nil {
		s.planningFailed(w, r, err)
		return
	}
	for _, e := range events {
		if key := media.Key(e.Kind, e.TMDBID); d.Next[key] == "" {
			d.Next[key] = e.Date
		}
	}
	s.render(w, s.withChains(r), web.Watchlist(d))
}

func (s *Server) handleSetStatus(w http.ResponseWriter, r *http.Request) {
	kind := mediaKind(r.PostForm.Get("kind"))
	id, _ := strconv.ParseInt(r.PostForm.Get("id"), 10, 64)
	status := domain.WatchStatus(r.PostForm.Get("status"))
	err := s.planning.SetStatus(r.Context(), auth.ActorFrom(r.Context()), kind, id, status)
	if !isHTMX(r) {
		if err != nil {
			s.planningFailed(w, r, err)
			return
		}
		redirectBack(w, r)
		return
	}
	t := s.translator(r)
	if err != nil {
		key, code := s.planningError(r, err)
		noteOutcome(r, outcomeOf(code), "")
		s.renderFragment(w, r, web.FailedChange(t, t.T(key)))
		return
	}
	if r.PostForm.Get("control") == "buttons" {
		s.renderFragment(w, r, web.StatusButtons(t, kind, id, status))
		return
	}
	s.renderFragment(w, r, web.QuickStatus(t, kind, id, status))
}

func (s *Server) handleCalendar(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	days, _ := strconv.Atoi(q.Get("days"))
	query := planning.CalendarQuery{Days: days, Kind: mediaKind(q.Get("kind")), Scope: q.Get("scope")}.Normalize()
	events, err := s.planning.Calendar(r.Context(), auth.ActorFrom(r.Context()), query)
	if err != nil {
		s.planningFailed(w, r, err)
		return
	}
	s.render(w, r, web.Calendar(web.CalendarData{Layout: s.layout(r, web.NavCalendar), Query: query, Events: events,
		Configured: s.planning.Configured(), Region: s.planning.Region()}))
}

func (s *Server) handleProviders(w http.ResponseWriter, r *http.Request) {
	ctx, actor := r.Context(), auth.ActorFrom(r.Context())
	d := web.ProvidersData{Layout: s.layout(r, web.NavProviders), Region: s.planning.Region(), Configured: s.planning.Configured()}
	if r.URL.Query().Get("done") != "" {
		d.Message = d.Layout.T.T("users.done")
	}
	var err error
	if d.Groups, d.Loading, err = s.planning.Providers(ctx, actor); err != nil {
		s.planningFailed(w, r, err)
		return
	}
	if actor.Can(domain.Settings) {
		if d.All, err = s.planning.ProviderList(ctx, actor); err != nil {
			s.planningFailed(w, r, err)
			return
		}
	}
	s.render(w, r, web.Providers(d))
}

func (s *Server) handleChooseProviders(w http.ResponseWriter, r *http.Request) {
	choices := map[string]domain.ProviderChoice{}
	for _, group := range r.PostForm["group"] {
		choices[group] = domain.ProviderChoice{
			Subscribed: slices.Contains(r.PostForm["subscribed"], group),
			Wanted:     slices.Contains(r.PostForm["wanted"], group),
		}
	}
	if err := s.planning.SetProviders(r.Context(), auth.ActorFrom(r.Context()), choices); err != nil {
		s.planningFailed(w, r, err)
		return
	}
	http.Redirect(w, r, "/providers?done=1", http.StatusSeeOther)
}

func (s *Server) handleProviderGroup(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err == nil {
		err = s.planning.SetProviderGroup(r.Context(), auth.ActorFrom(r.Context()), id, r.PostForm.Get("group"))
	}
	if errors.Is(err, domain.ErrNotFound) {
		err = planning.ErrInvalid
	}
	if err != nil {
		s.planningFailed(w, r, err)
		return
	}
	http.Redirect(w, r, "/providers?done=1#provider-groups", http.StatusSeeOther)
}

// discoverFilter reads the filter from an address. Without a submitted filter,
// titles the person already knows are left out.
func discoverFilter(q url.Values) planning.Filter {
	num := func(key string) int { n, _ := strconv.Atoi(q.Get(key)); return n }
	rating, _ := strconv.ParseFloat(q.Get("rating"), 64)
	first := q.Get("f") == ""
	flag := func(key string) bool { return first || q.Get(key) == "1" }
	return planning.Filter{
		Kind: mediaKind(q.Get("kind")), Genre: max(0, num("genre")), YearFrom: num("from"), YearTo: num("to"), MinRating: rating,
		Provider: q.Get("provider"), Subscribed: q.Get("subscribed") == "1", New: q.Get("new") == "1", Sort: q.Get("sort"), Page: num("page"),
		HideOwned: flag("owned"), HideWatched: flag("watched"), HideAbandoned: flag("dropped"),
	}
}

func (s *Server) handleDiscover(w http.ResponseWriter, r *http.Request) {
	if q := strings.TrimSpace(r.URL.Query().Get("q")); q != "" {
		// Looking for a title is the same everywhere, see handleSearch.
		http.Redirect(w, r, "/search?"+url.Values{"q": {q}}.Encode(), http.StatusSeeOther)
		return
	}
	d := web.DiscoverData{Layout: s.layout(r, web.NavDiscover), Configured: s.planning.Configured()}
	var err error
	d.Result, err = s.planning.Discover(r.Context(), auth.ActorFrom(r.Context()), discoverFilter(r.URL.Query()))
	switch {
	case errors.Is(err, domain.ErrForbidden):
		s.planningFailed(w, r, err)
		return
	case errors.Is(err, planning.ErrNotConfigured):
		d.Configured = false
	case err != nil:
		d.ErrorKey, _ = s.planningError(r, err)
	}
	s.render(w, s.withWished(r), web.Discover(d))
}

func (s *Server) handleTitle(w http.ResponseWriter, r *http.Request) {
	ctx, actor := r.Context(), auth.ActorFrom(r.Context())
	kind := mediaKind(r.PathValue("kind"))
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	season := -1
	if v, err := strconv.Atoi(r.URL.Query().Get("season")); err == nil && v >= 0 {
		season = v
	}
	detail, err := s.planning.Title(ctx, actor, kind, id, season)
	if err != nil {
		key, status := s.planningError(r, err)
		t := s.translator(r)
		s.notice(w, r, status, web.NoticeData{T: t, AssetVersion: s.assetVer, Title: t.T("title.unavailable"), Message: t.T(key), Home: true})
		return
	}
	d := web.TitleData{Layout: s.layout(r, ""), Detail: detail, Season: season, Region: s.planning.Region(), WishNotice: wishNotice(r.URL.Query())}
	if d.Wishes, err = s.wishes.Of(ctx, actor, kind, id); err != nil {
		s.log.Error("own wishes unavailable", "err", err)
	}
	if d.Progress, err = s.titleProgress(r, kind, id); err != nil {
		s.log.Error("progress of a title unavailable", "err", err)
	}
	r = r.WithContext(web.WithChains(ctx, d.Progress.Chains))
	d.Feedback, d.Hiding = downloadsFeedback(r.URL.Query()), gapsFeedback(r.URL.Query())
	d.Loading, d.Linked = s.searchable(r), r.URL.Query().Has("linked")
	d.Term = s.rememberedTerm(r, d.Loading, kind, id)
	if back := safeReturnPath(r); back != "/" && back != media.TitlePath(kind, id) {
		d.Back = back
	}
	if actor.Can(domain.LibraryView) {
		state, err := s.library.TitleState(ctx, actor, kind, id)
		if err != nil {
			s.log.Error("library state unavailable", "err", err)
		} else {
			d.Library = &state
		}
		if d.Files, err = s.files.OfTitle(ctx, actor, kind, id); err != nil {
			s.log.Error("files of a title unavailable", "err", err)
		}
		if d.Move, err = s.sorting.Misnamed(ctx, actor, kind, id); err != nil {
			s.log.Error("directories of a title unavailable", "err", err)
		}
		d.Removal = s.removal(ctx, actor, kind, id)
		if s.chain != nil {
			if d.History, err = s.chain.History(ctx, actor, kind, id); err != nil {
				s.log.Error("history of a title unavailable", "err", err)
			}
		}
	}
	s.render(w, r, web.Title(d))
}

func (s *Server) handleTitles(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	list, err := s.library.Titles(r.Context(), auth.ActorFrom(r.Context()), library.ListQuery{Query: q.Get("q"), Kind: mediaKind(q.Get("kind")), Page: page})
	if err != nil {
		s.planningFailed(w, r, err)
		return
	}
	d := web.TitlesData{Layout: s.layout(r, web.NavTitles), List: list}
	for _, src := range s.cfg.Get().Sources {
		d.Sources = d.Sources || (src.Enabled && src.Type != media.Virtual)
	}
	d.Sources = d.Sources || s.library.HasFolders(r.Context())
	s.render(w, r, web.Titles(d))
}
