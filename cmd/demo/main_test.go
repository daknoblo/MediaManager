package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/daknoblo/MediaManager/cmd/internal/demodata"
)

func TestDemoStandsOnItsOwn(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	d, err := start(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	resp, err := http.Get("https://example.com/") //nolint:bodyclose // it must not be reached
	if err == nil {
		resp.Body.Close()
	}
	if !errors.Is(err, demodata.ErrOutside) {
		t.Fatalf("the demo reaches other computers: %v", err)
	}

	get := func(at, person string) (int, string) {
		r := httptest.NewRequest(http.MethodGet, "http://localhost"+at, nil)
		r.RemoteAddr = "127.0.0.1:1"
		r.AddCookie(&http.Cookie{Name: personCookie, Value: person})
		w := httptest.NewRecorder()
		d.pages.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	for at, want := range map[string]string{
		"/intake":          "Glasshouse.2004",
		"/intake/compare":  "Winterlight",
		"/changes":         "Pale Horizon",
		"/improvements":    "Kite.Season.2003.1080p.BluRay.x265-FAKE",
		"/suggestions":     demodata.PosterPath,
		"/title/movie/301": demodata.PosterPath + "movie-301.svg",
	} {
		person := admin
		if at == "/suggestions" {
			person = "user@example.com"
		}
		if code, page := get(at, person); code != http.StatusOK || !strings.Contains(page, want) {
			t.Errorf("%s answers %d without %q", at, code, want)
		} else if strings.Contains(page, "https://image.tmdb.org") {
			t.Errorf("%s shows a picture of somebody else", at)
		}
	}
	if code, _ := get("/intake", "wisher@example.com"); code != http.StatusForbidden {
		t.Errorf("somebody without the permission gets %d", code)
	}

	out := filepath.Join(t.TempDir(), "site")
	n, err := export(d.pages, d.offline, out, 60)
	if err != nil || n != 120 {
		t.Fatalf("%d pages, %v", n, err)
	}
	local := regexp.MustCompile(`(?:href|src)="([^"#?]+)[^"]*"`)
	files, err := filepath.Glob(filepath.Join(out, "*.html"))
	if err != nil {
		t.Fatal(err)
	}
	german, err := filepath.Glob(filepath.Join(out, "de", "*.html"))
	if err != nil || len(german) != len(files) {
		t.Fatalf("%d pages in English and %d in German, %v", len(files), len(german), err)
	}
	for _, file := range append(files, german...) {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		page := string(raw)
		if want := fmt.Sprintf(`<html lang=%q`, map[bool]string{true: "de", false: "en"}[filepath.Base(filepath.Dir(file)) == "de"]); !strings.Contains(page, want) {
			t.Errorf("%s is not in %s", file, want)
		}
		for _, no := range []string{" hx-", `method="post"`, "themoviedb.org/movie", "themoviedb.org/tv", ".invalid/", "mediamanager-demo-", `href="/`, `src="/`} {
			if strings.Contains(page, no) {
				t.Errorf("%s still has %q", filepath.Base(file), no)
			}
		}
		for _, m := range local.FindAllStringSubmatch(page, -1) {
			if strings.Contains(m[1], ":") {
				continue
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(file), m[1])); err != nil {
				t.Errorf("%s leads to %s, which is not there", filepath.Base(file), m[1])
			}
		}
	}
	if _, err := export(d.pages, d.offline, out, 60); err == nil {
		t.Error("an existing directory was written over")
	}
}

func TestDemoOnlyListensHere(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	if err := run(t.Context(), "", "0.0.0.0:0", true); err == nil {
		t.Fatal("everybody in the network would be an administrator")
	}
}
