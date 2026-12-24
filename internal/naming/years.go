package naming

import (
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
	yearRange      = regexp.MustCompile(`^\s*[-–]\s*$`)
	bySize         = rx(`^\s*[x×]\s*[0-9]{3,4}`)
	yearAttached   = regexp.MustCompile(`\p{L}{2}((?:19|20)[0-9]{2})`)
	collection     = rx(edge + `(?:collection|kollektion|sammlung|reihe|filmreihe|saga|box|boxset|anthology|anthologie|(?:tri|duo|quadri|tetra|penta|hexa)log(?:y|ie))` + stop)
)

// yearAt is a number in a name that can be a year.
type yearAt struct {
	from, to, year int
	lead           bool // it starts the name, so it usually belongs to the title
}

// yearsIn finds the years in a name. That of a new release of the same movie and the end
// of a range are left out, so "1998 Remastered 2020" and "(1998-2003)" speak of 1998.
func yearsIn(name string) []yearAt {
	var out []yearAt
	for _, m := range yearPlain.FindAllStringIndex(name, -1) {
		if (m[0] > 0 && isWord(name[:m[0]], false)) || (m[1] < len(name) && isWord(name[m[1]:], true)) || bySize.MatchString(name[m[1]:]) {
			continue
		}
		year, _ := strconv.Atoi(name[m[0]:m[1]])
		if !possible(year) {
			continue
		}
		at := yearAt{m[0], m[1], year, strings.TrimLeft(name[:m[0]], " ._-([{") == ""}
		if n := len(out); n > 0 && !out[n-1].lead {
			between := name[out[n-1].to:at.from]
			rest := strings.Trim(edition.ReplaceAllString(remaster.ReplaceAllString(between, ""), ""), " ._-()[]{}")
			again := rest == "" && (strings.ContainsFunc(between, unicode.IsLetter) || remasterNext.MatchString(name[at.to:]))
			if again || yearRange.MatchString(between) {
				continue
			}
		}
		out = append(out, at)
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

// claims returns the years the place of a file speaks of. The nearest directory that names
// any counts; next to a year of the file itself only one in brackets does.
func claims(file string) statement {
	parts := strings.Split(compose.Replace(file), "/")
	var out statement
	read := func(name string) (years []int, lead int) {
		for _, y := range yearsIn(name) {
			if y.lead {
				lead = y.year
			} else {
				years = append(years, y.year)
			}
		}
		if year := attached(name); len(years) == 0 && year > 0 {
			years = append(years, year)
		}
		return years, lead
	}
	out.own, out.lead = read(untagged(parts[len(parts)-1]))
	out.all = slices.Clone(out.own)
	for _, dir := range slices.Backward(parts[:len(parts)-1]) {
		if specialsDir[strings.ToLower(strings.TrimSpace(dir))] || seasonDir.MatchString(dir) || partDirectory.MatchString(dir) {
			continue
		}
		dir = untagged(dir)
		above, first := read(dir)
		if len(above) == 0 && first == 0 {
			continue
		}
		if len(out.own) == 0 {
			out.all = above
			if out.lead == 0 {
				out.lead = first
			}
			if len(above) == 0 {
				continue // only a number at the start, the next one can say more
			}
			break
		}
		if m := yearBrackets.FindStringSubmatch(dir); m != nil {
			if year, _ := strconv.Atoi(m[1]); possible(year) {
				out.all = append(out.all, year)
				break
			}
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
	if len(one.all) > 0 && len(two.all) > 0 {
		return differ(one.own, two.own) || differ(one.all, two.all)
	}
	for _, s := range []*statement{&one, &two} {
		if s.lead > 0 {
			s.all = append(s.all, s.lead)
		}
	}
	return len(one.all) > 0 && len(two.all) > 0 && !slices.ContainsFunc(one.all, func(y int) bool { return !missing([]int{y}, two.all) })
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
		later := n.OwnYear - year
		switch {
		case above && !near(n.AboveYear, year):
			return true
		case !own || near(n.OwnYear, year):
			return false
		}
		// Episodes can carry the year of their season. That is never before the series, and
		// nobody makes a series of the same name again that soon.
		return later < 0 || (!above && (n.Season < 2 || later > 2*n.Season))
	}
	if own {
		return !near(n.OwnYear, year)
	}
	return above && !near(n.AboveYear, year)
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
	stem = untagged(stem)
	years := slices.DeleteFunc(yearsIn(stem), func(y yearAt) bool { return y.lead })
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
// title as the file. That of a collection does not.
func yearAbove(dirs []string, title string, series bool) int {
	for _, dir := range slices.Backward(dirs) {
		if specialsDir[strings.ToLower(strings.TrimSpace(dir))] || seasonDir.MatchString(dir) || partDirectory.MatchString(dir) {
			continue
		}
		dir = partDisc.ReplaceAllString(idTag.ReplaceAllString(dir, " "), " ")
		if series {
			dir = beforeSeason(dir)
		}
		above, year := Title(dir)
		if year == 0 {
			continue
		}
		if title == "" || Same(title, above) || (yearBrackets.MatchString(dir) && !collection.MatchString(above)) {
			return year
		}
	}
	return 0
}
