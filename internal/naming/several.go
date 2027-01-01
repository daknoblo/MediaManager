package naming

import (
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

var (
	bracketYear = regexp.MustCompile(`[(\[](?:19|20)[0-9]{2}[)\]]`)
	plus        = regexp.MustCompile(`(?:^|[\s._])[+&](?:[\s._]|$)|^[+&]`)
	episodeMark = rx(`(?:^|[^a-z0-9])(?:s([0-9]{1,4})[\s._-]*e([0-9]{1,4})|([0-9]{1,2})x([0-9]{2,3}))`)
	// What stands between two marks of the same series.
	betweenMarks = rx(`(?:^|[^\p{L}])(?:und|and|bis|to|et|e|ep|episode|folge)(?:[^\p{L}]|$)`)
	letters      = regexp.MustCompile(`\p{L}{2}`)
	joined       = rx(`^[\s._\-)\]]*(?:and|und)[\s._-]`)
	discWord     = rx(`^(?:cd|dvd|disc|disk)[\s._-]*(?:[0-9]{1,2}|[a-d])$`)
)

func ownName(file string) string {
	name := path.Base(compose.Replace(file))
	return strings.TrimSuffix(name, path.Ext(name))
}

// speaking returns the own name of a file, or that of its directory if it has none that says
// anything.
func speaking(file string) string {
	name := ownName(file)
	lead := untagged(name)
	if m := episodeMark.FindStringIndex(lead); m != nil {
		lead = lead[:m[0]] // the title of an episode is not that of the series
	}
	if title, _ := Title(partDisc.ReplaceAllString(lead, " ")); title != "" && !discWord.MatchString(title) && !generic.MatchString(strings.ToLower(title)) {
		return name
	}
	for _, dir := range slices.Backward(strings.Split(compose.Replace(path.Dir(file)), "/")) {
		if dir != "." && !partDirectory.MatchString(dir) && !seasonDir.MatchString(dir) && !discDirs[strings.ToLower(dir)] && !specialsDir[strings.ToLower(dir)] {
			return dir
		}
	}
	return name
}

// Several reports whether the own name of a file, or its directory if it has none, is that of two titles, such as a double
// feature or the two halves of a crossover. It is none of them alone.
func Several(file string) bool {
	return twice(ownName(file)) || twice(speaking(file))
}

func twice(name string) bool {
	if tags := tmdbTag.FindAllStringSubmatch(name, -1); slices.ContainsFunc(tags, func(m []string) bool { return m[1] != tags[0][1] }) {
		return true
	}
	name = codec.ReplaceAllString(untagged(name), " ")
	marks := episodeMark.FindAllStringSubmatchIndex(name, -1)
	for i := 1; i < len(marks); i++ {
		// "S01E01 - Pilot - S01E02 - Storm" are two episodes with their titles.
		between := name[marks[i-1][1]:marks[i][0]]
		if m := plus.FindStringIndex(between); m != nil && strings.Trim(between[:m[0]], " ._-") == "" && says(between[m[1]:]) {
			return true // "+ Another S01E01"
		}
		if !follows(markOf(name, marks[i-1]), markOf(name, marks[i])) && letters.MatchString(betweenMarks.ReplaceAllString(between, " ")) {
			return true
		}
	}
	if len(marks) > 0 {
		name = name[:marks[0][0]] // what follows is the title of the episode
	}
	years := bracketYear.FindAllStringIndex(name, -1)
	for i := 1; i < len(years); i++ {
		if says(name[years[i-1][1]:years[i][0]]) {
			return true
		}
	}
	if len(years) > 0 {
		return added(name[years[0][1]:])
	}
	for _, y := range titleYears(name) {
		if !y.lead {
			return added(name[y.to:])
		}
	}
	return false
}

// added reports whether something with a name follows a "+" or "&", wherever it stands, or an
// "and" right behind the year.
func added(rest string) bool {
	if m := joined.FindStringIndex(rest); m != nil && says(rest[m[1]:]) {
		return true
	}
	return slices.ContainsFunc(plus.FindAllStringIndex(rest, -1), func(m []int) bool { return says(rest[m[1]:]) })
}

func markOf(name string, m []int) [2]int {
	var out [2]int
	at := 2
	if m[2] < 0 {
		at = 6
	}
	out[0], _ = strconv.Atoi(name[m[at]:m[at+1]])
	out[1], _ = strconv.Atoi(name[m[at+2]:m[at+3]])
	return out
}

// follows reports whether a mark is that of the same episode or of the next one.
func follows(a, b [2]int) bool { return a[0] == b[0] && (a[1] == b[1] || a[1]+1 == b[1]) }

// More reports whether the own name of a movie says something else behind its year: another year,
// or words that are neither a cut nor technical. It can be a second movie, a subtitle or a note.
func More(file string, year int, names ...string) bool {
	name := untagged(speaking(file))
	all := titleYears(name)
	if slices.ContainsFunc(all, func(y yearAt) bool { return !y.lead && !near(y.year, year) && !named(y.year, names) }) {
		return true
	}
	for _, y := range all {
		if !y.lead && near(y.year, year) && !named(y.year, names) {
			rest := strings.TrimLeft(name[y.to:], ")]} ")
			return says(rest) || added(rest)
		}
	}
	return false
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
	rest = strings.Trim(edition.ReplaceAllString(untagged(rest), " "), " ._-")
	if m := strong.FindStringIndex(rest); m != nil {
		rest = rest[:m[0]]
	}
	if discWord.MatchString(strings.Trim(rest, " ._-()[]")) {
		return false
	}
	return slices.ContainsFunc(strings.FieldsFunc(strings.ToLower(rest), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }), func(w string) bool {
		return letters.MatchString(w) && !companionWords[w] && !technicalWords[w] && !generic.MatchString(w)
	})
}

var technicalWords = words(`version complete komplett season staffel remastered remaster restored restauriert proper repack rerip internal dubbed subbed synced limited retail dl ml multi dual hdr sdr dv dovi hlg
	uhd hd sd sdtv remux web webdl webrip bluray dvd copy kopie original cut edition imax open matte 3d ac3 aac dts amzn nf netflix dsnp hmax atvp itunes omu ov fsk criterion collection
	extra extras bonus featurette featurettes trailer trailers sample subs subtitles untertitel kommentar`)
