package server

import (
	"errors"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/daknoblo/MediaManager/internal/ai"
	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/disk"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/quality"
	"github.com/daknoblo/MediaManager/internal/web"
)

// filesErrors maps the reasons a request about media folders fails to codes for
// display. None of them names a file or folder.
var filesErrors = []struct {
	err  error
	code string
}{
	{inventory.ErrOverlap, "overlap"},
	{inventory.ErrInvalid, "invalid"},
	{inventory.ErrNumbers, "numbers"},
	{inventory.ErrBusy, "busy"},
	{library.ErrBusy, "busy"},
	{library.ErrLookup, "lookup"},
	{inventory.ErrNotConfigured, "notConfigured"},
	{ai.ErrNotConfigured, "noAI"},
	{domain.ErrNotFound, "gone"},
	{domain.ErrDuplicate, "overlap"},
	{disk.ErrRoot, domain.ProblemRoot},
	{disk.ErrMissing, domain.ProblemMissing},
	{disk.ErrDenied, domain.ProblemDenied},
	{disk.ErrLink, domain.ProblemLink},
	{disk.ErrTimeout, domain.ProblemTimeout},
	{disk.ErrPath, "invalid"},
	{disk.ErrIO, domain.ProblemIO},
}

func (s *Server) filesCode(r *http.Request, err error) string {
	for _, known := range filesErrors {
		if errors.Is(err, known.err) {
			return known.code
		}
	}
	if r.Context().Err() == nil {
		s.log.Error("request about media folders failed", "page", r.URL.Path, "err", err)
	}
	return "failed"
}

func (s *Server) filesFailed(w http.ResponseWriter, r *http.Request, err error) {
	t := s.translator(r)
	if errors.Is(err, domain.ErrForbidden) {
		http.Error(w, t.T("notice.forbidden.message"), http.StatusForbidden)
		return
	}
	code, status := s.filesCode(r, err), http.StatusBadRequest
	switch code {
	case "failed":
		status = http.StatusInternalServerError
	case "gone":
		status = http.StatusNotFound
	}
	s.notice(w, r, status, web.NoticeData{T: t, AssetVersion: s.assetVer, Title: t.T("files.error"), Message: t.T("files.error." + code), Home: true})
}

// finishFiles ends a change with a redirect that says how it went.
func (s *Server) finishFiles(w http.ResponseWriter, r *http.Request, target, done string, err error) {
	page, anchor, _ := strings.Cut(target, "#")
	join := "?"
	if strings.Contains(page, "?") {
		join = "&"
	}
	if anchor != "" {
		anchor = "#" + anchor
	}
	if err == nil {
		http.Redirect(w, r, page+join+"done="+url.QueryEscape(done)+anchor, http.StatusSeeOther)
		return
	}
	if errors.Is(err, domain.ErrForbidden) {
		s.filesFailed(w, r, err)
		return
	}
	code := s.filesCode(r, err)
	outcome := http.StatusBadRequest
	if code == "failed" {
		outcome = http.StatusInternalServerError
	}
	noteOutcome(r, outcomeOf(outcome), code)
	http.Redirect(w, r, page+join+"error="+code+anchor, http.StatusSeeOther)
}

// feedback reads the result of the last change from the address.
func feedback(q url.Values) web.Feedback {
	f := web.Feedback{}
	for _, done := range web.FilesDone {
		if q.Get("done") == done {
			f.Done = done
		}
	}
	if code := q.Get("error"); code != "" {
		f.Error = "failed"
		for _, known := range filesErrors {
			if known.code == code {
				f.Error = code
			}
		}
	}
	return f
}

func fileQuery(q url.Values) inventory.FileQuery {
	out := inventory.FileQuery{Query: q.Get("q"), Show: q.Get("show"), Lines: wanted(q["lines"]), Codecs: wanted(q["codec"]), Ranges: wanted(q["range"]), Languages: wanted(q["language"]), Formats: wanted(q["format"]),
		Least: gigabytes(q.Get("min")), Most: gigabytes(q.Get("max")), Better: q.Get("better") == "1", Sort: q.Get("sort"), Reverse: q.Get("reverse") == "1", Page: pageNumber(q)}
	for _, v := range wanted(q["folder"]) {
		if v == web.LibraryFolders {
			out.Library = true
		} else if id, err := strconv.ParseInt(v, 10, 64); err == nil && id > 0 {
			out.Folders = append(out.Folders, id)
		}
	}
	return out
}

