package web

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/i18n"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/usage"
)

// StorageData is the model of the statistics about space.
type StorageData struct {
	Layout Layout
	usage.Report
	Done         bool // something was taken over
	Days, Events int
}

// StorageImportData is the model of taking over the history of enhancer.
type StorageImportData struct {
	Layout    Layout
	Found     *usage.Import
	Changed   bool // somebody has chosen other folders and has to look again
	Taken     bool
	Forgotten bool
	Error     string
}

func (d StorageData) url(folder int64, period string) string {
	if period == usage.PeriodYear {
		period = ""
	}
	id := ""
	if folder > 0 {
		id = strconv.FormatInt(folder, 10)
	}
	return link("/stats/storage", "library", id, "period", period) + "#history"
}

func storageLink(pairs ...string) string {
	return link("/files", append([]string{"folder", LibraryFolders}, pairs...)...)
}

// portion is a part of a whole in percent, with one digit after the point.
func portion(t *i18n.Translator, part, whole int64) string {
	if whole <= 0 {
		return "0 %"
	}
	v := 100 * float64(part) / float64(whole)
	if part > 0 && v < 0.1 {
		return "< " + decimal(t, 0.1, 1) + " %"
	}
	return decimal(t, v, 1) + " %"
}

// width is the same for a bar, which stays visible if there is anything.
func width(part, whole int64) int {
	if whole <= 0 || part <= 0 {
		return 0
	}
	return max(1, min(100, int(math.Round(100*float64(part)/float64(whole)))))
}

// shareGroup is one way to divide the files.
type shareGroup struct {
	title, hint string
	param       string // of the list of files
	shares      []inventory.Share
	name        func(string) string
}

func (d StorageData) groups() []shareGroup {
	t := d.Layout.T
	known := func(name func(string) string) func(string) string {
		return func(v string) string {
			if v == inventory.None {
				return t.T("storage.unknown")
			}
			return name(v)
		}
	}
	return []shareGroup{
		{t.T("files.resolution"), "", "lines", d.Lines, known(linesName)},
		{t.T("files.codec"), "", "codec", d.Codecs, known(codecText)},
		{t.T("files.range"), "", "range", d.Ranges, known(rangeText)},
		{t.T("files.language"), t.T("storage.languageHint"), "language", d.Languages, known(func(v string) string { return languageText(t, v) })},
	}
}

func linesName(v string) string {
	n, _ := strconv.Atoi(v)
	return linesText(n)
}

// monthOfYear is a month with its year.
func monthOfYear(t *i18n.Translator, d time.Time) string {
	return t.T("month."+strconv.Itoa(int(d.Month()))) + " " + strconv.Itoa(d.Year())
}

func dayName(t *i18n.Translator, d time.Time) string { return shortDate(t, d.Format(time.DateOnly)) }

// signedChange is a change with its sign.
func signedChange(t *i18n.Translator, bytes int64) string {
	if bytes > 0 {
		return "+" + sizeText(t, bytes)
	}
	return signedSize(t, bytes)
}

// grownMonth is a month of the table, with the length of its bar.
type grownMonth struct {
	usage.Month
	share   int
	current bool
}

// grown returns the last months, the newest first.
func (d StorageData) grown() []grownMonth {
	list := d.Months
	if len(list) > monthsShown {
		list = list[len(list)-monthsShown:]
	}
	most := int64(1)
	for _, m := range list {
		most = max(most, m.Bytes, -m.Bytes)
	}
	var out []grownMonth
	for _, m := range slices.Backward(list) {
		out = append(out, grownMonth{m, width(max(m.Bytes, -m.Bytes), most), m.Month.Year() == d.Today.Year() && m.Month.Month() == d.Today.Month()})
	}
	return out
}

// The chart has a width of 1000 and is stretched to that of the page.
const (
	chartWidth  = 1000.0
	chartHeight = 240.0
)

type chartLine struct {
	path     string
	imported bool
}

// chart is a line with the numbers beside it. Text is no part of the picture, so that it has
// the same size on every screen.
type chart struct {
	lines       []chartLine
	gaps        []chartGap
	spots       []chartSpot
	low, high   int64
	first, last usage.Sample
	known       int
}

type chartGap struct{ x, width string }

type chartSpot struct{ x, width, text string }

