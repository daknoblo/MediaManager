package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/daknoblo/MediaManager/internal/audit"
	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/sorting"
	"github.com/daknoblo/MediaManager/internal/web"
)

// namedOf reads a title TMDB does not know from a form, with the number of an episode if there
// is one.
func namedOf(f url.Values) (n inventory.Named, season int, episodes []int, err error) {
	n.Name = f.Get("title")
	if f.Get("kind") == web.KindDocs {
		n.Kind, n.Docs = media.MediaMovie, true
	} else {
		n.Kind = mediaKind(f.Get("kind"))
	}
	if text := strings.TrimSpace(f.Get("year")); text != "" {
		if n.Year, err = strconv.Atoi(text); err != nil || n.Year == 0 {
			return n, 0, nil, inventory.ErrInvalid
		}
	}
	if text := strings.TrimSpace(f.Get("episodes")); text != "" && (n.Kind == media.MediaSeries || n.Docs) {
		season, err = strconv.Atoi(strings.TrimSpace(f.Get("season")))
		if episodes = episodeNumbers(text); err != nil || len(episodes) == 0 {
			return n, 0, nil, inventory.ErrInvalid
		}
	}
	return n, season, episodes, nil
}

// handleNameItem gives an entry of a download folder a title TMDB does not know, and shows
// where its files would go.
func (s *Server) handleNameItem(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	f := r.PostForm
	var n sorting.Naming
	if err == nil {
		n.Named, n.Season, n.Episodes, err = namedOf(f)
	}
	if err == nil {
		n.Folder, err = strconv.ParseInt(f.Get("folder"), 10, 64)
	}
	for _, v := range f["also"] {
		other, convErr := strconv.ParseInt(v, 10, 64)
		err = errors.Join(err, convErr)
		n.Also = append(n.Also, other)
	}
	if err != nil {
		err = sorting.ErrInvalid
	} else {
		err = s.sorting.Name(r.Context(), auth.ActorFrom(r.Context()), id, n)
	}
	target := itemPath(id)
	if err != nil {
		target += "#own"
	}
	s.finishIntake(w, r, target, "named", err)
}

// handleIntakeFolders suggests directories of a media folder while somebody types.
func (s *Server) handleIntakeFolders(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	folder, _ := strconv.ParseInt(q.Get("folder"), 10, 64)
	names, err := s.sorting.Directories(r.Context(), auth.ActorFrom(r.Context()), folder, q.Get("title"))
	if err != nil {
		// A drive that does not answer must not keep anybody from typing.
		s.log.Debug("directories could not be suggested", "err", err)
	}
	s.renderFragment(w, r, web.OwnFolders(names))
}

// handleNameFile gives files of the library a title TMDB does not know. They stay where they
// are.
func (s *Server) handleNameFile(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		s.filesFailed(w, r, inventory.ErrInvalid)
		return
	}
	f := r.PostForm
	named, season, episodes, err := namedOf(f)
	if err == nil {
		if named.Docs && (len(episodes) > 0 || f.Get("scope") != "") {
			named.Kind = media.MediaSeries // a documentary in several parts
		}
		_, err = s.files.Assign(r.Context(), auth.ActorFrom(r.Context()), inventory.Decision{File: id, Same: f.Get("scope") == "same", Beside: f.Get("scope") == "beside",
			Named: &named, Number: len(episodes) > 0, Season: season, Episodes: episodes})
	}
	page := "/files/" + strconv.FormatInt(id, 10)
	if err != nil {
		page += "/assign"
	}
	s.finishFiles(w, r, page, "named", err)
}

func ownID(r *http.Request) int64 {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return -id
}

