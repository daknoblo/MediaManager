// Package netflix reads the viewing history Netflix offers for download: the
// short file of a profile with title and date, and the activity list of the
// complete data copy.
//
// Netflix documents neither of them. The parser therefore accepts what is
// plausible: other separators, encodings, column orders and languages.
package netflix

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/importers"
)

// Source identifies Netflix in stored data.
const Source = "netflix"

const (
	// Shorter views in the data copy are previews and wrong clicks.
	minDuration = 2 * time.Minute
)

// Importer reads files from Netflix.
type Importer struct {
	// Now replaces the clock in tests.
	Now func() time.Time
}

// Source identifies the service.
func (Importer) Source() string { return Source }

// Names of columns in the languages Netflix writes them in.
var columnNames = map[string][]string{
	"title":    {"title", "titel", "titre", "título", "titulo", "titolo", "tytuł"},
	"date":     {"date", "datum", "fecha", "data", "dato", "start time", "startzeit"},
	"profile":  {"profile name", "profilname"},
	"kind":     {"supplemental video type", "ergänzender videotyp"},
	"duration": {"duration", "dauer"},
}

type layout struct {
	delimiter rune
	columns   map[string]int
	width     int
	header    bool
}

// Detect reports whether the file starts like a history.
func (Importer) Detect(head []byte) bool {
	lines := importers.Lines(importers.Decode(head))
	if len(lines) > 1 && len(head) == 4096 {
		lines = lines[:len(lines)-1] // cut off
	}
	_, _, ok := detectLayout(lines)
	return ok
}

// detectLayout finds the columns and returns the lines with data.
func detectLayout(lines []string) (layout, []string, bool) {
	for len(lines) > 0 && (strings.TrimSpace(lines[0]) == "" || strings.HasPrefix(strings.ToLower(lines[0]), "sep=")) {
		lines = lines[1:]
	}
	if len(lines) == 0 {
		return layout{}, nil, false
	}
	for _, delimiter := range []rune{',', ';', '\t', '|'} {
		first := importers.Fields(lines[0], delimiter)
		l := layout{delimiter: delimiter, columns: map[string]int{}, width: len(first), header: true}
		for i, name := range first {
			for column, names := range columnNames {
				if _, known := l.columns[column]; !known && slices.Contains(names, strings.ToLower(name)) {
					l.columns[column] = i
				}
			}
		}
		_, title := l.columns["title"]
		_, date := l.columns["date"]
		_, profile := l.columns["profile"]
		if title && date {
			// Further columns only come with the data copy. Whatever else has them means
			// something with them that must not get lost.
			return l, lines[1:], len(first) == 2 || profile
		}
	}
	// Without a known header: one column of dates and one with something else.
	for _, delimiter := range []rune{',', ';', '\t', '|'} {
		for _, dateLast := range []bool{true, false} {
			dates, rows, pairs := 0, 0, 0
			for _, line := range lines[:min(len(lines), 50)] {
				if f := importers.Fields(line, delimiter); len(f) >= 2 {
					rows++
					if len(f) == 2 {
						pairs++
					}
					i := 0
					if dateLast {
						i = len(f) - 1
					}
					if importers.DateForm.MatchString(f[i]) {
						dates++
					}
				}
			}
			if dates == 0 || dates < rows-1 || 2*pairs < rows {
				continue // or a table with other columns
			}
			l := layout{delimiter: delimiter, width: 2, columns: map[string]int{"title": 0, "date": 1}}
			if !dateLast {
				l.columns = map[string]int{"title": 1, "date": 0}
			}
			if f := importers.Fields(lines[0], delimiter); len(f) >= 2 && !importers.DateForm.MatchString(f[l.columns["date"]*(len(f)-1)]) {
				lines = lines[1:] // a header in another language
			}
			return l, lines, true
		}
	}
	return layout{}, nil, false
}

// row returns the fields of a line by column. A title with unquoted separators
// is put together again.
func (l layout) row(line string) (map[string]string, bool) {
	f := importers.Fields(line, l.delimiter)
	if l.width == 2 && len(f) > 2 {
		if l.columns["title"] == 0 {
			f = []string{strings.Join(f[:len(f)-1], string(l.delimiter)+" "), f[len(f)-1]}
		} else {
			f = []string{f[0], strings.Join(f[1:], string(l.delimiter)+" ")}
		}
	}
	out := map[string]string{}
	for name, i := range l.columns {
		if i >= len(f) {
			return nil, false
		}
		out[name] = f[i]
	}
	return out, true
}

// Parse reads a file.
func (p Importer) Parse(data []byte, o importers.Options) (importers.Result, error) {
	var res importers.Result
	if len(data) > importers.MaxBytes {
		return res, importers.ErrTooLarge
	}
	l, lines, ok := detectLayout(importers.Lines(importers.Decode(data)))
	if !ok {
		return res, importers.ErrFormat
	}
	type entry struct{ title, date string }
	var entries []entry
	var profiles []string
	_, activity := l.columns["kind"]
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if len(entries)+res.Skipped+res.Invalid >= importers.MaxRows {
			return importers.Result{}, importers.ErrTooLarge
		}
		row, ok := l.row(line)
		if !ok || row["title"] == "" || len([]rune(row["title"])) > importers.MaxTitle || !importers.DateForm.MatchString(row["date"]) {
			res.Invalid++
			continue
		}
		if profile, several := row["profile"]; several {
			if !slices.Contains(profiles, profile) && len(profiles) < 20 {
				profiles = append(profiles, profile)
			}
			if o.Profile != "" && profile != o.Profile {
				continue
			}
		}
		if row["kind"] != "" || tooShort(row["duration"]) || trailer.MatchString(row["title"]) {
			res.Skipped++
			continue
		}
		entries = append(entries, entry{row["title"], row["date"]})
	}
	if len(profiles) > 1 && !slices.Contains(profiles, o.Profile) {
		slices.Sort(profiles)
		return importers.Result{}, &importers.ProfilesError{Profiles: profiles}
	}
	if len(entries) == 0 {
		return res, importers.ErrEmpty
	}

	raw := make([]string, len(entries))
	for i, e := range entries {
		raw[i] = e.date
	}
	now := time.Now
	if p.Now != nil {
		now = p.Now
	}
	days, err := importers.Days(raw, o.DayFirst, now())
	if err != nil {
		return importers.Result{}, err
	}
	seen := map[entry]bool{}
	for i, e := range entries {
		if days[i] == "" {
			res.Invalid++
			continue
		}
		// The data copy lists every session, the short file one line a day.
		key := entry{e.title, days[i]}
		if activity && seen[key] {
			res.Skipped++
			continue
		}
		seen[key] = true
		res.Records = append(res.Records, importers.Record{Title: e.title, Date: days[i]})
	}
	if len(res.Records) == 0 {
		return importers.Result{}, importers.ErrEmpty
	}
	res.Language = importers.Split(res.Records)
	return res, nil
}

// trailer recognizes previews by their name, such as "Series: Official Trailer"
// and "Series: Season 2 (Trailer)".
var trailer = regexp.MustCompile(`(?i)[:(]\s*(\pL+ )?(teaser|trailer)([ -]?trailer)?( \d+)?\)?$`)

func tooShort(duration string) bool {
	parts := strings.Split(duration, ":")
	if len(parts) != 3 {
		return false
	}
	var total time.Duration
	for i, unit := range []time.Duration{time.Hour, time.Minute, time.Second} {
		n, err := strconv.Atoi(parts[i])
		if err != nil {
			return false
		}
		total += time.Duration(n) * unit
	}
	return total < minDuration
}