// wanted returns the values of a filter, each once.
func wanted(list []string) []string {
	var out []string
	for _, v := range list {
		if v = strings.TrimSpace(v); v != "" && len(v) <= 100 && len(out) < 100 && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// gigabytes reads a size somebody has typed, with a comma or a point.
func gigabytes(text string) int64 {
	v, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(text), ",", "."), 64)
	if err != nil || !(v > 0) || v > 1e6 {
		return 0
	}
	return int64(math.Round(v * 1e9))
}

func (s *Server) handleFiles(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	list, err := s.files.Files(r.Context(), auth.ActorFrom(r.Context()), fileQuery(q))
	if err != nil {
		s.filesFailed(w, r, err)
		return
	}
	s.render(w, r, web.Files(web.FilesData{Layout: s.layout(r, web.NavFiles), List: list, Feedback: feedback(q), Root: s.files.Root()}))
}

// handlePartialFiles shows how far a scan is.
func (s *Server) handlePartialFiles(w http.ResponseWriter, r *http.Request) {
	list, err := s.files.Files(r.Context(), auth.ActorFrom(r.Context()), inventory.FileQuery{})
	if err != nil {
		s.filesFailed(w, r, err)
		return
	}
	s.renderPartialPlain(w, r.WithContext(web.WithMutationEpoch(r.Context(), s.cfg.Gate().Token())), web.FilesState(s.translator(r), list))
}

func (s *Server) handleFile(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	var detail inventory.FileDetail
	if err == nil {
		detail, err = s.files.File(r.Context(), auth.ActorFrom(r.Context()), id)
	}
	if err != nil {
		s.filesFailed(w, r, err)
		return
	}
	s.render(w, r, web.File(web.FileData{Layout: s.layout(r, web.NavFiles), Loading: s.searchable(r), Detail: detail, Feedback: feedback(r.URL.Query())}))
}

func (s *Server) handleFileReview(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	list, err := s.files.Review(r.Context(), auth.ActorFrom(r.Context()), pageNumber(q))
	if err != nil {
		s.filesFailed(w, r, err)
		return
	}
	s.render(w, r, web.FileReview(web.FileReviewData{Layout: s.layout(r, web.NavFiles), List: list, Feedback: feedback(q)}))
}

func (s *Server) handleChooseTitle(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	id, err := pathID(r)
	d := web.ChooseTitleData{Feedback: feedback(q)}
	if err == nil {
		d.Choice, err = s.files.Choose(r.Context(), auth.ActorFrom(r.Context()), id, mediaKind(q.Get("kind")), q.Get("q"))
	}
	if err != nil {
		s.filesFailed(w, r, err)
		return
	}
	d.Layout = s.layout(r, web.NavFiles)
	s.render(w, r, web.ChooseTitle(d))
}

// episodeNumbers reads "3", "3,4" or "3-5".
func episodeNumbers(text string) []int {
	var out []int
	for part := range strings.SplitSeq(text, ",") {
		first, last, ranged := strings.Cut(strings.TrimSpace(part), "-")
		from, err := strconv.Atoi(strings.TrimSpace(first))
		if err != nil {
			return nil
		}
		to := from
		if ranged {
			if to, err = strconv.Atoi(strings.TrimSpace(last)); err != nil || to < from || to-from > 100 {
				return nil
			}
		}
		for n := from; n <= to; n++ {
			out = append(out, n)
		}
	}
	return out
}

