package store

import (
	"errors"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

func TestBrowsingDoesNotGrowTheDatabaseWithoutLimit(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx := t.Context()
	for _, key := range []string{"/genre/movie/list?language=de-DE", "/discover/movie?page=1", "/discover/movie?page=2", "/discover/tv?page=3"} {
		if err := s.TMDBCachePut(ctx, key, []byte(`{}`), time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.trimOffers(ctx, 2); err != nil {
		t.Fatal(err)
	}
	for key, kept := range map[string]bool{"/genre/movie/list?language=de-DE": true, "/discover/movie?page=1": false, "/discover/tv?page=3": true} {
		if payload, _, err := s.TMDBCacheGet(ctx, key); err != nil || (payload != nil) != kept {
			t.Errorf("%s kept: %v, want %v (%v)", key, payload != nil, kept, err)
		}
	}

	user, err := s.CreateUser(ctx, "user@example.com", domain.UserChange{})
	if err != nil {
		t.Fatal(err)
	}
	for id := int64(1); id <= 6; id++ {
		if err := s.SaveTitle(ctx, media.Title{Kind: media.MediaMovie, TMDBID: id, Name: "Movie " + strconv.FormatInt(id, 10), FetchedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE titles SET viewed_at = ? WHERE tmdb_id = ?`, stamp(time.Now().Add(time.Duration(id)*time.Second)), id); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetUserTitle(ctx, user, media.Title{Kind: media.MediaMovie, TMDBID: 1}, domain.StatusWatched, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.MutateVirtual(ctx, media.VirtualEntry{Type: media.Movie, TMDBID: 2, Title: "Movie 2"}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Title(ctx, media.MediaMovie, 3, UseInventory); err != nil {
		t.Fatal(err)
	}
	if err := s.TrimViewed(ctx, 1); err != nil {
		t.Fatal(err)
	}
	for id, kept := range map[int64]bool{1: true, 2: true, 3: true, 4: false, 5: false, 6: true} {
		if got, err := s.Title(ctx, media.MediaMovie, id, UseNone); err != nil || (got != nil) != kept {
			t.Errorf("title %d kept: %v, want %v (%v)", id, got != nil, kept, err)
		}
	}

	if _, err := s.db.ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 100 UNION ALL SELECT i + 1 FROM n WHERE i < 100 + ?)
        INSERT INTO titles(kind, tmdb_id, name) SELECT 'series', i, 'x' FROM n`, MaxUserTitles); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO user_titles(user_id, title_id, status, updated_at) SELECT ?, id, 'planned', '' FROM titles WHERE kind = 'series' LIMIT ?`, user, MaxUserTitles-1); err != nil {
		t.Fatal(err)
	}
	if err := s.SetUserTitle(ctx, user, media.Title{Kind: media.MediaMovie, TMDBID: 6}, domain.StatusPlanned, nil); !errors.Is(err, ErrListFull) {
		t.Errorf("a full list takes more: %v", err)
	}
	if err := s.SetUserTitle(ctx, user, media.Title{Kind: media.MediaMovie, TMDBID: 1}, domain.StatusDropped, nil); err != nil {
		t.Errorf("a full list cannot be changed: %v", err)
	}
}
