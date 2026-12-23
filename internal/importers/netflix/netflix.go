// Package netflix reads the viewing history Netflix offers for download: the
// short file of a profile with title and date, and the activity list of the
// complete data copy.
//
// Netflix documents neither of them. The parser therefore accepts what is
// plausible: other separators, encodings, column orders and languages.
package netflix

import (
	"encoding/csv"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/daknoblo/MediaManager/internal/importers"
)

// Source identifies Netflix in stored data.
const Source = "netflix"

const (
	maxLine = 4000 // bytes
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
	lines := splitLines(decode(head))
	if len(lines) > 1 && len(head) == 4096 {
		lines = lines[:len(lines)-1] // cut off
	}
	_, _, ok := detectLayout(lines)
	return ok
}

// decode turns the usual encodings into text without a byte order mark.
func decode(data []byte) string {
	wide := func(data []byte, big bool) string {
		units := make([]uint16, 0, len(data)/2)
		for i := 0; i+1 < len(data); i += 2 {
			lo, hi := uint16(data[i]), uint16(data[i+1])
			if big {
				lo, hi = hi, lo
			}
			units = append(units, hi<<8|lo)
		}
		return string(utf16.Decode(units))
	}
	switch {
	case len(data) >= 3 && data[0] == 0xEF && data[1] == 0xBB && data[2] == 0xBF:
		data = data[3:]
	case len(data) >= 2 && data[0] == 0xFF && data[1] == 0xFE:
		return wide(data[2:], false)
	case len(data) >= 2 && data[0] == 0xFE && data[1] == 0xFF:
		return wide(data[2:], true)
	case len(data) >= 4 && data[1] == 0 && data[3] == 0:
		return wide(data, false)
	}
	// The end may be cut in the middle of a character.
	valid := data
	for i := 0; i < utf8.UTFMax-1 && len(valid) > 0 && !utf8.Valid(valid); i++ {
		valid = valid[:len(valid)-1]
	}
	if utf8.Valid(valid) {
		return string(valid)
	}
	var b strings.Builder
	for _, c := range data {
		if r := rune(c); c >= 0x80 && c <= 0x9F {
			b.WriteRune(windows1252[c-0x80])
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// windows1252 maps the characters that differ from Latin-1.
var windows1252 = [32]rune{'€', ' ', '‚', 'ƒ', '„', '…', '†', '‡', 'ˆ', '‰', 'Š', '‹', 'Œ', ' ', 'Ž', ' ',
	' ', '‘', '’', '“', '”', '•', '–', '—', '˜', '™', 'š', '›', 'œ', ' ', 'ž', 'Ÿ'}

func splitLines(text string) []string {
	return strings.Split(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text), "\n")
}

// fields reads one line on its own, so that a broken quote cannot swallow the
// lines after it.
func fields(line string, delimiter rune) []string {
	if len(line) > maxLine {
		return nil
	}
	read := func(line string) []string {
		r := csv.NewReader(strings.NewReader(line))
		r.Comma, r.LazyQuotes, r.TrimLeadingSpace, r.FieldsPerRecord = delimiter, true, true, -1
		out, err := r.Read()
		if err != nil {
			return nil
		}
		for i := range out {
			out[i] = clean(out[i])
		}
		return out
	}
	out := read(line)
	// Spreadsheets sometimes put quotes around the whole line.
	if len(out) == 1 && strings.HasPrefix(line, `"`) && strings.ContainsRune(out[0], delimiter) {
		out = read(out[0])
	}
	return out
}

// clean drops control characters and surrounding space.
func clean(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\uFEFF' || r == '\u200B' {
			return -1
		}
		if r == '\u00A0' {
			return ' '
		}
		return r
	}, s))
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
		first := fields(lines[0], delimiter)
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
		if title && date {
			return l, lines[1:], true
		}
	}
	// Without a known header: one column of dates and one with something else.
	for _, delimiter := range []rune{',', ';', '\t', '|'} {
		for _, dateLast := range []bool{true, false} {
			dates, rows := 0, 0
			for _, line := range lines[:min(len(lines), 50)] {
				if f := fields(line, delimiter); len(f) >= 2 {
					rows++
					i := 0
					if dateLast {
						i = len(f) - 1
					}
					if dateForm.MatchString(f[i]) {
						dates++
					}
				}
			}
			if dates == 0 || dates < rows-1 {
				continue
			}
			l := layout{delimiter: delimiter, width: 2, columns: map[string]int{"title": 0, "date": 1}}
			if !dateLast {
				l.columns = map[string]int{"title": 1, "date": 0}
			}
			if f := fields(lines[0], delimiter); len(f) >= 2 && !dateForm.MatchString(f[l.columns["date"]*(len(f)-1)]) {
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
	f := fields(line, l.delimiter)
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
	l, lines, ok := detectLayout(splitLines(decode(data)))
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
		if !ok || row["title"] == "" || len([]rune(row["title"])) > importers.MaxTitle || !dateForm.MatchString(row["date"]) {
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
	days, err := parseDates(raw, o.DayFirst, now())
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

var dateForm = regexp.MustCompile(`^(\d{1,4})\s*([./-])\s*(\d{1,2})\s*[./-]\s*(\d{1,4})\.?(?:[ T,].*)?$`)

type date struct {
	a, b, year int
	fixed      bool // a is the day for certain
	month      bool // the month comes before the day for certain (year first)
}

func day(year, month, day int) (time.Time, bool) {
	t := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
	return t, month >= 1 && month <= 12 && t.Day() == day && int(t.Month()) == month && year >= 1997
}

func readDate(s string) (date, bool) {
	m := dateForm.FindStringSubmatch(s)
	if m == nil {
		return date{}, false
	}
	first, _ := strconv.Atoi(m[1])
	second, _ := strconv.Atoi(m[3])
	third, _ := strconv.Atoi(m[4])
	if len(m[1]) == 4 {
		return date{a: second, b: third, year: first, month: true}, true
	}
	if third < 100 {
		third += 2000
	}
	return date{a: first, b: second, year: third, fixed: m[2] == "."}, true
}

func (d date) resolve(dayFirst bool) (time.Time, bool) {
	if !d.month && (d.fixed || dayFirst) {
		return day(d.year, d.b, d.a)
	}
	return day(d.year, d.a, d.b)
}

// parseDates finds out how dates are written from all of them together. Entries
// that are no date come back empty.
func parseDates(raw []string, dayFirst *bool, now time.Time) ([]string, error) {
	dates := make([]date, len(raw))
	open, differ := false, false
	var invalid [2]int // when read as month/day and as day/month
	for i, s := range raw {
		d, ok := readDate(s)
		if !ok {
			continue
		}
		dates[i] = d
		if d.fixed || d.month {
			continue
		}
		open = true
		differ = differ || d.a != d.b
		for n, first := range []bool{false, true} {
			if t, ok := d.resolve(first); !ok || t.After(now.AddDate(0, 0, 1)) {
				invalid[n]++
			}
		}
	}
	first := true
	if open && differ {
		switch {
		case invalid[0] != invalid[1]:
			first = invalid[1] < invalid[0]
		case dayFirst != nil:
			first = *dayFirst
		default:
			// Files are sorted by date. The wrong reading jumps back and forth.
			us, eu := jumps(dates, false), jumps(dates, true)
			if us == eu {
				return nil, importers.ErrDates
			}
			first = eu < us
		}
	}
	out := make([]string, len(raw))
	for i, d := range dates {
		if t, ok := d.resolve(first); ok && !t.After(now.AddDate(0, 0, 1)) {
			out[i] = importers.ISO(t)
		}
	}
	return out, nil
}

// jumps counts how often the order of the dates changes its direction.
func jumps(dates []date, dayFirst bool) int {
	n, direction := 0, 0
	var last time.Time
	for _, d := range dates {
		t, ok := d.resolve(dayFirst)
		if !ok {
			continue
		}
		if !last.IsZero() {
			if step := t.Compare(last); step != 0 {
				if direction != 0 && step != direction {
					n++
				}
				direction = step
			}
		}
		last = t
	}
	return n
}
