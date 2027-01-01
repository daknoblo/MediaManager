// Package usage knows how much space the libraries take, how that changed and how long the free
// space may last. It measures once a day whether somebody looks or not, and can take over what
// enhancer has measured before.
//
// Everything that is added up is added up for somebody: folders a person may not see are
// neither in a sum nor in what is missing from it.
package usage

import (
	"slices"
	"time"
)

// Day is midnight UTC of a calendar day, so that no day is shorter than another.
type Day = time.Time

// DayOf returns the calendar day of a moment in a time zone.
func DayOf(t time.Time, zone *time.Location) Day {
	y, m, d := t.In(zone).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func monthOf(d Day) Day { return time.Date(d.Year(), d.Month(), 1, 0, 0, 0, 0, time.UTC) }

// weekOf returns the Monday of a week.
func weekOf(d Day) Day { return d.AddDate(0, 0, -(int(d.Weekday())+6)%7) }

func days(from, to Day) int { return int(to.Sub(from) / (24 * time.Hour)) }

// Point is how large a library was on a day.
type Point struct {
	Day      Day
	Bytes    int64
	Files    int64
	Imported bool // measured by another program, which may count other files
}

// Series are the measurements of one library, the oldest first.
type Series struct {
	Folder int64
	Name   string
	Points []Point
}

func (s Series) first() Day { return s.Points[0].Day }

// steps calls fn for every two measurements that can be compared. The first one of a library is
// where it starts and no increase, and what two programs count differently is none either.
func (s Series) steps(fn func(a, b Point)) {
	for i := 1; i < len(s.Points); i++ {
		if a, b := s.Points[i-1], s.Points[i]; a.Imported == b.Imported {
			fn(a, b)
		}
	}
}

// How long measurements are kept: all of them, then the last of each week, then of each month.
const (
	keptDaily  = 180
	keptWeekly = 730
)

// Thin returns what stays of the measurements. The last one of a month always does, so that the
// increase of a month never changes afterwards, and where a library or a program starts.
func Thin(points []Point, today Day) []Point {
	var out []Point
	for i, p := range points {
		next := i+1 < len(points)
		age := days(p.Day, today)
		switch {
		case age <= keptDaily, i == 0, points[i-1].Imported != p.Imported, next && points[i+1].Imported != p.Imported:
		case !next, !monthOf(points[i+1].Day).Equal(monthOf(p.Day)):
		case age <= keptWeekly && !weekOf(points[i+1].Day).Equal(weekOf(p.Day)):
		default:
			continue
		}
		out = append(out, p)
	}
	return out
}

// Month is how much the libraries grew in one month.
type Month struct {
	Month Day
	Bytes int64
	Known bool // at least two measurements could be compared
	// Since is set if the change goes back further, because nothing was measured in between.
	Since Day
	// Missing are libraries that were there, but not measured.
	Missing []string
}

// Months adds up the changes of each month up to today, the oldest first, with those nothing is
// known about.
func Months(list []Series, today Day) []Month {
	byMonth := map[Day]*Month{}
	var first Day
	for _, s := range list {
		s.steps(func(a, b Point) {
			at := monthOf(b.Day)
			m := byMonth[at]
			if m == nil {
				m = &Month{Month: at, Known: true}
				byMonth[at] = m
			}
			m.Bytes += b.Bytes - a.Bytes
			if monthOf(a.Day).Before(at.AddDate(0, -1, 0)) && (m.Since.IsZero() || a.Day.Before(m.Since)) {
				m.Since = a.Day
			}
			if first.IsZero() || at.Before(first) {
				first = at
			}
		})
	}
	if first.IsZero() {
		return nil
	}
	var out []Month
	for at := first; !at.After(today); at = at.AddDate(0, 1, 0) {
		m := Month{Month: at}
		if known := byMonth[at]; known != nil {
			m = *known
		}
		for _, s := range list {
			if len(s.Points) > 0 && monthOf(s.first()).Before(at) && !slices.ContainsFunc(s.Points, func(p Point) bool { return monthOf(p.Day).Equal(at) }) {
				m.Missing = append(m.Missing, s.Name)
			}
		}
		out = append(out, m)
	}
	return out
}

// Step is how much time one value of a chart stands for.
type Step int

const (
	Daily Step = iota
	Weekly
	Monthly
)

func (s Step) start(d Day) Day {
	switch s {
	case Weekly:
		return weekOf(d)
	case Monthly:
		return monthOf(d)
	}
	return d
}

func (s Step) next(d Day) Day {
	switch s {
	case Weekly:
		return d.AddDate(0, 0, 7)
	case Monthly:
		return d.AddDate(0, 1, 0)
	}
	return d.AddDate(0, 0, 1)
}

// Sample is one value of a chart. If a library was not measured, there is no sum: it would look
// as if the library was gone.
type Sample struct {
	Day      Day // of the last measurement, or where the gap is
	Bytes    int64
	Known    bool
	Imported bool // at least a part of it
}

// Timeline adds up the libraries over time, from a day on.
func Timeline(list []Series, from, today Day, step Step) []Sample {
	list = slices.DeleteFunc(slices.Clone(list), func(s Series) bool { return len(s.Points) == 0 })
	if len(list) == 0 {
		return nil
	}
	begin := list[0].first()
	for _, s := range list {
		if s.first().Before(begin) {
			begin = s.first()
		}
	}
	if begin.Before(from) {
		begin = from
	}
	at := make([]int, len(list)) // the next point of each library
	for i, s := range list {
		for at[i] < len(s.Points) && s.Points[at[i]].Day.Before(step.start(begin)) {
			at[i]++
		}
	}
	var out []Sample
	for start := step.start(begin); !start.After(today); start = step.next(start) {
		end := step.next(start)
		v := Sample{Day: start, Known: true}
		some := false
		for i, s := range list {
			if !s.first().Before(end) {
				continue // it was not there yet
			}
			some = true
			found := false
			for ; at[i] < len(s.Points) && s.Points[at[i]].Day.Before(end); at[i]++ {
				found = true
			}
			if !found {
				v.Known = false
				continue
			}
			p := s.Points[at[i]-1]
			v.Bytes += p.Bytes
			v.Imported = v.Imported || p.Imported
			if p.Day.After(v.Day) {
				v.Day = p.Day
			}
		}
		if !some {
			continue
		}
		if !v.Known {
			v.Bytes, v.Imported = 0, false
		}
		out = append(out, v)
	}
	if n := len(out); n > 1 && !out[n-1].Known {
		out = out[:n-1] // it is not over yet
	}
	return out
}

// What an estimate needs.
const (
	outlookWindow = 180 // days it looks back
	outlookDays   = 60  // that have to be compared
	outlookSteps  = 8
	outlookFresh  = 7 // days the last measurement can be old
)

// Outlook is how long the free space of a drive may last.
type Outlook struct {
	Enough bool  // there is enough history for an estimate
	Daily  int64 // bytes more on an average day
	Days   int   // until it is full, 0 if nothing grows
}

// Estimate goes on with the increase of the last months. Every library on the drive needs enough
// history, or the estimate would be too good.
func Estimate(list []Series, free int64, today Day) Outlook {
	var rate float64
	if len(list) == 0 {
		return Outlook{}
	}
	for _, s := range list {
		covered, compared, change := 0, 0, int64(0)
		s.steps(func(a, b Point) {
			if days(a.Day, today) <= outlookWindow {
				covered += days(a.Day, b.Day)
				change += b.Bytes - a.Bytes
				compared++
			}
		})
		if covered < outlookDays || compared < outlookSteps || days(s.Points[len(s.Points)-1].Day, today) > outlookFresh {
			return Outlook{}
		}
		rate += float64(change) / float64(covered)
	}
	out := Outlook{Enough: true, Daily: int64(rate)}
	if rate >= 1 {
		out.Days = int(min(float64(free)/rate, 1e6))
	}
	return out
}
