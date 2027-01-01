package usage

import (
	"slices"
	"testing"
	"time"
)

func day(text string) Day {
	d, err := time.Parse(time.DateOnly, text)
	if err != nil {
		panic(err)
	}
	return d
}

func series(name string, points ...Point) Series { return Series{Name: name, Points: points} }

func at(text string, bytes int64) Point { return Point{Day: day(text), Bytes: bytes} }
func before(text string, bytes int64) Point {
	return Point{Day: day(text), Bytes: bytes, Imported: true}
}

// A day is one of the calendar where the owner lives, also on those with 23 or 25 hours.
func TestDaysAreThoseOfTheZone(t *testing.T) {
	t.Parallel()
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	for moment, want := range map[string]string{
		"2026-03-28T22:59:59Z": "2026-03-28",
		"2026-03-28T23:00:00Z": "2026-03-29", // the night without an hour
		"2026-03-29T21:59:59Z": "2026-03-29",
		"2026-03-29T22:00:00Z": "2026-03-30",
		"2026-10-25T22:59:59Z": "2026-10-25", // 25 hours
		"2026-12-31T23:30:00Z": "2027-01-01",
	} {
		when, err := time.Parse(time.RFC3339, moment)
		if err != nil {
			t.Fatal(err)
		}
		if got := DayOf(when, berlin).Format(time.DateOnly); got != want {
			t.Errorf("%s: %s, want %s", moment, got, want)
		}
	}
	if weekOf(day("2026-03-01")) != day("2026-02-23") || weekOf(day("2026-03-02")) != day("2026-03-02") {
		t.Error("weeks begin on Monday")
	}
}

// Movies: 100 in January, 130 at its end, 120 at the end of February, nothing in March, 160 in
// April. Series start in February with 1000, which is no increase, and grow by 50.
func TestMonthsByHand(t *testing.T) {
	t.Parallel()
	list := []Series{
		series("Movies", at("2026-01-05", 100), at("2026-01-31", 130), at("2026-02-14", 150), at("2026-02-28", 120), at("2026-04-10", 160)),
		series("Series", at("2026-02-10", 1000), at("2026-02-28", 1030), at("2026-03-31", 1050)),
		series("Empty"),
	}
	got := Months(list, day("2026-05-02"))
	want := []struct {
		bytes   int64
		known   bool
		since   string
		missing []string
	}{{30, true, "", nil}, {-10 + 30, true, "", nil}, {20, true, "", []string{"Movies"}}, {40, true, "2026-02-28", []string{"Series"}}, {0, false, "", []string{"Movies", "Series"}}}
	if len(got) != len(want) {
		t.Fatalf("%+v", got)
	}
	for i, w := range want {
		m := got[i]
		since := ""
		if !m.Since.IsZero() {
			since = m.Since.Format(time.DateOnly)
		}
		if m.Month.Month() != time.Month(i+1) || m.Bytes != w.bytes || m.Known != w.known || since != w.since || !slices.Equal(m.Missing, w.missing) {
			t.Errorf("%s: %+v", m.Month.Month(), m)
		}
	}
	if Months([]Series{series("New", at("2026-01-05", 100))}, day("2026-02-01")) != nil || Months(nil, day("2026-02-01")) != nil {
		t.Error("one measurement is no increase")
	}
}

// Two programs count differently. The jump between them is no increase, and no month changes when
// measurements are thinned out.
func TestTwoProgramsAreNotCompared(t *testing.T) {
	t.Parallel()
	s := series("Movies", before("2026-01-01", 500), before("2026-01-20", 520), at("2026-01-21", 700), at("2026-01-31", 705))
	if got := Months([]Series{s}, day("2026-01-31")); len(got) != 1 || got[0].Bytes != 25 {
		t.Errorf("%+v", got)
	}
}

