package naming

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

var (
	bracketYear = regexp.MustCompile(`[(\[](?:19|20)[0-9]{2}[)\]]`)
	joined      = regexp.MustCompile(`^[\s._]*[+&][\s._]*\p{L}`)
	episodeMark = rx(`(?:^|[^a-z0-9])(?:s[0-9]{1,4}[\s._-]*e[0-9]{1,4}|[0-9]{1,2}x[0-9]{2,3})`)
	// What stands between two marks of the same series.
	betweenMarks = rx(`(?:^|[^\p{L}])(?:und|and|bis|to|et|e|ep|episode|folge)(?:[^\p{L}]|$)`)
	letters      = regexp.MustCompile(`\p{L}{2}`)
)

func ownName(file string) string {
	name := path.Base(compose.Replace(file))
	return strings.TrimSuffix(name, path.Ext(name))
}

// Several reports whether the own name of a file is that of two titles, such as a double
// feature or the two halves of a crossover. It is none of them alone.
func Several(file string) bool {
	name := ownName(file)
	if tags := tmdbTag.FindAllStringSubmatch(name, -1); slices.ContainsFunc(tags, func(m []string) bool { return m[1] != tags[0][1] }) {
		return true
	}
	name = untagged(name)
	years := bracketYear.FindAllStringIndex(name, -1)
	if len(years) > 1 || (len(years) == 1 && joined.MatchString(name[years[0][1]:])) {
		return true
	}
	marks := episodeMark.FindAllStringIndex(name, -1)
	for i := 1; i < len(marks); i++ {
		if letters.MatchString(betweenMarks.ReplaceAllString(name[marks[i-1][1]:marks[i][0]], " ")) {
			return true
		}
	}
	return false
}

// More reports whether the own name of a movie says something else behind its year: another year,
// or words that are neither a cut nor technical. It can be a second movie, a subtitle or a note.
func More(file string, year int, names ...string) bool {
	name := untagged(ownName(file))
	all := titleYears(name)
	if slices.ContainsFunc(all, func(y yearAt) bool { return !y.lead && !near(y.year, year) && !named(y.year, names) }) {
		return true
	}
	m := bracketYear.FindStringIndex(name)
	if m == nil {
		return false
	}
	return says(name[m[1]:])
}

// SeasonOfOther reports whether a directory of a season names anything else as well, such as
// "Season 1 Spin-off".
func SeasonOfOther(file string) bool {
	return slices.ContainsFunc(strings.Split(compose.Replace(path.Dir(file)), "/"), func(dir string) bool {
		m := seasonDir.FindStringSubmatchIndex(dir)
		return m != nil && says(dir[m[3]:])
	})
}

// says reports whether what stands behind the title has words of its own, that are neither a cut
// nor technical nor a language.
func says(rest string) bool {
	rest = strings.Trim(untagged(rest), " ._-")
	if rest == "" || Edition("x "+rest) != "" {
		return false
	}
	title, _ := Title(rest)
	title = strings.ToLower(title)
	return !generic.MatchString(title) && !partDirectory.MatchString(title) && slices.ContainsFunc(strings.Fields(title), func(w string) bool {
		return letters.MatchString(w) && !companionWords[w] && !technicalWords[w]
	})
}

var technicalWords = words(`version complete komplett season staffel remastered remaster restored proper repack rerip internal dubbed subbed dl ml hdr sdr uhd hd sd remux web bluray dvd copy kopie original cut edition imax open matte 3d`)
