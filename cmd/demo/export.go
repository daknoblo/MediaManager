package main

import (
	"errors"
	"fmt"
	"html"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/daknoblo/MediaManager/cmd/internal/demodata"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/web"
)

const (
	repository = "https://github.com/daknoblo/MediaManager"
	mostPages  = 400 // of one language
)

var languages = []struct{ locale, dir, banner, link string }{
	{config.LocaleEN, "", "This is a demo with invented titles and people. Nothing you press changes anything.", "MediaManager on GitHub"},
	{config.LocaleDE, "de", "Das ist eine Demo mit erfundenen Titeln und Personen. Keine Schaltfläche ändert etwas.", "MediaManager auf GitHub"},
}

// leftOut are addresses that are no pages, or make no sense without the application.
var leftOut = regexp.MustCompile(`^/(static|partials|export|auth|demo|openapi)(/|$)|^/history/export|^/healthz`)

var (
	link      = regexp.MustCompile(`(href|src)="(/[^"]*)"`)
	action    = regexp.MustCompile(`\s(?:action|formaction)="[^"]*"`)
	post      = regexp.MustCompile(`(?i)\smethod="post"`)
	hx        = regexp.MustCompile(`\shx-[a-z:-]+="[^"]*"`)
	htmx      = regexp.MustCompile(`<script[^>]*htmx[^>]*></script>`)
	htmxSet   = regexp.MustCompile(`<meta name="htmx-config"[^>]*>`)
	foreign   = regexp.MustCompile(`href="https?://(?:www\.themoviedb\.org/|www\.imdb\.com/|[a-z-]+\.invalid)[^"]*"`)
	body      = regexp.MustCompile(`<body[^>]*>`)
	unwelcome = regexp.MustCompile(`[^a-zA-Z0-9]+`)
)

// export writes every page that can be reached, at most so many for each language, so that a web server
// without MediaManager can show them.
func export(pages http.Handler, offline *demodata.Offline, out string, most int) (int, error) {
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return 0, err
	}
	if err := os.Mkdir(out, 0o755); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return 0, fmt.Errorf("%s is there already; remove it or choose another directory", out)
		}
		return 0, err
	}
	assets, err := fs.Sub(web.StaticFS, "assets/static")
	if err != nil {
		return 0, err
	}
	if err := os.CopyFS(filepath.Join(out, "static"), assets); err != nil {
		return 0, err
	}
	total := 0
	posters := map[string]bool{}
	for _, l := range languages {
		found, err := crawl(pages, l.locale, most)
		if err != nil {
			return 0, err
		}
		dir, up := filepath.Join(out, l.dir), ""
		if l.dir != "" {
			up = "../"
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return 0, err
			}
		}
		banner := fmt.Sprintf(`<div class="border-b border-indigo-500/40 bg-indigo-500/10 px-4 py-3 text-center text-sm text-indigo-100" lang="%s">%s <a class="font-medium underline" href="%s">%s</a></div>`, l.locale, l.banner, repository, l.link)
		for at, page := range found {
			page = standalone(page, up, banner, func(to string) string {
				if _, ok := found[to]; ok {
					return fileName(to)
				}
				return ""
			}, posters)
			if err := os.WriteFile(filepath.Join(dir, fileName(at)), []byte(page), 0o644); err != nil {
				return 0, err
			}
			total++
		}
	}
	for name := range posters {
		svg, ok := offline.Poster(name)
		if !ok {
			continue
		}
		if err := os.MkdirAll(filepath.Join(out, "posters"), 0o755); err != nil {
			return 0, err
		}
		if err := os.WriteFile(filepath.Join(out, "posters", name), []byte(svg), 0o644); err != nil {
			return 0, err
		}
	}
	return total, nil
}

// crawl follows the links from the first page and returns what it finds, by address.
func crawl(pages http.Handler, locale string, most int) (map[string]string, error) {
	found, seen, waiting := map[string]string{}, map[string]bool{"/": true}, []string{"/"}
	for len(waiting) > 0 && len(found) < most {
		at := waiting[0]
		waiting = waiting[1:]
		r := httptest.NewRequest(http.MethodGet, "http://localhost"+at, nil)
		r.RemoteAddr = "127.0.0.1:1"
		r.AddCookie(&http.Cookie{Name: localeCookie, Value: locale})
		w := httptest.NewRecorder()
		pages.ServeHTTP(w, r)
		if w.Code >= http.StatusInternalServerError {
			return nil, fmt.Errorf("%s answers with %d", at, w.Code)
		}
		if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
			continue
		}
		found[at] = w.Body.String()
		for _, m := range link.FindAllStringSubmatch(found[at], -1) {
			to, _, _ := strings.Cut(html.UnescapeString(m[2]), "#")
			if m[1] != "href" || seen[to] || leftOut.MatchString(to) {
				continue
			}
			seen[to] = true
			waiting = append(waiting, to)
		}
	}
	return found, nil
}

func fileName(at string) string {
	at, _ = url.QueryUnescape(at)
	name := strings.Trim(unwelcome.ReplaceAllString(at, "-"), "-")
	if name == "" {
		return "index.html"
	}
	return strings.ToLower(name) + ".html"
}

// standalone turns a page into one that needs no server: links lead to files, and what
// would send something is taken out.
func standalone(page, up, banner string, file func(string) string, posters map[string]bool) string {
	for _, r := range []*regexp.Regexp{hx, htmx, htmxSet, action, post} {
		page = r.ReplaceAllString(page, "")
	}
	page = foreign.ReplaceAllString(page, `href="#"`) // the numbers of invented titles belong to real ones
	page = link.ReplaceAllStringFunc(page, func(s string) string {
		m := link.FindStringSubmatch(s)
		to, mark, _ := strings.Cut(html.UnescapeString(m[2]), "#")
		if mark != "" {
			mark = "#" + mark
		}
		switch {
		case strings.HasPrefix(to, "/static/"):
			to = up + to[1:]
		case strings.HasPrefix(to, demodata.PosterPath):
			name := strings.TrimPrefix(to, demodata.PosterPath)
			posters[name] = true
			to = up + "posters/" + name
		default:
			to = file(to)
		}
		if to == "" {
			to, mark = "#", ""
		}
		return m[1] + `="` + html.EscapeString(to+mark) + `"`
	})
	return body.ReplaceAllStringFunc(page, func(s string) string { return s + banner })
}
