package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/web"
)

// collectionPath takes the collection of waim, which MediaManager began as, or of another
// installation.
const collectionPath = "/collection/import"

func (s *Server) handleCollectionImport(w http.ResponseWriter, r *http.Request) {
	back := func(code string) {
		noteOutcome(r, outcomeOf(http.StatusBadRequest), code)
		http.Redirect(w, r, "/collection?error="+code+"#import", http.StatusSeeOther)
	}
	upload, _, err := r.FormFile("file")
	if err != nil {
		back("format")
		return
	}
	defer upload.Close()
	added, known, err := s.library.TrackAll(r.Context(), auth.ActorFrom(r.Context()), upload)
	switch {
	case errors.Is(err, library.ErrFormat):
		back("format")
	case err != nil:
		s.collectionError(w, r, err)
	default:
		s.changedCatalog()
		http.Redirect(w, r, "/collection?added="+strconv.Itoa(added)+"&known="+strconv.Itoa(known)+"#import", http.StatusSeeOther)
	}
}

func (s *Server) handleCollection(w http.ResponseWriter, r *http.Request) {
	t := s.translator(r)
	entries, revision, err := s.library.Tracked(r.Context())
	if err != nil {
		http.Error(w, t.T("sources.storeError"), 500)
		return
	}
	d := web.CollectionData{Layout: s.layout(r, web.NavCollection), Entries: entries, Query: strings.TrimSpace(r.URL.Query().Get("q")), Kind: r.URL.Query().Get("kind"), Configured: s.cfg.Get().TMDB.APIKey != ""}
	if d.Kind != media.Series {
		d.Kind = media.Movie
	}
	if q := r.URL.Query(); q.Get("added") != "" {
		added, _ := strconv.Atoi(q.Get("added"))
		known, _ := strconv.Atoi(q.Get("known"))
		d.Taken = t.T("sources.taken", added, known)
	} else if code := q.Get("error"); code != "" {
		d.Failed = "format"
		if code == "tooLarge" || code == "busy" {
			d.Failed = code
		}
	}
	run, err := s.currentRun(r.Context())
	if err != nil {
		http.Error(w, t.T("sources.storeError"), 500)
		return
	}
	latest, err := s.library.LatestRun(r.Context())
	if err != nil {
		http.Error(w, t.T("sources.storeError"), 500)
		return
	}
	actor := auth.ActorFrom(r.Context())
	if actor.Can(domain.LibraryView) {
		d.Revision = revision
		d.Updating = run == nil || run.Metadata.Pending || run.Metadata.Revision != revision || s.sched.Running()
		d.Ownership = s.library.Ownership(entries, run, latest, d.Updating)
		hidden, err := s.library.Hidden(r.Context(), actor)
		if err != nil {
			http.Error(w, t.T("sources.storeError"), 500)
			return
		}
		d.Hidden = map[string]bool{}
		for _, v := range hidden {
			if v.Season == media.AllOf && v.Kind != media.KindCollection && v.State != library.HiddenWished {
				d.Hidden[media.Key(v.Kind, v.TMDBID)] = true
			}
		}
	} else {
		// Everybody may know whether a title is there, but not what is missing.
		owned, err := s.library.Owned(r.Context())
		if err != nil {
			http.Error(w, t.T("sources.storeError"), 500)
			return
		}
		d.Ownership = map[string]string{}
		for _, e := range entries {
			if key := media.Key(e.Type, e.TMDBID); owned[key] {
				d.Ownership[key] = media.OwnershipYes
			}
		}
	}
	// Searching only serves adding titles and spends the shared TMDB budget.
	if d.Query != "" && d.Configured && actor.Can(domain.Download) {
		if len(d.Query) > 200 {
			d.Message = t.T("sources.searchError")
		} else {
			results, err := s.library.Search(r.Context(), actor, d.Kind, d.Query)
			if errors.Is(err, library.ErrBusy) {
				d.Message = t.T("planning.busy")
			} else if err != nil {
				d.Message = t.T("sources.searchError")
			} else {
				d.Results = results
				d.Searched = true
			}
		}
	}
	s.render(w, r, web.Collection(d))
}

func watchIdentity(r *http.Request) (media.VirtualEntry, error) {
	if err := r.ParseForm(); err != nil {
		return media.VirtualEntry{}, err
	}
	id, err := strconv.ParseInt(r.FormValue("id"), 10, 64)
	if id <= 0 || (r.FormValue("kind") != media.Movie && r.FormValue("kind") != media.Series) {
		return media.VirtualEntry{}, strconv.ErrSyntax
	}
	return media.VirtualEntry{Type: r.FormValue("kind"), TMDBID: id}, err
}

func (s *Server) handleWatchAdd(w http.ResponseWriter, r *http.Request) {
	entry, err := watchIdentity(r)
	if err != nil {
		http.Error(w, "invalid media identity", 400)
		return
	}
	entry, err = s.library.Track(r.Context(), auth.ActorFrom(r.Context()), entry.Type, entry.TMDBID)
	if err != nil {
		s.collectionError(w, r, err)
		return
	}
	s.changedCatalog()
	if r.Header.Get("X-MM-Collection-Async") == "true" {
		s.respondWatchAdded(w, r, entry)
		return
	}
	redirectBack(w, r)
}

func (s *Server) collectionError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	case errors.Is(err, library.ErrBusy):
		http.Error(w, s.translator(r).T("planning.busy"), http.StatusTooManyRequests)
	case errors.Is(err, library.ErrLookup):
		http.Error(w, s.translator(r).T("sources.searchError"), http.StatusBadGateway)
	default:
		s.log.Error("collection change failed", "err", err)
		http.Error(w, s.translator(r).T("sources.storeError"), http.StatusInternalServerError)
	}
}

func (s *Server) respondWatchAdded(w http.ResponseWriter, r *http.Request, entry media.VirtualEntry) {
	entries, revision, err := s.library.Tracked(r.Context())
	if err != nil {
		s.log.Error("collection add response could not load saved entries", "err", err)
		http.Error(w, s.translator(r).T("sources.storeError"), http.StatusInternalServerError)
		return
	}
	// Idempotent additions must use the existing saved metadata, not overwrite
	// a previously tracked entry with a newly fetched display title.
	for _, saved := range entries {
		if saved.Type == entry.Type && saved.TMDBID == entry.TMDBID {
			entry = saved
			break
		}
	}
	var html bytes.Buffer
	if err := web.CollectionAddedEntry(s.translator(r), entry).Render(s.provenanceRequest(r).Context(), &html); err != nil {
		s.log.Error("collection add response render failed", "err", err)
		http.Error(w, s.translator(r).T("sources.storeError"), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewEncoder(w).Encode(struct {
		Kind      string `json:"kind"`
		ID        int64  `json:"id"`
		Count     int    `json:"count"`
		Revision  int64  `json:"revision"`
		EntryHTML string `json:"entryHTML"`
	}{entry.Type, entry.TMDBID, len(entries), revision, html.String()}); err != nil {
		s.log.Error("collection add response failed", "err", err)
	}
}

func (s *Server) handleWatchRemove(w http.ResponseWriter, r *http.Request) {
	entry, err := watchIdentity(r)
	if err != nil {
		http.Error(w, "invalid media identity", 400)
		return
	}
	if err := s.library.Untrack(r.Context(), auth.ActorFrom(r.Context()), entry.Type, entry.TMDBID); err != nil {
		s.collectionError(w, r, err)
		return
	}
	s.changedCatalog()
	redirectBack(w, r)
}
