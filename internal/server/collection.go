package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/connectors/tmdb"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/tmdbcache"
	"github.com/daknoblo/MediaManager/internal/web"
)

func (s *Server) tmdbClient() *tmdb.Client {
	cfg := s.cfg.Get()
	return tmdb.New(cfg.TMDB.APIKey, cfg.TMDB.Language, cfg.TMDB.Region, cfg.Scan.TMDBRateLimitRPS).WithCache(tmdbcache.New(s.store))
}

func (s *Server) handleCollection(w http.ResponseWriter, r *http.Request) {
	t := s.translator(r)
	entries, revision, err := s.store.VirtualEntries(r.Context())
	if err != nil {
		http.Error(w, t.T("sources.storeError"), 500)
		return
	}
	d := web.CollectionData{Layout: s.layout(r, "collection"), Entries: entries, Revision: revision, Query: strings.TrimSpace(r.URL.Query().Get("q")), Kind: r.URL.Query().Get("kind"), Configured: s.cfg.Get().TMDB.APIKey != ""}
	if d.Kind != media.Series {
		d.Kind = media.Movie
	}
	run, err := s.currentRun(r.Context())
	if err != nil {
		http.Error(w, t.T("sources.storeError"), 500)
		return
	}
	latest, err := s.store.LatestRun(r.Context())
	if err != nil {
		http.Error(w, t.T("sources.storeError"), 500)
		return
	}
	d.Updating = run == nil || run.Metadata.Pending || run.Metadata.Revision != revision || s.sched.Running()
	actor := auth.ActorFrom(r.Context())
	if actor.Can(domain.LibraryView) {
		d.Ownership = collectionOwnership(entries, run, latest, s.cfg.Get().Scan.IncludeSpecials, d.Updating, time.Now())
	}
	// Searching only serves adding titles and spends the shared TMDB budget.
	if d.Query != "" && d.Configured && actor.Can(domain.Download) {
		if len(d.Query) > 200 {
			d.Message = t.T("sources.searchError")
		} else {
			results, err := s.tmdbClient().SearchTitles(r.Context(), d.Kind, d.Query)
			if err != nil {
				d.Message = t.T("sources.searchError")
			} else {
				for _, item := range results {
					d.Results = append(d.Results, store.VirtualEntry{Type: d.Kind, TMDBID: item.ID, Title: item.DisplayTitle(), Year: yearNumber(item.Year()), Poster: item.PosterPath})
				}
				d.Searched = true
			}
		}
	}
	s.render(w, r, web.Collection(d))
}

func yearNumber(s string) int {
	if len(s) >= 4 {
		n, _ := strconv.Atoi(s[:4])
		return n
	}
	return 0
}

func watchIdentity(r *http.Request) (store.VirtualEntry, error) {
	if err := r.ParseForm(); err != nil {
		return store.VirtualEntry{}, err
	}
	id, err := strconv.ParseInt(r.FormValue("id"), 10, 64)
	if id <= 0 || (r.FormValue("kind") != media.Movie && r.FormValue("kind") != media.Series) {
		return store.VirtualEntry{}, strconv.ErrSyntax
	}
	return store.VirtualEntry{Type: r.FormValue("kind"), TMDBID: id}, err
}

func (s *Server) handleWatchAdd(w http.ResponseWriter, r *http.Request) {
	entry, err := watchIdentity(r)
	if err != nil {
		http.Error(w, "invalid media identity", 400)
		return
	}
	td := s.tmdbClient()
	if entry.Type == media.Movie {
		m, e := td.Movie(r.Context(), entry.TMDBID)
		err = e
		if err == nil && m.ID != entry.TMDBID {
			err = strconv.ErrSyntax
		}
		entry.Title, entry.Year, entry.Poster = m.Title, yearNumber(m.ReleaseDate), m.PosterPath
	} else {
		tv, e := td.TV(r.Context(), entry.TMDBID)
		err = e
		if err == nil && tv.ID != entry.TMDBID {
			err = strconv.ErrSyntax
		}
		entry.Title, entry.Year, entry.Poster = tv.Name, yearNumber(tv.FirstAirDate), tv.PosterPath
	}
	if err != nil {
		http.Error(w, s.translator(r).T("sources.searchError"), http.StatusBadGateway)
		return
	}
	if err := s.store.MutateVirtual(r.Context(), entry, false); err != nil {
		http.Error(w, s.translator(r).T("sources.storeError"), 500)
		return
	}
	s.changedCatalog()
	if r.Header.Get("X-MM-Collection-Async") == "true" {
		s.respondWatchAdded(w, r, entry)
		return
	}
	redirectBack(w, r)
}

func (s *Server) respondWatchAdded(w http.ResponseWriter, r *http.Request, entry store.VirtualEntry) {
	entries, revision, err := s.store.VirtualEntries(r.Context())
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
	if err := s.store.MutateVirtual(r.Context(), entry, true); err != nil {
		http.Error(w, s.translator(r).T("sources.storeError"), 500)
		return
	}
	s.changedCatalog()
	redirectBack(w, r)
}
