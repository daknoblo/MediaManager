// Package table reads a history out of any table, once a person has said what its columns
// mean. It is for services that do not document what they hand out, such as Prime Video and
// Disney+, and for lists somebody keeps.
package table

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/importers"
	"github.com/daknoblo/MediaManager/internal/media"
)

// Sources are what a person can say where a table is from.
var Sources = []string{"primevideo", "disneyplus", "table"}

// What a column can mean. Only the title is needed.
const (
	Title   = "title"
	Date    = "date"
	Series  = "series"
	Season  = "season"
	Number  = "number"
	Episode = "episode"
	TMDB    = "tmdb"
)

// Meanings is the complete list in display order.
var Meanings = []string{Title, Date, Series, Season, Number, Episode, TMDB}

const (
	mostColumns = 60
	mostSample  = 3
	sampleText  = 80
)

// guesses are names columns often have.
var guesses = map[string][]string{
	Title:   {"title", "titel", "name", "movie", "film", "video", "video title", "titel des videos", "program title", "program"},
	Date:    {"date", "datum", "date watched", "watched", "watched at", "watched on", "watched date", "last watched", "gesehen am", "angesehen am", "start time", "playback start datetime", "playback start", "view date", "timestamp"},
	Series:  {"series", "serie", "show", "show title", "series title", "series name", "show name", "titel der serie", "tv show"},
	Season:  {"season", "staffel", "season number", "staffelnummer"},
	Number:  {"episode", "folge", "episode number", "folgennummer", "episodennummer"},
	Episode: {"episode title", "episode name", "folgentitel", "episodentitel", "titel der folge"},
	TMDB:    {"tmdb", "tmdb id", "tmdbid"},
}

// ColumnsError asks what the columns of a table mean.
type ColumnsError struct {
	Columns []string
	Rows    [][]string     // some examples
	Guess   map[string]int // column by meaning
}

func (e *ColumnsError) Error() string { return "the columns of the table are not known" }

// sheet is a table taken apart.
type sheet struct {
	columns []string
	rows    [][]string
}

func open(data []byte) (sheet, bool) {
	lines := importers.Lines(importers.Decode(data))
	for len(lines) > 0 && (strings.TrimSpace(lines[0]) == "" || strings.HasPrefix(strings.ToLower(lines[0]), "sep=")) {
		lines = lines[1:]
	}
	if len(lines) < 2 || strings.ContainsAny(lines[0][:min(1, len(lines[0]))], "[{<") || strings.ContainsRune(lines[0], 0) {
		return sheet{}, false
	}
	var out sheet
	var delimiter rune
	for _, d := range []rune{',', ';', '\t', '|'} {
		if f := importers.Fields(lines[0], d); len(f) > len(out.columns) {
			out.columns, delimiter = f, d
		}
	}
	if len(out.columns) == 0 || len(out.columns) > mostColumns {
		return sheet{}, false
	}
	for _, line := range lines[1:] {
		if strings.TrimSpace(line) != "" {
			out.rows = append(out.rows, importers.Fields(line, delimiter))
		}
	}
	return out, len(out.rows) > 0
}

// Ask returns what a person has to answer about a table, or nil if the data is none.
func Ask(data []byte) *ColumnsError {
	s, ok := open(data)
	if !ok {
		return nil
	}
	short := func(text string) string {
		if r := []rune(text); len(r) > sampleText {
			return string(r[:sampleText]) + "…"
		}
		return text
	}
	out := &ColumnsError{Guess: map[string]int{}}
	for i, c := range s.columns {
		out.Columns = append(out.Columns, short(c))
		name := strings.ToLower(strings.NewReplacer("_", " ", "-", " ").Replace(strings.TrimSpace(c)))
		for _, m := range Meanings {
			if _, known := out.Guess[m]; !known && slices.Contains(guesses[m], name) {
				out.Guess[m] = i
				break
			}
		}
	}
	for _, r := range s.rows[:min(len(s.rows), mostSample)] {
		var row []string
		for i := range s.columns {
			cell := ""
			if i < len(r) {
				cell = short(r[i])
			}
			row = append(row, cell)
		}
		out.Rows = append(out.Rows, row)
	}
	return out
}

// Mapping says which column means what.
type Mapping map[string]int

var (
	digits = regexp.MustCompile(`[0-9]{1,4}`)
	both   = regexp.MustCompile(`(?i)\bs(?:eason|taffel)?\s*([0-9]{1,3})\s*[:,.]?\s*(?:e|ep|episode|folge)\s*([0-9]{1,4})\b`)
	idOf   = regexp.MustCompile(`^(?:(movie|series|tv)[/:])?([0-9]{1,9})$`)
	epoch  = regexp.MustCompile(`^[0-9]{10}(?:[0-9]{3})?$`)
	worded = regexp.MustCompile(`^(?:\pL+,\s*)?(?:([0-9]{1,2})\.?\s+(\pL{3,9})\.?,?\s+([0-9]{4})|(\pL{3,9})\.?\s+([0-9]{1,2}),?\s+([0-9]{4}))\b`)
	months = map[string]time.Month{"jan": 1, "feb": 2, "mar": 3, "mär": 3, "mrz": 3, "apr": 4, "may": 5, "mai": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "okt": 10, "nov": 11, "dec": 12, "dez": 12}
)

