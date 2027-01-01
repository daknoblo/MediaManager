package server

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/daknoblo/MediaManager/internal/audit"
	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/usage"
	"github.com/daknoblo/MediaManager/internal/web"
)

// storageImportPath takes a copy of the database of enhancer. It also has everything enhancer has
// found at indexers, so it can be large.
const (
	storageImportPath = "/stats/storage/import"
	maxDatabase       = 256 << 20
)

var storageErrors = []struct {
	err  error
	code string
}{
	{usage.ErrForeign, "foreign"},
	{usage.ErrTwice, "twice"},
	{domain.ErrNotFound, "expired"},
}

// storageFailed returns to the import with the reason.
func (s *Server) storageFailed(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, domain.ErrForbidden) {
		http.Error(w, s.translator(r).T("notice.forbidden.message"), http.StatusForbidden)
		return
	}
	code, status := "failed", http.StatusInternalServerError
	for _, known := range storageErrors {
		if errors.Is(err, known.err) {
			code, status = known.code, http.StatusBadRequest
		}
	}
	if code == "failed" && r.Context().Err() == nil {
		s.log.Error("history of enhancer could not be taken over", "err", err)
	}
	noteOutcome(r, outcomeOf(status), code)
	http.Redirect(w, r, storageImportPath+"?error="+code, http.StatusSeeOther)
}

func (s *Server) handleStorage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	folder, _ := strconv.ParseInt(q.Get("library"), 10, 64)
	report, err := s.usage.Report(r.Context(), auth.ActorFrom(r.Context()), usage.Query{Folder: folder, Period: q.Get("period")})
	if err != nil {
		s.filesFailed(w, r, err)
		return
	}
	d := web.StorageData{Layout: s.layout(r, web.NavStats), Report: report}
	if q.Get("done") == "imported" {
		d.Days, _ = strconv.Atoi(q.Get("days"))
		d.Events, _ = strconv.Atoi(q.Get("events"))
		d.Done = true
	}
	s.render(w, r, web.Storage(d))
}

func (s *Server) handleStorageImport(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	d := web.StorageImportData{Layout: s.layout(r, web.NavStats), Forgotten: q.Get("done") == "forgotten"}
	for _, code := range []string{"foreign", "twice", "expired", "failed", "busy", "tooLarge"} {
		if q.Get("error") == code {
			d.Error = code
		}
	}
	var err error
	if d.Taken, err = s.usage.Taken(r.Context(), auth.ActorFrom(r.Context())); err != nil {
		s.filesFailed(w, r, err)
		return
	}
	s.render(w, r, web.StorageImport(d))
}

// handleUploadStorage reads the copy and shows what is in it.
func (s *Server) handleUploadStorage(w http.ResponseWriter, r *http.Request) {
	file, _, err := r.FormFile("file")
	if err != nil {
		s.storageFailed(w, r, usage.ErrForeign)
		return
	}
	defer func() { _ = file.Close() }()
	var rest io.Reader = strings.NewReader("")
	wal, _, err := r.FormFile("wal")
	switch {
	case err == nil:
		defer func() { _ = wal.Close() }()
		rest = wal
	case !errors.Is(err, http.ErrMissingFile):
		s.storageFailed(w, r, usage.ErrForeign)
		return
	}
	found, err := s.usage.PreviewImport(r.Context(), auth.ActorFrom(r.Context()), file, rest)
	if err != nil {
		s.storageFailed(w, r, err)
		return
	}
	noteOutcome(r, audit.Preview, "")
	s.render(w, r, web.StorageImport(web.StorageImportData{Layout: s.layout(r, web.NavStats), Found: &found}))
}

// chosenTargets reads which media folder somebody has chosen for each library.
func chosenTargets(f url.Values) map[int64]int64 {
	out := map[int64]int64{}
	for name := range f {
		if id, ok := strings.CutPrefix(name, "target-"); ok {
			from, err := strconv.ParseInt(id, 10, 64)
			to, toErr := strconv.ParseInt(f.Get(name), 10, 64)
			if err == nil && toErr == nil {
				out[from] = to
			}
		}
	}
	return out
}

// handleApplyStorage stores what was shown. If somebody has chosen other folders since, the
// numbers are shown again first.
func (s *Server) handleApplyStorage(w http.ResponseWriter, r *http.Request) {
	ctx, actor, id, targets := r.Context(), auth.ActorFrom(r.Context()), r.PostForm.Get("id"), chosenTargets(r.PostForm)
	if r.PostForm.Get("show") != "1" {
		done, same, err := s.usage.ApplyImport(ctx, actor, id, targets)
		if err != nil {
			s.storageFailed(w, r, err)
			return
		}
		if same {
			noteOutcome(r, audit.OK, strconv.Itoa(done.Days)+" days, "+strconv.Itoa(done.Events)+" events")
			http.Redirect(w, r, "/stats/storage?done=imported&days="+strconv.Itoa(done.Days)+"&events="+strconv.Itoa(done.Events), http.StatusSeeOther)
			return
		}
	}
	found, err := s.usage.ChooseImport(ctx, actor, id, targets)
	d := web.StorageImportData{Layout: s.layout(r, web.NavStats), Found: &found, Changed: r.PostForm.Get("show") != "1"}
	if errors.Is(err, usage.ErrTwice) {
		d.Error, d.Changed = "twice", false
	} else if err != nil {
		s.storageFailed(w, r, err)
		return
	}
	noteOutcome(r, audit.Preview, "")
	s.render(w, r, web.StorageImport(d))
}

func (s *Server) handleForgetStorage(w http.ResponseWriter, r *http.Request) {
	if err := s.usage.ForgetImport(r.Context(), auth.ActorFrom(r.Context())); err != nil {
		s.storageFailed(w, r, err)
		return
	}
	noteOutcome(r, audit.OK, "")
	http.Redirect(w, r, storageImportPath+"?done=forgotten", http.StatusSeeOther)
}
