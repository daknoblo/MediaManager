package importers

import (
	"regexp"
	"strconv"
	"time"
)

// DateForm is what a date looks like, with or without a time behind it.
var DateForm = regexp.MustCompile(`^(\d{1,4})\s*([./-])\s*(\d{1,2})\s*[./-]\s*(\d{1,4})\.?(?:[ T,].*)?$`)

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
	m := DateForm.FindStringSubmatch(s)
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

// Days finds out how dates are written from all of them together. Entries
// that are no date come back empty.
func Days(raw []string, dayFirst *bool, now time.Time) ([]string, error) {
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
				return nil, ErrDates
			}
			first = eu < us
		}
	}
	out := make([]string, len(raw))
	for i, d := range dates {
		if t, ok := d.resolve(first); ok && !t.After(now.AddDate(0, 0, 1)) {
			out[i] = ISO(t)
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
