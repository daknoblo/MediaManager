package naming

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

// Cinemas and catalogs do not always count the same.
const yearSlack = 1

func near(a, b int) bool { return a-b <= yearSlack && b-a <= yearSlack }

// possible reports whether something can have been released in a year. "2049" is part of a
// title.
func possible(year int) bool { return year <= time.Now().Year()+1 }

// yearsIn returns the numbers of a name that can be years. The one at the start is kept
// apart: it usually belongs to the title.
func yearsIn(name string) (years []int, lead int) {
	name = editionTag.ReplaceAllString(idTag.ReplaceAllString(name, " "), " ")
	for _, m := range yearPlain.FindAllStringIndex(name, -1) {
		if (m[0] > 0 && isWord(name[:m[0]], false)) || (m[1] < len(name) && isWord(name[m[1]:], true)) {
			continue
		}
		year, _ := strconv.Atoi(name[m[0]:m[1]])
		switch {
		case !possible(year):
		case strings.TrimLeft(name[:m[0]], " ._-([{") == "":
			lead = year
		default:
			years = append(years, year)
		}
	}
	return years, lead
}

// claims returns the years the place of a file speaks of. A year in brackets is one of the
// directory, any other only counts if the file has none itself.
func claims(file string) (years []int, lead int) {
	parts := strings.Split(compose.Replace(file), "/")
	years, lead = yearsIn(parts[len(parts)-1])
	for _, dir := range slices.Backward(parts[:len(parts)-1]) {
		if specialsDir[strings.ToLower(strings.TrimSpace(dir))] || seasonDir.MatchString(dir) || partDirectory.MatchString(dir) {
			continue
		}
		above, first := yearsIn(dir)
		if len(years) == 0 {
			years = above
			if lead == 0 {
				lead = first
			}
		} else if m := yearBrackets.FindStringSubmatch(dir); m != nil {
			if year, _ := strconv.Atoi(m[1]); possible(year) && slices.Contains(above, year) {
				years = append(years, year)
			}
		}
		break
	}
	return years, lead
}

// Contradict reports whether the places of two files speak of different years. Whatever
// they are assigned to, they are no versions of each other then: a movie and its remake
// often have the same name. In doubt they contradict, which only keeps files.
func Contradict(a, b string) bool {
	one, first := claims(a)
	two, second := claims(b)
	missing := func(from, in []int) bool {
		return slices.ContainsFunc(from, func(y int) bool { return !slices.ContainsFunc(in, func(z int) bool { return near(y, z) }) })
	}
	if len(one) > 0 && len(two) > 0 {
		return missing(one, two) || missing(two, one)
	}
	if first > 0 {
		one = append(one, first)
	}
	if second > 0 {
		two = append(two, second)
	}
	return len(one) > 0 && len(two) > 0 && !slices.ContainsFunc(one, func(y int) bool { return !missing([]int{y}, two) })
}

// OtherYear reports whether a name speaks of another year than the one a title is from, so
// that it cannot be meant. What the file itself says counts more than its directory.
func OtherYear(n domain.FileName, kind, title string, year int) bool {
	if year <= 0 {
		return false
	}
	words := strings.Fields(Key(title))
	says := func(y int) bool { return y > 0 && !slices.Contains(words, strconv.Itoa(y)) }
	own, above := says(n.OwnYear), says(n.AboveYear)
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

// ownYear is the year in the name of a movie, wherever it is.
func ownYear(stem string, title int) int {
	if title > 0 {
		return title
	}
	_, year := lastYear(editionTag.ReplaceAllString(stem, " "), -1)
	return year
}

// aboveYear is the year of a directory if it speaks of the same title as the file. That of
// a collection does not.
func aboveYear(dir, above string, year int, title string) int {
	if title == "" || Same(title, above) || yearBrackets.MatchString(dir) {
		return year
	}
	return 0
}