func (d StorageData) chart() chart {
	var c chart
	t := d.Layout.T
	n := len(d.Chart)
	for _, v := range d.Chart {
		if !v.Known {
			continue
		}
		if c.known == 0 {
			c.first, c.low, c.high = v, v.Bytes, v.Bytes
		}
		c.known++
		c.last = v
		c.low, c.high = min(c.low, v.Bytes), max(c.high, v.Bytes)
	}
	if c.known == 0 {
		return c
	}
	// Some air, so that a library that hardly changes is no line along the edge.
	air := max((c.high-c.low)/20, c.high/200, 1)
	c.low, c.high = max(0, c.low-air), c.high+air
	x := func(i int) float64 {
		if n == 1 {
			return chartWidth / 2
		}
		return float64(i) * chartWidth / float64(n-1)
	}
	y := func(bytes int64) float64 { return chartHeight * (1 - float64(bytes-c.low)/float64(c.high-c.low)) }
	slot := chartWidth / float64(max(1, n-1))
	var path strings.Builder
	imported := false
	end := func() {
		if path.Len() > 0 {
			c.lines = append(c.lines, chartLine{path.String(), imported})
			path.Reset()
		}
	}
	for i, v := range d.Chart {
		text := dayName(t, v.Day) + ": "
		if !v.Known {
			end()
			if k := len(c.gaps); k == 0 || i == 0 || d.Chart[i-1].Known {
				c.gaps = append(c.gaps, chartGap{fmt.Sprintf("%.1f", max(0, x(i)-slot/2)), fmt.Sprintf("%.1f", slot)})
			} else {
				from, _ := strconv.ParseFloat(c.gaps[k-1].x, 64)
				c.gaps[k-1].width = fmt.Sprintf("%.1f", x(i)+slot/2-from)
			}
			text += t.T("storage.gap")
		} else {
			if path.Len() > 0 && imported != v.Imported {
				end()
			}
			if path.Len() == 0 {
				imported = v.Imported
				fmt.Fprintf(&path, "M%.1f %.1fh0", x(i), y(v.Bytes)) // alone it is a dot
			} else {
				fmt.Fprintf(&path, "L%.1f %.1f", x(i), y(v.Bytes))
			}
			text += sizeText(t, v.Bytes)
		}
		c.spots = append(c.spots, chartSpot{fmt.Sprintf("%.1f", x(i)-slot/2), fmt.Sprintf("%.1f", slot), text})
	}
	end()
	return c
}

func (c chart) hasImported() bool {
	return slices.ContainsFunc(c.lines, func(l chartLine) bool { return l.imported })
}

// summary says in words what the chart shows.
func (d StorageData) summary(c chart) string {
	t := d.Layout.T
	text := t.T("storage.chartText", sizeText(t, c.first.Bytes), dayName(t, c.first.Day), sizeText(t, c.last.Bytes), dayName(t, c.last.Day))
	if len(c.gaps) > 0 {
		text += " " + plural(t, "storage.gaps", len(c.gaps))
	}
	return text
}

// chosen names what the chart is about.
func (d StorageData) chosen() string {
	for _, l := range d.Libraries {
		if l.ID == d.Query.Folder {
			return l.Path
		}
	}
	return d.Layout.T.T("storage.all")
}

// unmeasured are libraries without a recent measurement, the reason for gaps at the end.
func (d StorageData) unmeasured() []string {
	var out []string
	for _, l := range d.Libraries {
		empty := l.Measured.IsZero() && l.Files == 0 && l.Problem == "" && !l.ScannedAt.IsZero()
		if d.Today.Sub(l.Measured) > 48*time.Hour && !empty {
			out = append(out, l.Path)
		}
	}
	return out
}

// outlook says how long the space may last.
func outlook(t *i18n.Translator, o usage.Outlook) string {
	switch {
	case !o.Enough:
		return t.T("storage.outlook.young")
	case o.Days == 0 && o.Daily <= 0:
		return t.T("storage.outlook.steady")
	}
	const month = 30.44
	switch days := float64(o.Days); {
	case days < 14:
		return t.T("storage.outlook.soon")
	case days < 2*month:
		return t.T("storage.outlook.weeks", int(math.Round(days/7)))
	case days < 24*month:
		return t.T("storage.outlook.months", int(math.Round(days/month)))
	case days < 3650:
		return t.T("storage.outlook.years", int(math.Round(days/365)))
	}
	return t.T("storage.outlook.long")
}

// targetName is the name of a select for a library of enhancer.
func targetName(id int64) string { return "target-" + strconv.FormatInt(id, 10) }