func (s *Server) handleOwnTitle(w http.ResponseWriter, r *http.Request) {
	ctx, actor, q := r.Context(), auth.ActorFrom(r.Context()), r.URL.Query()
	title, err := s.files.OwnTitle(ctx, actor, ownID(r))
	if err != nil {
		s.filesFailed(w, r, err)
		return
	}
	if !media.Own(title.TMDBID) {
		// It turned out to be a title of TMDB since.
		http.Redirect(w, r, media.TitlePath(title.Kind, title.TMDBID), http.StatusSeeOther)
		return
	}
	d := web.OwnTitleData{Title: *title, Kind: title.Kind, Query: title.Name, Feedback: feedback(q)}
	view := actor
	if !actor.Can(domain.LibraryView) {
		view = domain.AnyoneActor() // only to find out where it can be watched
	}
	files, err := s.files.OfTitle(ctx, view, title.Kind, title.TMDBID)
	if err != nil {
		s.filesFailed(w, r, err)
		return
	}
	var paths []string
	for _, f := range files.Rows {
		if !f.AdminOnly {
			paths = append(paths, f.Path)
		}
	}
	if d.Watch, err = s.library.OwnReferences(ctx, paths); err != nil {
		s.log.Error("media servers could not be asked about a title", "err", err)
	}
	d.Loading = s.searchable(r)
	d.Term = s.rememberedTerm(r, d.Loading, title.Kind, title.TMDBID)
	if d.Progress, err = s.titleProgress(r, title.Kind, title.TMDBID); err != nil {
		s.log.Error("progress of a title unavailable", "err", err)
	}
	if d.Feedback == (web.Feedback{}) {
		d.Loaded = downloadsFeedback(q)
	}
	if actor.Can(domain.LibraryView) {
		d.Files = files
		d.Removal = s.removal(ctx, actor, title.Kind, title.TMDBID)
		if s.chain != nil {
			if d.History, err = s.chain.History(ctx, actor, title.Kind, title.TMDBID); err != nil {
				s.log.Error("history of a title unavailable", "err", err)
			}
		}
	}
	if q.Has("q") && actor.Can(domain.Sort) {
		d.Searched, d.Kind, d.Query = true, mediaKind(q.Get("kind")), q.Get("q")
		if d.Results, err = s.files.Lookup(ctx, actor, d.Kind, d.Query, title.Year); err != nil && d.Feedback.Error == "" {
			d.Feedback.Error = s.filesCode(r, err)
		}
	}
	d.Layout = s.layout(r, web.NavTitles)
	s.render(w, r, web.OwnTitle(d))
}

// handleLinkTitle connects a title a person has named with one of TMDB. No file is moved.
func (s *Server) handleLinkTitle(w http.ResponseWriter, r *http.Request) {
	id := ownID(r)
	back := media.TitlePath("", id) + "#link"
	kind, number, ok := titleChoice(r.PostForm.Get("title"))
	if id == 0 || !ok || number <= 0 {
		s.finishFiles(w, r, back, "", inventory.ErrInvalid)
		return
	}
	title, err := s.files.Link(r.Context(), auth.ActorFrom(r.Context()), id, kind, number)
	if err != nil {
		s.finishFiles(w, r, back, "", err)
		return
	}
	http.Redirect(w, r, media.TitlePath(title.Kind, title.TMDBID)+"?linked=1", http.StatusSeeOther)
}

// handleTitleFolder shows what giving the directory of a title its new name would do.
func (s *Server) handleTitleFolder(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	plan, _, err := s.sorting.Rehome(r.Context(), auth.ActorFrom(r.Context()), mediaKind(r.PathValue("kind")), id)
	if err != nil {
		s.intakeFailed(w, r, err)
		return
	}
	noteOutcome(r, audit.Preview, "plan "+plan.ID)
	s.finishIntake(w, r, "/plans/"+plan.ID, "", nil)
}

// errShowAgain reports that a further entry would go to another place than was shown.
var errShowAgain = errors.New("the target is another one now")

// sortTogether sorts the further entries of a title a person has named. Each has its own plan,
// so one that is not possible does not keep the others.
func (s *Server) sortTogether(r *http.Request, also []string) error {
	var failed error
	for _, v := range also {
		var e web.Also
		if err := json.Unmarshal([]byte(v), &e); err != nil {
			failed = errors.Join(failed, sorting.ErrInvalid)
			continue
		}
		out, err := s.sorting.Sort(r.Context(), auth.ActorFrom(r.Context()), e.ID, sorting.Order{Signature: e.Signature, Shown: e.Shown})
		if err == nil && !out.Started && out.Reason == "" {
			err = errShowAgain
		}
		failed = errors.Join(failed, err)
	}
	return failed
}
