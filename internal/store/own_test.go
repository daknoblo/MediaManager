package store

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

// library has an own title in a visible folder and one in a hidden one.
func library(t *testing.T) (st *Store, seen, hidden media.Title) {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "mediamanager.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	add := func(folder, name string, adminOnly bool) media.Title {
		id, err := st.AddFolder(t.Context(), domain.Folder{Path: folder, Role: domain.RoleMovies, AdminOnly: adminOnly}, func([]domain.Folder) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SaveSeen(t.Context(), domain.Folder{ID: id, Path: folder, Role: domain.RoleMovies}, 1, []SeenFile{{Path: name + "/tape.mkv", Size: 1, ModTime: 1, Name: &domain.FileName{Kind: domain.FileMovie}}}); err != nil {
			t.Fatal(err)
		}
		title, err := st.AddOwnTitle(t.Context(), media.Title{Kind: media.MediaMovie, Name: name}, adminOnly)
		if err != nil {
			t.Fatal(err)
		}
		files, err := st.Files(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if err := st.AssignFiles(t.Context(), &title, []Assignment{{FileID: files[len(files)-1].ID}}); err != nil {
			t.Fatal(err)
		}
		return title
	}
	return st, add("films", "Quiet Marsh", false), add("safe", "Private Evening", true)
}

func (s *Store) count(t *testing.T, table string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM `+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestOnlyVisibleOwnFilesAreShared(t *testing.T) {
	st, _, _ := library(t)
	files, err := st.OwnFiles(t.Context())
	if err != nil || len(files) != 1 || files[0].Folder != "films" {
		t.Errorf("%+v, %v", files, err)
	}
}

func TestAnOwnTitleIsConnectedOnce(t *testing.T) {
	st, seen, _ := library(t)
	if err := st.LinkOwnTitle(t.Context(), seen.TMDBID, media.Title{Kind: media.MediaMovie, TMDBID: 1, Name: "One"}); err != nil {
		t.Fatal(err)
	}
	if err := st.LinkOwnTitle(t.Context(), seen.TMDBID, media.Title{Kind: media.MediaMovie, TMDBID: 2, Name: "Two"}); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("a second time: %v", err)
	}
	if got, err := st.OwnTitle(t.Context(), seen.TMDBID); err != nil || got == nil || got.TMDBID != 1 {
		t.Errorf("%+v, %v", got, err)
	}
}

// Titles are only forgotten if they were named and nothing came of it.
func TestUnusedOwnTitlesDisappear(t *testing.T) {
	st, seen, hidden := library(t)
	ctx := t.Context()
	waiting, _ := st.AddOwnTitle(ctx, media.Title{Kind: media.MediaMovie, Name: "Waiting"}, false)
	unused, err := st.AddOwnTitle(ctx, media.Title{Kind: media.MediaMovie, Name: "Unused"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `INSERT INTO intake_items(folder_id, name, directory, state, choice, stable_since, first_seen, updated_at) VALUES(1, 'x', 0, 'review', json_object('tmdbId', ?), '', '', '')`, waiting.TMDBID); err != nil {
		t.Fatal(err)
	}
	// The drive is away: its files are forgotten, the places are not.
	if _, err := st.db.ExecContext(ctx, `DELETE FROM files WHERE own_id = ?`, -hidden.TMDBID); err != nil {
		t.Fatal(err)
	}
	if err := st.PurgeGone(ctx, time.Now().Add(-time.Hour)); err != nil || st.count(t, "own_titles") != 4 {
		t.Fatalf("too early: %d, %v", st.count(t, "own_titles"), err)
	}
	if err := st.PurgeGone(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	for title, stays := range map[int64]bool{seen.TMDBID: true, hidden.TMDBID: true, waiting.TMDBID: true, unused.TMDBID: false} {
		if got, err := st.OwnTitle(ctx, title); err != nil || (got != nil) != stays {
			t.Errorf("%d: %+v, %v", title, got, err)
		}
	}
}

func TestAFactoryResetForgetsOwnTitles(t *testing.T) {
	st, _, _ := library(t)
	if _, err := st.ResetData(t.Context(), ResetFactory); err != nil {
		t.Fatal(err)
	}
	if a, b := st.count(t, "own_titles"), st.count(t, "own_places"); a != 0 || b != 0 {
		t.Errorf("%d titles, %d places", a, b)
	}
}