// One library without a measurement leaves a gap in the sum. It does not look as if it was gone.
func TestTheTimelineHasGapsInsteadOfDrops(t *testing.T) {
	t.Parallel()
	list := []Series{
		series("Movies", at("2026-01-01", 100), at("2026-01-02", 110), at("2026-01-04", 130), at("2026-01-05", 130)),
		series("Series", at("2026-01-02", 1000), at("2026-01-03", 1001), at("2026-01-04", 1002)),
	}
	check := func(got []Sample, want ...int64) {
		t.Helper()
		var bytes []int64
		for _, v := range got {
			if !v.Known {
				v.Bytes = -1
			}
			bytes = append(bytes, v.Bytes)
		}
		if !slices.Equal(bytes, want) {
			t.Errorf("%v, want %v", bytes, want)
		}
	}
	// On the 5th only one of them was measured so far, which is not over yet.
	check(Timeline(list, day("2025-01-01"), day("2026-01-05"), Daily), 100, 1110, -1, 1132)
	// The day after, it stays a gap.
	check(Timeline(list, day("2025-01-01"), day("2026-01-06"), Daily), 100, 1110, -1, 1132, -1)
	check(Timeline(list, day("2026-01-03"), day("2026-01-04"), Daily), -1, 1132)
	check(Timeline(list[:1], day("2026-01-02"), day("2026-01-05"), Daily), 110, -1, 130, 130)
	// The week from Monday, the 29th of December, and that from the 5th of January.
	check(Timeline(list, day("2025-01-01"), day("2026-01-11"), Weekly), 1132)
	check(Timeline(list, day("2025-01-01"), day("2026-02-11"), Monthly), 1132)
	check(Timeline(nil, day("2025-01-01"), day("2026-02-11"), Daily))
	// A library that was emptied for real is zero and no gap.
	check(Timeline([]Series{series("x", at("2026-01-01", 5), at("2026-01-02", 0))}, day("2025-01-01"), day("2026-01-02"), Daily), 5, 0)
}

func TestThinningKeepsMonthsAndBeginnings(t *testing.T) {
	t.Parallel()
	today := day("2027-01-01")
	var all []Point
	for d := day("2022-03-10"); !d.After(today); d = d.AddDate(0, 0, 1) {
		all = append(all, Point{Day: d, Bytes: int64(len(all)) * int64(len(all)), Imported: d.Before(day("2024-06-15"))})
	}
	thin := Thin(all, today)
	if len(thin) > keptDaily+1+(keptWeekly-keptDaily)/7+24+36 || len(thin) < keptDaily {
		t.Errorf("%d of %d are left", len(thin), len(all))
	}
	if !slices.Equal(Thin(thin, today), thin) {
		t.Error("the second time takes more away")
	}
	before, after := Months([]Series{{Points: all}}, today), Months([]Series{{Points: thin}}, today)
	if len(before) != len(after) {
		t.Fatalf("%d and %d months", len(before), len(after))
	}
	for i := range before {
		if before[i].Bytes != after[i].Bytes {
			t.Errorf("%s was %d and is %d", before[i].Month.Format("2006-01"), before[i].Bytes, after[i].Bytes)
		}
	}
	// Years later nothing but the months is left, and they are the same.
	later := Thin(thin, day("2031-01-01"))
	if len(later) > 12*5+4 {
		t.Errorf("%d are left", len(later))
	}
	for i, m := range Months([]Series{{Points: later}}, today) {
		if m.Bytes != before[i].Bytes {
			t.Errorf("%s: %d", m.Month.Format("2006-01"), m.Bytes)
		}
	}
}

// 10 more each day on one library and 5 less on the other, 500 left: 100 days.
func TestEstimateByHand(t *testing.T) {
	t.Parallel()
	today := day("2026-06-30")
	grow := func(name string, from string, by int64, every int) Series {
		s := series(name)
		for d, n := day(from), int64(1000); !d.After(today); d, n = d.AddDate(0, 0, every), n+by*int64(every) {
			s.Points = append(s.Points, Point{Day: d, Bytes: n})
		}
		return s
	}
	movies, other := grow("Movies", "2026-04-01", 10, 1), grow("Series", "2026-01-01", -5, 1)
	if got := Estimate([]Series{movies, other}, 500, today); got != (Outlook{Enough: true, Daily: 5, Days: 100}) {
		t.Errorf("%+v", got)
	}
	if got := Estimate([]Series{other}, 500, today); !got.Enough || got.Days != 0 {
		t.Errorf("nothing grows: %+v", got)
	}
	short := grow("Short", "2026-05-10", 10, 1) // 51 days
	old := Series{Points: movies.Points[:70]}
	foreign := series("x", before("2026-01-01", 1), at("2026-06-30", 1000000))
	for name, list := range map[string][]Series{"a short history": {movies, short}, "an old one": {old}, "two programs": {foreign}, "nothing": nil} {
		if got := Estimate(list, 500, today); got.Enough {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if got := Estimate([]Series{grow("Tiny", "2026-01-01", 1, 1)}, 1<<60, today); got.Days != 1e6 {
		t.Errorf("%+v", got)
	}
}
