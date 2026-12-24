// Package trakt reads the history out of the data export of Trakt.
//
// The format is that of its web application, which is public: the archive has a file for
// each request to the interface, and watched-history holds what was watched, one entry for
// each time (github.com/trakt/trakt-web, runRawExport.ts, and github.com/trakt/trakt-api).
package trakt

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"time"

	"github.com/daknoblo/MediaManager/internal/importers"
	"github.com/daknoblo/MediaManager/internal/media"
)

// Source identifies Trakt in stored data.
const Source = "trakt"

// maxUnpacked bounds what an archive can grow to. A history of 100,000 entries has about
// 40 MB.
const maxUnpacked = 64 << 20

// Importer reads the archive Trakt offers, or one of its files with the history.
type Importer struct{}

// Source identifies the service.
func (Importer) Source() string { return Source }

var (
	historyFile = regexp.MustCompile(`^(?:watched-)?history(?:-[0-9]{1,6})?\.json$`)
	looksLike   = regexp.MustCompile(`^\s*\[\s*\{[^\[\]]*"(?:watched_at|action)"\s*:`)
)

// Detect recognizes an archive, and a list whose first entry says when something was
// watched.
func (Importer) Detect(head []byte) bool {
	return bytes.HasPrefix(head, []byte("PK\x03\x04")) || looksLike.Match(bytes.TrimPrefix(head, []byte("\uFEFF")))
}

type ids struct {
	TMDB int64 `json:"tmdb"`
}

type title struct {
	Title string `json:"title"`
	Year  int    `json:"year"`
	IDs   ids    `json:"ids"`
}

// entry is one time something was watched.
type entry struct {
	WatchedAt string `json:"watched_at"`
	Type      string `json:"type"`
	Movie     *title `json:"movie"`
	Show      *title `json:"show"`
	Episode   *struct {
		Season int    `json:"season"`
		Number int    `json:"number"`
		Title  string `json:"title"`
	} `json:"episode"`
}

// Parse reads the history. Everything else in the archive is left alone.
func (Importer) Parse(data []byte, _ importers.Options) (importers.Result, error) {
	res := importers.Result{Language: "en"}
	if len(data) > importers.MaxBytes {
		return res, importers.ErrTooLarge
	}
	files := [][]byte{bytes.TrimPrefix(data, []byte("\uFEFF"))}
	if bytes.HasPrefix(data, []byte("PK")) {
		var err error
		if files, err = unpack(data); err != nil {
			return res, err
		}
	}
	for _, file := range files {
		// One entry after the other: a small archive can hold more of them than fit into memory.
		in := json.NewDecoder(bytes.NewReader(file))
		if t, err := in.Token(); err != nil || t != json.Delim('[') {
			return importers.Result{}, importers.ErrFormat
		}
		for in.More() {
			if len(res.Records)+res.Skipped+res.Invalid >= importers.MaxRows {
				return importers.Result{}, importers.ErrTooLarge
			}
			var raw json.RawMessage
			if in.Decode(&raw) != nil {
				return importers.Result{}, importers.ErrFormat
			}
			var e entry
			if json.Unmarshal(raw, &e) != nil {
				res.Invalid++
				continue
			}
			r, ok := e.record()
			switch {
			case e.Type != "movie" && e.Type != "episode":
				res.Skipped++ // a season or a whole series says nothing about when
			case !ok:
				res.Invalid++
			default:
				res.Records = append(res.Records, r)
			}
		}
		if _, err := in.Token(); err != nil {
			return importers.Result{}, importers.ErrFormat
		}
		if _, err := in.Token(); !errors.Is(err, io.EOF) {
			return importers.Result{}, importers.ErrFormat
		}
	}
	if len(res.Records) == 0 {
		return res, importers.ErrEmpty
	}
	return res, nil
}

func (e entry) record() (importers.Record, bool) {
	at, err := time.Parse(time.RFC3339, e.WatchedAt)
	if err != nil || at.Year() < 1900 || at.After(time.Now().AddDate(0, 0, 1)) {
		return importers.Record{}, false
	}
	of, r := e.Movie, importers.Record{Date: importers.ISO(at.Local()), Kind: media.MediaMovie}
	if e.Type == "episode" {
		of, r.Kind = e.Show, media.MediaSeries
	}
	if of == nil || of.Title == "" || len([]rune(of.Title)) > importers.MaxTitle {
		return r, false
	}
	r.Title, r.Year, r.TMDBID = of.Title, max(0, of.Year), max(0, of.IDs.TMDB)
	if r.Kind == media.MediaSeries {
		if e.Episode == nil || e.Episode.Season < 0 || e.Episode.Number < 1 || len([]rune(e.Episode.Title)) > importers.MaxTitle {
			return r, false
		}
		r.Series, r.Season, r.Number, r.Episode = of.Title, e.Episode.Season, e.Episode.Number, e.Episode.Title
		r.Title = fmt.Sprintf("%s: S%02dE%02d", of.Title, r.Season, r.Number)
		if r.Episode != "" {
			r.Title += ": " + r.Episode
		}
	}
	return r, true
}

// unpack returns the files with the history. Names inside an archive never become paths.
func unpack(data []byte) ([][]byte, error) {
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, importers.ErrFormat
	}
	var out [][]byte
	left := int64(maxUnpacked)
	for _, f := range archive.File {
		if !historyFile.MatchString(path.Base(f.Name)) {
			continue
		}
		content, err := read(f, left)
		if err != nil {
			return nil, err
		}
		left -= int64(len(content))
		out = append(out, content)
	}
	if len(out) == 0 {
		return nil, importers.ErrFormat
	}
	return out, nil
}

// read unpacks a file as far as there is room, whatever size the archive claims.
func read(f *zip.File, left int64) ([]byte, error) {
	r, err := f.Open()
	if err != nil {
		return nil, importers.ErrFormat
	}
	defer r.Close()
	content, err := io.ReadAll(io.LimitReader(r, left+1))
	switch {
	case err != nil:
		return nil, importers.ErrFormat
	case int64(len(content)) > left:
		return nil, importers.ErrTooLarge
	}
	return content, nil
}