func (s *Server) handleAssignFile(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		s.filesFailed(w, r, inventory.ErrInvalid)
		return
	}
	d := inventory.Decision{File: id, Same: r.PostForm.Get("same") == "1"}
	switch choice := r.PostForm.Get("title"); choice {
	case "ignore":
		d.Ignore = true
	case "reset":
		d.Reset = true
	default:
		var ok bool
		if d.Kind, d.TMDBID, ok = titleChoice(choice); !ok {
			s.finishFiles(w, r, "/files/"+strconv.FormatInt(id, 10)+"/assign", "", inventory.ErrInvalid)
			return
		}
	}
	if text := strings.TrimSpace(r.PostForm.Get("episodes")); text != "" {
		season, seasonErr := strconv.Atoi(strings.TrimSpace(r.PostForm.Get("season")))
		d.Number, d.Season, d.Episodes = true, season, episodeNumbers(text)
		if seasonErr != nil || d.Episodes == nil {
			s.finishFiles(w, r, "/files/"+strconv.FormatInt(id, 10)+"/assign", "", inventory.ErrInvalid)
			return
		}
	}
	_, err = s.files.Assign(r.Context(), auth.ActorFrom(r.Context()), d)
	target := "/files/review"
	switch {
	case err != nil:
		target = "/files/" + strconv.FormatInt(id, 10) + "/assign"
	case r.PostForm.Get("back") == "file":
		target = "/files/" + strconv.FormatInt(id, 10)
	}
	s.finishFiles(w, r, target, "assigned", err)
}

func (s *Server) handleDifferences(w http.ResponseWriter, r *http.Request) {
	list, err := s.library.Differences(r.Context(), auth.ActorFrom(r.Context()))
	if err != nil {
		s.filesFailed(w, r, err)
		return
	}
	conflicts, err := s.files.Conflicts(r.Context(), auth.ActorFrom(r.Context()))
	if err != nil {
		s.filesFailed(w, r, err)
		return
	}
	s.render(w, r, web.Differences(web.DifferencesData{Layout: s.layout(r, web.NavFiles), List: list, Conflicts: conflicts}))
}

func (s *Server) handleScanFiles(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PostForm.Get("folder"), 10, 64)
	err := s.files.Scan(r.Context(), auth.ActorFrom(r.Context()), id)
	if back := fromProgress(r); err == nil && back != "/downloads" {
		s.finishFiles(w, r, back, "reading", nil)
		return
	}
	s.finishFiles(w, r, filesPage(r), "scanning", err)
}

func (s *Server) handleCancelScanFiles(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PostForm.Get("folder"), 10, 64)
	s.finishFiles(w, r, filesPage(r), "cancelled", s.files.Cancel(r.Context(), auth.ActorFrom(r.Context()), id))
}

// filesPage is where a scan was started.
func filesPage(r *http.Request) string {
	if r.PostForm.Get("back") == "folders" {
		return "/folders"
	}
	return "/files"
}

func (s *Server) handleVersions(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	kind, id, _ := titleChoice(q.Get("title"))
	title := ""
	if id > 0 {
		title = web.TitleChoice(kind, id)
	}
	list, err := s.files.VersionsOf(r.Context(), auth.ActorFrom(r.Context()), kind, id, pageNumber(q))
	if err != nil {
		s.filesFailed(w, r, err)
		return
	}
	s.render(w, r, web.Versions(web.VersionsData{Layout: s.layout(r, web.NavVersions), List: list, Title: title, Feedback: feedback(q), AIReady: s.ai.Ready(), Azure: s.ai.Azure()}))
}

func (s *Server) handleAskAdvice(w http.ResponseWriter, r *http.Request) {
	page, _ := strconv.Atoi(r.PostForm.Get("page"))
	err := s.files.AskAdvice(r.Context(), auth.ActorFrom(r.Context()), r.PostForm.Get("group"), s.locale(r))
	target := url.Values{"page": {strconv.Itoa(max(1, page))}}
	if kind, id, ok := titleChoice(r.PostForm.Get("title")); ok && id > 0 {
		target.Set("title", web.TitleChoice(kind, id))
	}
	s.finishFiles(w, r, "/versions?"+target.Encode(), "asked", err)
}

