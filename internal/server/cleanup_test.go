package server

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
)

func TestDeletingATitle(t *testing.T) {
	f := newFilesFixture(t)
	if _, err := f.cfg.UpdateGlobals(func(s *config.Settings) error { s.Safety = config.SafetySettings{}; return nil }); err != nil {
		t.Fatal(err)
	}
	f.account(t, "cleaner@example.com", domain.LibraryView, domain.Delete)
	const cleaner, viewer = "cleaner@example.com", "viewer@example.com"
	there := func(name string) bool {
		_, err := os.Stat(filepath.Join(f.files.Root(), name))
		return err == nil
	}
	hd := "Kino/The Cartographer (2011)/The.Cartographer.2011.1080p.x264.mkv"
	if html := f.page(t, "/title/movie/1", viewer); strings.Contains(html, "data-removal") {
		t.Error("offered to somebody who may not delete")
	}
	if html := f.page(t, "/title/movie/1", cleaner); !strings.Contains(html, "data-removal") || !strings.Contains(html, `value="movie:1"`) {
		t.Error("the page of the title does not offer it")
	}
	title := url.Values{"title": {"movie:1"}}
	for _, who := range []string{viewer, "manager@example.com", "user@example.com"} {
		for _, path := range []string{"/titles/removal", "/cleanup/keep"} {
			if w := f.send("POST", path, who, title); w.Code != http.StatusForbidden {
				t.Errorf("%s: %s gets %d", path, who, w.Code)
			}
		}
	}
	if w := f.send("POST", "/titles/removal", cleaner, url.Values{"title": {"movie:4"}}); w.Code == http.StatusSeeOther || strings.Contains(w.Body.String(), "Tresor") {
		t.Errorf("a hidden title: %d", w.Code)
	}
	preview := func() string {
		t.Helper()
		w := f.send("POST", "/titles/removal", cleaner, title)
		to := w.Header().Get("Location")
		if w.Code != http.StatusSeeOther || !regexp.MustCompile(`^/plans/[a-z0-9]+$`).MatchString(to) {
			t.Fatalf("%d %s %s", w.Code, to, w.Body.String())
		}
		return to
	}
	plan := preview()
	html := f.page(t, plan, cleaner)
	if strings.Count(html, `data-step="delete"`) != 2 || strings.Contains(html, "Tresor") || !strings.Contains(html, "data-confirm-titles") || strings.Contains(html, plan+`/confirm"`) {
		t.Error("the plan is not shown as it should be")
	}
	if w := f.send("GET", plan, testAdmin, nil); w.Code != http.StatusNotFound {
		t.Errorf("somebody else sees it: %d", w.Code)
	}
	// A click on what confirms other plans is not enough, and neither is somebody else.
	if w := f.send("POST", plan+"/confirm", cleaner, url.Values{}); !strings.Contains(w.Header().Get("Location"), "error=invalid") {
		t.Errorf("%d %s", w.Code, w.Header().Get("Location"))
	}
	for _, who := range []string{viewer, testAdmin} {
		if w := f.send("POST", plan+"/titles", who, url.Values{}); w.Code == http.StatusSeeOther && !strings.Contains(w.Header().Get("Location"), "error=") {
			t.Errorf("%s confirms it", who)
		}
	}
	f.work(t)
	if !there(hd) {
		t.Fatal("deleted without a confirmation")
	}
	if w := f.send("POST", plan+"/titles", cleaner, url.Values{"hide": {"1"}}); w.Header().Get("Location") != plan+"?done=started" {
		t.Fatalf("%d %s", w.Code, w.Header().Get("Location"))
	}
	f.work(t)
	if there(hd) || there("Kino/The Cartographer (2011)") || !there("Tresor/The Cartographer (2011).mkv") || !there("Kino/Niemand kennt mich (1999).mkv") {
		t.Error("the wrong files are gone")
	}
	if html := f.page(t, "/changes", viewer); strings.Count(html, "x26") != 2 {
		t.Error("the changes are not listed")
	}
	if html := f.page(t, "/gaps/hidden", testAdmin); !strings.Contains(html, "The Cartographer") {
		t.Error("the title counts as a gap")
	}
	// It is still in a hidden folder, which nobody else learns from this list.
	if html := f.page(t, "/gaps/hidden", viewer); strings.Contains(html, "The Cartographer") {
		t.Error("the list tells about a hidden folder")
	}
	if html := f.page(t, plan, cleaner); strings.Contains(html, "data-confirm-titles") {
		t.Error("it can be confirmed again")
	}
}

func TestCleanupList(t *testing.T) {
	f := newFilesFixture(t)
	f.account(t, "cleaner@example.com", domain.LibraryView, domain.Delete)
	for _, who := range []string{"cleaner@example.com", "viewer@example.com", testAdmin} {
		if w := f.send("POST", "/ratings", who, url.Values{"kind": {"movie"}, "id": {"1"}, "rating": {"-1"}}); w.Code >= 400 {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	}
	html := f.page(t, "/cleanup?reason=bad&sort=name&min=0", "cleaner@example.com")
	if !strings.Contains(html, `data-suggestion="movie:1"`) || !strings.Contains(html, `data-reason="bad"`) || !strings.Contains(html, "data-blind") {
		t.Error("it is not suggested")
	}
	if regexp.MustCompile(`<input type="checkbox"[^>]*name="title"[^>]*checked`).MatchString(html) {
		t.Error("something is chosen already")
	}
	if html := f.page(t, "/cleanup", "viewer@example.com"); !strings.Contains(html, `data-suggestion="movie:1"`) || strings.Contains(html, `name="title"`) || strings.Contains(html, "/titles/removal\" class=\"btn") {
		t.Error("somebody who may not delete can choose")
	}
	for _, page := range []string{"/cleanup?kind=nonsense&reason=%3Cb%3E&min=1e99&page=-4&sort=x", "/cleanup?min=NaN&kept=1&page=99999999"} {
		f.page(t, page, "cleaner@example.com")
	}
	w := f.send("POST", "/cleanup/keep", "cleaner@example.com", url.Values{"only": {"movie:1"}, "title": {"movie:5"}, "back": {"/cleanup?sort=name"}})
	if to := w.Header().Get("Location"); !strings.Contains(to, "done=keeps") || !strings.HasPrefix(to, "/cleanup?") {
		t.Errorf("%d %s", w.Code, to)
	}
	if html := f.page(t, "/cleanup", testAdmin); strings.Contains(html, `data-suggestion="movie:1"`) {
		t.Error("it is still suggested")
	}
	if html := f.page(t, "/cleanup?kept=1", testAdmin); !strings.Contains(html, `data-suggestion="movie:1"`) {
		t.Error("it is not listed among those that stay")
	}
}