// plain writes a date with words or as seconds since 1970 the way other files do.
func plain(s string) string {
	if epoch.MatchString(s) {
		n, _ := strconv.ParseInt(s, 10, 64)
		if len(s) == 13 {
			n /= 1000
		}
		return importers.ISO(time.Unix(n, 0))
	}
	if m := worded.FindStringSubmatch(s); m != nil {
		day, month, year := m[1], m[2], m[3]
		if day == "" {
			month, day, year = m[4], m[5], m[6]
		}
		if n, ok := months[string([]rune(strings.ToLower(month))[:3])]; ok {
			return fmt.Sprintf("%s-%02d-%s", year, int(n), day)
		}
	}
	return s
}

// Parse reads a table. from is one of Sources.
func Parse(data []byte, columns Mapping, o importers.Options, now time.Time) (importers.Result, error) {
	var res importers.Result
	if len(data) > importers.MaxBytes {
		return res, importers.ErrTooLarge
	}
	s, ok := open(data)
	if !ok {
		return res, importers.ErrFormat
	}
	if _, ok := columns[Title]; !ok {
		return res, Ask(data)
	}
	for meaning, at := range columns {
		if !slices.Contains(Meanings, meaning) || at < 0 || at >= len(s.columns) {
			return res, importers.ErrFormat
		}
	}
	if len(s.rows) > importers.MaxRows {
		return res, importers.ErrTooLarge
	}
	var records []importers.Record
	var dates []string
	_, dated := columns[Date]
	for _, row := range s.rows {
		cell := func(meaning string) string {
			at, ok := columns[meaning]
			if !ok || at >= len(row) {
				return ""
			}
			// An apostrophe keeps spreadsheets from running a title as a formula.
			if text := row[at]; len(text) > 1 && text[0] == '\'' && strings.ContainsRune("=+-@", rune(text[1])) {
				return text[1:]
			}
			return row[at]
		}
		r, ok := record(cell)
		date := plain(cell(Date))
		if !ok || len([]rune(r.Title)) > importers.MaxTitle || (date != "" && !importers.DateForm.MatchString(date)) {
			res.Invalid++
			continue
		}
		records, dates = append(records, r), append(dates, date)
	}
	days := make([]string, len(records))
	if dated {
		var err error
		if days, err = importers.Days(dates, o.DayFirst, now); err != nil {
			return importers.Result{}, err
		}
	}
	for i, r := range records {
		if dates[i] != "" && days[i] == "" {
			res.Invalid++
			continue
		}
		r.Date = days[i] // it stays open if the table does not say it
		res.Records = append(res.Records, r)
	}
	if len(res.Records) == 0 {
		return res, importers.ErrEmpty
	}
	if !slices.ContainsFunc([]string{Series, Season, Number, Episode, TMDB}, func(m string) bool { _, ok := columns[m]; return ok }) {
		// Everything is in the title, as Netflix writes it.
		res.Language = importers.Split(res.Records)
	}
	return res, nil
}

// record reads one row.
func record(cell func(string) string) (importers.Record, bool) {
	name, series, episode := cell(Title), cell(Series), cell(Episode)
	r := importers.Record{Title: name}
	first := func(text string) int {
		n, _ := strconv.Atoi(digits.FindString(text))
		return n
	}
	r.Season, r.Number = first(cell(Season)), first(cell(Number))
	for _, text := range []string{cell(Season), cell(Number), episode} {
		if m := both.FindStringSubmatch(text); m != nil {
			r.Season, r.Number = first(m[1]), first(m[2])
			break
		}
	}
	if m := idOf.FindStringSubmatch(strings.ToLower(cell(TMDB))); m != nil {
		r.TMDBID, _ = strconv.ParseInt(m[2], 10, 64)
		switch m[1] {
		case "movie":
			r.Kind = media.MediaMovie
		case "series", "tv":
			r.Kind = media.MediaSeries
		}
	}
	switch {
	case series != "":
		r.Series = series
		if r.Episode = episode; r.Episode == "" && !strings.EqualFold(name, series) {
			r.Episode = name
		}
	case r.Kind != media.MediaMovie && (episode != "" || r.Season > 0 || r.Number > 0 || r.Kind == media.MediaSeries):
		r.Series, r.Episode = name, episode
	}
	if r.TMDBID > 0 && r.Kind == "" {
		if r.Kind = media.MediaMovie; r.Series != "" {
			r.Kind = media.MediaSeries
		}
	}
	if r.Series != "" {
		r.Title = r.Series
		if r.Season > 0 || r.Number > 0 {
			r.Title += fmt.Sprintf(": S%02dE%02d", r.Season, r.Number)
		}
		if r.Episode != "" {
			r.Title += ": " + r.Episode
		}
	}
	return r, r.Title != ""
}