func (s *Server) handleQuality(w http.ResponseWriter, r *http.Request) {
	p, err := s.files.Profile(r.Context(), auth.ActorFrom(r.Context()))
	if err != nil {
		s.filesFailed(w, r, err)
		return
	}
	s.render(w, r, web.Quality(web.QualityData{Layout: s.layout(r, web.NavSettings), Profile: p, Feedback: feedback(r.URL.Query()), Service: s.ai.Destination()}))
}

func (s *Server) handleSaveQuality(w http.ResponseWriter, r *http.Request) {
	f := r.PostForm
	height, heightErr := strconv.Atoi(f.Get("height"))
	percent, percentErr := strconv.Atoi(strings.TrimSpace(f.Get("percent")))
	p := quality.Profile{Height: height, Exact: f.Get("exact") == "1", KeepRange: f.Get("range") == "1", Language: f.Get("language"), KeepLanguages: f.Get("languages") == "1",
		Codec: f.Get("codec"), MinPercent: percent, AI: f.Get("ai") == "1"}
	err := errors.Join(heightErr, percentErr)
	if err != nil {
		err = inventory.ErrInvalid
	} else {
		err = s.files.SetProfile(r.Context(), auth.ActorFrom(r.Context()), p)
	}
	s.finishFiles(w, r, "/quality", "saved", err)
}

func (s *Server) handleFolders(w http.ResponseWriter, r *http.Request) {
	ctx, actor, q := r.Context(), auth.ActorFrom(r.Context()), r.URL.Query()
	list, err := s.files.Folders(ctx, actor)
	if err != nil {
		s.filesFailed(w, r, err)
		return
	}
	d := web.FoldersData{List: list, Feedback: feedback(q), Choose: strings.Trim(q.Get("choose"), "/"), Progress: s.files.Progress(actor)}
	if list.Mounted {
		if d.Browser, err = s.files.Browse(ctx, actor, q.Get("path")); err != nil {
			s.filesFailed(w, r, err)
			return
		}
	}
	d.Layout = s.layout(r, web.NavSettings)
	s.render(w, r, web.Folders(d))
}

func (s *Server) handleAddFolder(w http.ResponseWriter, r *http.Request) {
	path := strings.Trim(r.PostForm.Get("path"), "/")
	_, err := s.files.AddFolder(r.Context(), auth.ActorFrom(r.Context()), path, domain.FolderRole(r.PostForm.Get("role")), r.PostForm.Get("hidden") == "1")
	target := "/folders"
	if err != nil {
		if i := strings.LastIndexByte(path, '/'); i > 0 {
			target += "?path=" + url.QueryEscape(path[:i])
		}
	}
	s.finishFiles(w, r, target, "folderAdded", err)
}

func (s *Server) handleUpdateFolder(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err == nil {
		err = s.files.UpdateFolder(r.Context(), auth.ActorFrom(r.Context()), id, domain.FolderRole(r.PostForm.Get("role")), r.PostForm.Get("hidden") == "1")
	}
	if err == nil && s.clearing != nil {
		err = s.clearing.Spare(r.Context(), auth.ActorFrom(r.Context()), id, r.PostForm.Get("spared") == "1")
	}
	s.finishFiles(w, r, "/folders", "folderSaved", err)
}

func (s *Server) handleRemoveFolder(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err == nil {
		err = s.files.RemoveFolder(r.Context(), auth.ActorFrom(r.Context()), id)
	}
	s.finishFiles(w, r, "/folders", "folderRemoved", err)
}

func (s *Server) handleAcceptMissing(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err == nil {
		_, err = s.files.AcceptMissing(r.Context(), auth.ActorFrom(r.Context()), id)
	}
	s.finishFiles(w, r, "/folders", "accepted", err)
}

func (s *Server) handleFolderInterval(w http.ResponseWriter, r *http.Request) {
	hours, err := strconv.Atoi(r.PostForm.Get("hours"))
	if err != nil {
		err = inventory.ErrInvalid
	} else {
		err = s.files.SetInterval(r.Context(), auth.ActorFrom(r.Context()), hours)
	}
	s.finishFiles(w, r, "/folders", "saved", err)
}
