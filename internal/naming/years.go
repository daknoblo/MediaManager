package naming

import (
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

// Cinemas and catalogs do not always count the same.
const yearSlack = 1

func near(a, b int) bool { return a-b <= yearSlack && b-a <= yearSlack }

// possible reports whether something can have been released in a year. "2049" is part of a
// title.
func possible(year int) bool { return year <= time.Now().Year()+1 }

var (
	remaster = rx(`(?:digital(?:ly)?[\s._-]*)?(?:remaster|restor|restaur)[a-z]*`)
	// Behind and before a year: nothing but signs, or a word about a new release.
	remasterNext   = rx(`^[\s._\-)\]]*(?:digital(?:ly)?[\s._-]*)?(?:remaster|restor|restaur)`)
	remasterBefore = rx(`(?:remaster|restor|restaur)[a-z]*[\s._\-(\[]*$`)
	yearRange      = regexp.MustCompile(`([(\[](?:19|20)[0-9]{2}\s*)[-–]\s*(?:19|20)[0-9]{2}\s*[)\]]`)
	bySize         = regexp.MustCompile(`^(?:[xX×]|\s+[xX×]\s+)([0-9]{3,4})(?:[^0-9]|$)`)
	yearAttached   = regexp.MustCompile(`\p{L}{2}((?:19|20)[0-9]{2})`)
	collection     = rx(edge + `(?:collection|kollektion|sammlung|filmreihe|boxset|anthology|anthologie|(?:tri|duo|quadri|tetra|penta|hexa)log(?:y|ie))` + stop)
)

// yearAt is a number in a name that can be a year.
type yearAt struct {
	from, to, year int
	lead           bool // it starts the name, so it usually belongs to the title
}

// yearsIn finds all years in a name.
func yearsIn(name string) []yearAt {
	var out []yearAt
	for _, m := range yearPlain.FindAllStringIndex(name, -1) {
		if (m[0] > 0 && isWord(name[:m[0]], false)) || (m[1] < len(name) && isWord(name[m[1]:], true)) || sized(name[m[1]:]) {
			continue
		}
		if year, _ := strconv.Atoi(name[m[0]:m[1]]); possible(year) {
			out = append(out, yearAt{m[0], m[1], year, strings.TrimLeft(name[:m[0]], " ._-([{") == ""})
		}
	}
	return out
}

// sized reports whether what follows a number makes it the size of a picture, such as
// "1920 x 800". "1998 x264" is none.
func sized(rest string) bool {
	m := bySize.FindStringSubmatch(rest)
	return m != nil && m[1] != "264" && m[1] != "265" && m[1] != "266"
}

// titleYears finds the years a title can be from. That of a new release and the end of a
// range are left out: "1998 Remastered 2020" and "(1998-2003)" speak of 1998. This is only
// good enough to look for a title, never to tell files apart.
func titleYears(name string) []yearAt {
	ranges := yearRange.FindAllStringSubmatchIndex(name, -1)
	var out []yearAt
	for _, y := range yearsIn(name) {
		if slices.ContainsFunc(ranges, func(m []int) bool { return y.from >= m[3] && y.to <= m[1] }) {
			continue
		}
		if n := len(out); n > 0 && !out[n-1].lead && out[n-1].year < y.year {
			between := name[out[n-1].to:y.from]
			if remaster.MatchString(between) && strings.Trim(remaster.ReplaceAllString(between, ""), " ._-()[]") == "" {
				continue
			}
		}
		out = append(out, y)
	}
	return out
}

// attached finds a year that is written to the last word of the title.
func attached(name string) int {
	if m := strong.FindStringIndex(name); m != nil {
		name = name[:m[0]]
	}
	for _, m := range slices.Backward(yearAttached.FindAllStringSubmatchIndex(name, -1)) {
		if year, _ := strconv.Atoi(name[m[2]:m[3]]); possible(year) && (m[3] == len(name) || !isWord(name[m[3]:], true)) {
			return year
		}
	}
	return 0
}

// statement is what the place of a file says about years.
type statement struct {
	own  []int // the name of the file
	all  []int // with the directories
	lead int
}

func untagged(name string) string {
	return editionTag.ReplaceAllString(idTag.ReplaceAllString(name, " "), " ")
}

// spoken returns every number of a name that can be a year, however it is written. The one
// at the start is kept apart, unless there is nothing else.
func spoken(name string) (years []int, lead int) {
	name = untagged(name)
	for _, m := range yearPlain.FindAllStringIndex(name, -1) {
		before, after := name[:m[0]], name[m[1]:]
		if (before != "" && isWord(before, false)) || (after != "" && unicode.IsNumber([]rune(after)[0])) || sized(after) {
			continue // letters can follow, as in "1998HD"
		}
		year, _ := strconv.Atoi(name[m[0]:m[1]])
		switch {
		case !possible(year):
		case strings.Trim(before, " ._-([{") == "" && strings.Trim(after, " ._-)]}") != "":
			lead = year
		default:
			years = append(years, year)
		}
	}
	if year := attached(name); year > 0 {
		years = append(years, year)
	}
	return years, lead
}

// claims returns the years the place of a file speaks of, without any exception: its name
// and all its directories.
func claims(file string) statement {
	parts := strings.Split(compose.Replace(file), "/")
	last := len(parts) - 1
	stem := strings.TrimSuffix(parts[last], path.Ext(parts[last]))
	var out statement
	out.own, out.lead = spoken(stem)
	if len(out.own) == 1 && strings.Trim(stem, " ._-()[]") == strconv.Itoa(out.own[0]) {
		out.own, out.lead = nil, out.own[0] // a file that is only called "1917"
	}
	out.all = slices.Clone(out.own)
	for _, dir := range slices.Backward(parts[:last]) {
		above, first := spoken(dir)
		out.all = append(out.all, above...)
		if out.lead == 0 {
			out.lead = first
		}
	}
	return out
}

// Contradict reports whether the places of two files speak of different years. Whatever
// they are assigned to, they are no versions of each other then: a movie and its remake
// often have the same name. In doubt they contradict, which only keeps files.
func Contradict(a, b string) bool {
	one, two := claims(a), claims(b)
	missing := func(from, in []int) bool {
		return slices.ContainsFunc(from, func(y int) bool { return !slices.ContainsFunc(in, func(z int) bool { return near(y, z) }) })
	}
	differ := func(x, y []int) bool { return len(x) > 0 && len(y) > 0 && (missing(x, y) || missing(y, x)) }
	if differ(one.own, two.own) || differ(one.all, two.all) || (one.lead > 0 && two.lead > 0 && !near(one.lead, two.lead)) {
		return true
	}
	if len(one.all) > 0 && len(two.all) > 0 {
		return false
	}
	for _, s := range []*statement{&one, &two} {
		if s.lead > 0 {
			s.all = append(s.all, s.lead)
		}
	}
	return len(one.all) > 0 && len(two.all) > 0 && !slices.ContainsFunc(one.all, func(y int) bool { return !missing([]int{y}, two.all) })
}

// Apart is Contradict for files that had several places: one contradiction is enough.
func Apart(a, b []string) bool {
	return slices.ContainsFunc(a, func(x string) bool {
		return slices.ContainsFunc(b, func(y string) bool { return Contradict(x, y) })
	})
}

// Foreign reports whether the place of a file speaks of another year than its title. Such
// a file can be right, but it is no version of one that does not.
func Foreign(file string, year int, names ...string) bool {
	c := claims(file)
	years := c.own
	if len(years) == 0 {
		years = c.all
	}
	if len(years) == 0 && c.lead > 0 {
		years = []int{c.lead}
	}
	return year > 0 && len(years) > 0 && !slices.ContainsFunc(years, func(y int) bool { return near(y, year) || named(y, names) })
}

// OtherYear reports whether a name speaks of another year than the one a title is from, so
// that it cannot be meant. What the file itself says counts more than its directory. The
// title can have several names, as in different languages.
func OtherYear(n domain.FileName, kind string, year int, names ...string) bool {
	if year <= 0 {
		return false
	}
	says := func(y int) bool { return y > 0 && !named(y, names) }
	own, above := says(n.OwnYear), says(n.AboveYear)
	if own && n.Reissue && year < n.OwnYear && slices.ContainsFunc(names, func(t string) bool { return Same(t, n.Title) || Same(t, n.AltTitle) }) {
		own = false // the year of the new release
	}
	if kind == media.MediaSeries {
		if above {
			// Episodes can carry the year of their season, which is never before the series.
			return !near(n.AboveYear, year) || (own && n.OwnYear < year-yearSlack)
		}
		return own && !near(n.OwnYear, year)
	}
	if own {
		return !near(n.OwnYear, year)
	}
	return above && !near(n.AboveYear, year)
}

// SeasonYear reports whether the year in the name of an episode can be that of its season,
// so that a series from before can be meant if there is none from that year.
func SeasonYear(n domain.FileName, kind string, year int) bool {
	return kind == media.MediaSeries && year > 0 && n.AboveYear == 0 && n.Season > 1 && n.OwnYear > year && n.OwnYear-year <= 2*n.Season
}

// named reports whether a number is part of a title.
func named(year int, titles []string) bool {
	return slices.ContainsFunc(titles, func(t string) bool {
		return slices.ContainsFunc(strings.Fields(Key(t)), func(w string) bool { return strings.HasSuffix(w, strconv.Itoa(year)) })
	})
}

// ownYear is the year in the name of a movie, wherever it is. Reissue is set if a word next
// to it says that it can be that of a new release.
func ownYear(stem string, title int) (year int, reissue bool) {
	stem = groupLead.ReplaceAllString(untagged(stem), "")
	years := slices.DeleteFunc(titleYears(stem), func(y yearAt) bool { return y.lead })
	if len(years) == 1 {
		y := years[0]
		reissue = len(yearPlain.FindAllString(stem, -1)) == 1 && (remasterNext.MatchString(stem[y.to:]) || remasterBefore.MatchString(stem[:y.from]))
	}
	if title > 0 {
		return title, reissue
	}
	for _, y := range slices.Backward(years) {
		if !dated(stem, y) {
			return y.year, reissue
		}
	}
	return attached(stem), false
}

// dated reports whether a year is the beginning of a date.
func dated(name string, y yearAt) bool {
	return slices.ContainsFunc(episodeDate.FindAllStringSubmatchIndex(name, -1), func(m []int) bool { return m[2] == y.from })
}

// yearAbove is the year of the nearest directory that names one and speaks of the same
// title as the file. That of a collection does not, and neither does one further up that is
// called something else.
func yearAbove(dirs []string, title string, series bool) int {
	names, passed := []string{title}, false
	for _, dir := range slices.Backward(dirs) {
		if specialsDir[strings.ToLower(strings.TrimSpace(dir))] || seasonDir.MatchString(dir) || partDirectory.MatchString(dir) {
			continue
		}
		dir = partDisc.ReplaceAllString(idTag.ReplaceAllString(dir, " "), " ")
		if series {
			dir = beforeSeason(dir)
		}
		above, year := Title(dir)
		same := slices.ContainsFunc(names, func(n string) bool { return Same(n, above) })
		if year > 0 && (same || (!passed && (title == "" || (yearBrackets.MatchString(dir) && !collection.MatchString(above))))) {
			return year
		}
		if above != "" {
			names, passed = append(names, above), true
		}
	}
	return 0
}
