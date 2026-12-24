package demodata

import (
	"bytes"
	"fmt"
	"hash/fnv"
	"html"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"
)

// PosterPath is where the drawn posters are served.
const PosterPath = "/demo/posters/"

func posterPath(kind string, id int64) string { return fmt.Sprintf("/demo-%s-%d.jpg", kind, id) }

const remoteImages = "https://image.tmdb.org/t/p/"

// LocalPosters lets a page show the drawn posters instead of those TMDB would have.
func LocalPosters(page string) string {
	var b strings.Builder
	for {
		before, after, found := strings.Cut(page, remoteImages)
		b.WriteString(before)
		if !found {
			return b.String()
		}
		address, rest, isPicture := strings.Cut(after, ".jpg")
		size, name, isDemo := strings.Cut(address, "/demo-")
		if isPicture && isDemo && !strings.ContainsAny(size+name, "/\"'<> ") {
			b.WriteString(PosterPath + name + ".svg")
			page = rest
		} else {
			b.WriteString(remoteImages)
			page = after
		}
	}
}

// Poster draws one: a sun, hills and the name.
func (o *Offline) Poster(name string) (string, bool) {
	for _, t := range o.titles {
		if fmt.Sprintf("%s-%d.svg", t.Kind, t.TMDBID) == name {
			return drawPoster(t.Name), true
		}
	}
	return "", false
}

func drawPoster(title string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(title))
	n := h.Sum32()
	pick := func(shift, amount uint32) int { return int((n >> shift) % amount) }
	hue := pick(0, 360)
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 300 450"><defs><linearGradient id="s" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="hsl(%d,45%%,18%%)"/><stop offset="1" stop-color="hsl(%d,60%%,46%%)"/></linearGradient></defs><rect width="300" height="450" fill="url(#s)"/>`, hue, (hue+40)%360)
	fmt.Fprintf(&b, `<circle cx="%d" cy="%d" r="%d" fill="hsl(%d,80%%,78%%)" opacity=".85"/>`, 60+pick(4, 180), 150+pick(9, 90), 28+pick(13, 40), (hue+60)%360)
	for i := range 3 {
		base := 290 + i*45
		fmt.Fprintf(&b, `<path d="M0 %d Q%d %d 150 %d T300 %d V450 H0Z" fill="hsl(%d,40%%,%d%%)"/>`, base+pick(uint32(3+i), 30), 40+pick(uint32(7+i), 70), base-70, base, base-pick(uint32(5+i), 40), hue, 26-i*8)
	}
	var lines []string
	for _, word := range strings.Fields(title) {
		if last := len(lines) - 1; last >= 0 && utf8.RuneCountInString(lines[last]+word) < 14 {
			lines[last] += " " + word
		} else {
			lines = append(lines, word)
		}
	}
	for i, line := range lines {
		fmt.Fprintf(&b, `<text x="24" y="%d" font-family="Helvetica,Arial,sans-serif" font-size="32" font-weight="700" fill="#fff">%s</text>`, 60+i*38, html.EscapeString(line))
	}
	b.WriteString("</svg>")
	return b.String()
}

// Pages lets the pages of the application show the drawn posters, and the usual paths
// instead of those on this computer.
func (o *Offline) Pages(next http.Handler, paths *strings.Replacer) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if name, ok := strings.CutPrefix(r.URL.Path, PosterPath); ok {
			svg, known := o.Poster(name)
			if !known {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "image/svg+xml")
			_, _ = io.WriteString(w, svg)
			return
		}
		page := &rewriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(page, r)
		body := page.body.Bytes()
		if strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
			body = []byte(paths.Replace(LocalPosters(string(body))))
			w.Header().Del("Content-Length")
		}
		w.WriteHeader(page.status)
		_, _ = w.Write(body)
	})
}

type rewriter struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (w *rewriter) WriteHeader(status int)      { w.status = status }
func (w *rewriter) Write(b []byte) (int, error) { return w.body.Write(b) }
