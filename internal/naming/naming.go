// Package naming reads what the name and the place of a video file say about it:
// movie or episode, title, year, cut, part, and whether it is only a sample or an
// extra. It knows nothing about the content and asks nobody.
package naming

import (
	"cmp"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/identify"
)

// Version changes whenever Parse reads names differently, so that stored readings
// are renewed.
const Version = 3

// videos are the extensions that count as video files.
var videos = map[string]bool{"mkv": true, "mp4": true, "m4v": true, "mov": true, "avi": true, "webm": true, "ts": true, "mts": true, "m2ts": true,
	"flv": true, "wmv": true, "asf": true, "mpg": true, "mpeg": true, "vob": true, "ogv": true, "ogm": true, "3gp": true, "3g2": true, "m2v": true,
	"divx": true, "mxf": true}

// Extension returns the lower-case extension without its dot.
func Extension(name string) string {
	return strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))
}

// Video reports whether a file name has the extension of a video.
func Video(name string) bool { return videos[Extension(name)] && !strings.HasPrefix(name, ".") }

const (
	sep  = `[\s._-]*`
	edge = `(?:^|[\s._\-(\[{])`
	stop = `(?:$|[\s._\-)\]},])`
)

func rx(s string) *regexp.Regexp { return regexp.MustCompile(`(?i)` + s) }

var (
	// Directories inside the folder of a title. Those that can be a collection of
	// their own only count below another directory.
	extraDirs = map[string]domain.FileKind{"sample": domain.FileSample, "samples": domain.FileSample, "trailer": domain.FileTrailer, "trailers": domain.FileTrailer}
	bonusDirs = map[string]bool{"extra": true, "extras": true, "featurette": true, "featurettes": true, "behind the scenes": true, "deleted scenes": true,
		"interviews": true, "scenes": true, "shorts": true, "bonus": true, "bonus material": true, "bonusmaterial": true, "clips": true, "making of": true, "other": true,
		"backdrops": true}

	extraSuffix = rx(`[\s._-](sample|trailer)` + sep + `[0-9]{0,2}$`)
	bonusSuffix = rx(`(?:-(?:behindthescenes|deleted|deletedscenes?|featurette|interview|scene|short|clip|extra|other)[0-9]{0,2}|[\s._-](?:featurette|making[\s._-]?of|behind[\s._-]the[\s._-]scenes|deleted[\s._-]scenes?))$`)
	samplePart  = rx(edge + `sample` + stop)
	samplePre   = rx(`^sample(?:-|$)`)

	episodeSE   = rx(edge + `s([0-9]{1,3})` + sep + `e([0-9]{1,4})((?:` + sep + `e[0-9]{1,4}|-[0-9]{1,3}\b)*)`)
	episodeX    = rx(edge + `([0-9]{1,2})x([0-9]{2,3})((?:-?x[0-9]{2,3}|-[0-9]{2,3}\b)*)` + stop)
	episodeWord = rx(edge + `(?:staffel|season|series)` + sep + `([0-9]{1,3})` + sep + `(?:folge|episode|ep|e)` + sep + `([0-9]{1,4})` + stop)
	episodeOnly = rx(edge + `(?:folge|episode|ep|e)` + sep + `([0-9]{1,4})((?:-[0-9]{1,4}\b)?)` + stop)
	episodeDate = rx(edge + `((?:19|20)[0-9]{2}[\s._-](?:0[1-9]|1[0-2])[\s._-](?:0[1-9]|[12][0-9]|3[01]))` + stop)
	episodeLead = rx(`^([0-9]{1,3})(?:[\s._-]+[^0-9\s]|$)`)
	episodeTail = rx(`\s-\s([0-9]{1,4})(?:v[0-9])?(?:\s*[\[(].*)?$`)
	digits      = regexp.MustCompile(`[0-9]+`)

	seasonDir   = rx(`^(?:staffel|season|series|s)[\s._-]*([0-9]{1,4})(?:\b.*)?$`)
	seasonTail  = rx(`[\s._-]+(?:staffel|season|s)[\s._-]*([0-9]{1,3})(?:[\s._-].*)?$`)
	specialsDir = map[string]bool{"specials": true, "special": true, "staffel 0": true, "season 0": true, "staffel 00": true, "season 00": true}

	partDirectory = rx(`^(?:cd|dvd|disc|disk|part|pt|teil)[\s._-]*([1-9][0-9]?|[a-d])(?:[\s._-]*(?:of|von)[\s._-]*[0-9]{1,2})?$`)
	// Whatever can be the number of a part. Too much is no harm: it only keeps files.
	partMark   = regexp.MustCompile(`(?i)(^|[^\pL\pN])(?:(?:cd|dvd|disc|disk|part|pt|teil|episode|chapter|act|akt)[\s._-]*(?:[0-9]{1,2}|[a-h]|i{1,3}|iv|vi{0,3}|one|two|three|four|five|eins|zwei|drei|vier)(?:[\s._-]*(?:of|von)[\s._-]*[0-9]{1,2})?|[0-9]{1,2}[\s._-]*(?:of|von)[\s._-]*[0-9]{1,2}|[a-h1-9](?:\.[a-z0-9]{2,5})?$)`)
	partLetter = regexp.MustCompile(`(?i)(e[0-9]{1,4})[\s._-]?[a-h]\b`)
	partDisc   = rx(`[\s._\-(\[](?:cd|dvd|disc|disk)[\s._-]?([1-9][0-9]?|[a-d])` + stop)
	partWord   = rx(`[\s._\-(\[](?:part|pt|teil)[\s._-]?([1-9][0-9]?|[a-d])[)\]]?$`)
	partDash   = rx(`-(?:part|pt)([1-9][0-9]?)$`)
	partSoft   = rx(edge + `(?:part|pt|teil)[\s._-]?([1-9][0-9]?)` + stop)

	yearBrackets = regexp.MustCompile(`[(\[{]((?:19|20)[0-9]{2})[)\]}]`)
	yearPlain    = regexp.MustCompile(`(?:19|20)[0-9]{2}`)
	// "1982 Remastered 2017" is still the movie of 1982.
	restored   = regexp.MustCompile(`(?i)^[\s._\-)\]]*(?:digital(?:ly)?[\s._-]*)?(?:remaster|restor|restaur)[a-z]*[\s._\-(\[]*$`)
	tmdbTag    = rx(`[\[({]\s*tmdb(?:id)?\s*[-=:]?\s*([0-9]{1,9})\s*[\])}]`)
	idTag      = rx(`[\[({]\s*(?:tmdb|imdb|tvdb)(?:id)?\s*[-=:]?\s*[a-z0-9]+\s*[\])}]`)
	editionTag = rx(`\{edition-([^}]*)\}`)
	groupLead  = regexp.MustCompile(`^\s*\[[^\]]*\]\s*`)
	bracketed  = regexp.MustCompile(`\[[^\]]*\]`)

	// What only appears in technical descriptions ends the title.
	strong = rx(edge + `(?:(?:144|240|360|480|540|576|720|1080|1440|2160|4320)[pi]|4k|8k|uhd|[xh][\s.]?26[456]|hevc|avc|av1|xvid|divx|(?:bd|br|dvd|web|hd|hdtv|tv|sat)[\s-]?rip|blu[\s-]?ray|web[\s-]?dl|web[\s-]?hd|hdtv|dvd(?:[\s-]?r|5|9)?|remux|dts(?:[\s-]?hd)?|e?ac3|ddp?[257]\s?[01]|truehd|atmos|10bit|hdr10(?:plus|\+)?)` + stop)
	// What can be part of a title only counts next to something technical.
	weak = rx(`[\s_-]+(?:german|deutsch|english|englisch|multi|dual|dl|ml|web|hdr|sdr|dv|dovi|hlg|hd|sd|complete|repack|proper|internal|dubbed|subbed|synced|ac3|aac|ddp?|remastered|limited|retail|read[\s-]?nfo)$`)

	edition = rx(`(?:the[\s._-]+)?(?:director'?s?[\s._-]*cut|directors[\s._-]*cut|extended(?:[\s._-]+(?:edition|cut|version))?|theatrical(?:[\s._-]+(?:edition|cut|version|release))?|kinofassung|langfassung|unrated(?:[\s._-]+(?:edition|cut|version))?|uncut|ungek(?:ü|u|ue)rzt|uncensored|final[\s._-]+cut|special[\s._-]+edition|ultimate[\s._-]+(?:edition|cut)|redux|imax(?:[\s._-]+edition)?|open[\s._-]?matte|black[\s._-]+(?:and|&)[\s._-]+(?:white|chrome)|(?:half[\s._-]?)?(?:h-?sbs|h-?ou)|3d|assembly[\s._-]+cut|rogue[\s._-]+cut|snyder[\s._-]+cut|super[\s._-]+duper[\s._-]+cut|fan[\s._-]?edit)`)

	sources = []struct {
		pattern *regexp.Regexp
		code    string
	}{
		{rx(edge + `remux` + stop), "remux"}, {rx(edge + `(?:blu[\s._-]?ray|bd[\s._-]?rip|br[\s._-]?rip)` + stop), "bluray"},
		{rx(edge + `web(?:[\s._-]?(?:dl|rip|hd))?` + stop), "web"}, {rx(edge + `(?:hdtv|tv[\s._-]?rip|sat[\s._-]?rip)` + stop), "tv"},
		{rx(edge + `dvd(?:[\s._-]?(?:rip|r|5|9))?` + stop), "dvd"},
	}

	// Names that say nothing: numbers, hashes and placeholders.
	generic = rx(`^(?:(?:video|movie|film|untitled|unknown|unbekannt|disc|disk|cd|dvd|track|title|vts|episode|folge)(?: ?[0-9]+)*|[0-9a-f]{12,}|[a-z0-9]{24,})$`)

	compose = strings.NewReplacer("a\u0308", "ä", "o\u0308", "ö", "u\u0308", "ü", "A\u0308", "Ä", "O\u0308", "Ö", "U\u0308", "Ü", "e\u0301", "é", "e\u0300", "è")
)

// Sequels are written with numbers, words and Roman numerals.
var numerals = map[string]string{"one": "1", "two": "2", "three": "3", "four": "4", "five": "5", "eins": "1", "zwei": "2", "drei": "3", "i": "1", "v": "5",
	"teil": "part", "volume": "vol"}

// Key reduces a title to what has to agree between a file name and a catalog.
func Key(title string) string {
	folded := identify.Normalize(strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return r
	}, title))
	words := strings.Fields(folded)
	for i, w := range words {
		if n, ok := numerals[w]; ok && i > 0 {
			words[i] = n
		}
	}
	return strings.Join(words, " ")
}

var umlauts = strings.NewReplacer("ae", "a", "oe", "o", "ue", "u")

// Same reports whether two titles are the same apart from their spelling, with
// umlauts written either way.
func Same(a, b string) bool {
	x, y := Key(a), Key(b)
	return x != "" && (x == y || umlauts.Replace(x) == umlauts.Replace(y))
}

// Halves returns those of some paths that are the same except for the number of a part.
// Whatever they were taken for, none of them is complete.
func Halves(paths []string) map[string]bool {
	alike := map[string][]string{}
	for _, p := range paths {
		key := strings.ToLower(partLetter.ReplaceAllString(partMark.ReplaceAllString(p, "$1#"), "$1#"))
		alike[key] = append(alike[key], p)
	}
	out := map[string]bool{}
	for _, list := range alike {
		for _, p := range list {
			out[p] = len(list) > 1
		}
	}
	return out
}

// Unfinished reports whether a directory holds a download that is still being
// worked on.
func Unfinished(dir string) bool {
	lower := strings.ToLower(dir)
	return strings.HasPrefix(lower, "_unpack_") || strings.HasPrefix(lower, "_failed_") || lower == "__admin__" || lower == "incomplete"
}

// Parse reads a file name with the directories above it, relative to a folder with
// the given role.
func Parse(role domain.FolderRole, file string) domain.FileName {
	if role == domain.RoleOther {
		return domain.FileName{Kind: domain.FileOther, Season: -1}
	}
	file = compose.Replace(file)
	parts := strings.Split(file, "/")
	stem := strings.TrimSuffix(parts[len(parts)-1], path.Ext(file))
	dirs := parts[:len(parts)-1]
	out := domain.FileName{Season: -1}
	inPart := 0
	if len(dirs) > 0 && role != domain.RoleSeries {
		// "Example (2015)/CD1/example.avi" is half a movie, and so is "Example CD1/example.avi".
		last := len(dirs) - 1
		if m := partDirectory.FindStringSubmatch(dirs[last]); m != nil {
			inPart, dirs = partNumber(m[1]), dirs[:last]
		} else if m := partDisc.FindStringSubmatch(dirs[last]); m != nil {
			inPart = partNumber(m[1])
		} else if last > 0 {
			if m := partDirectory.FindStringSubmatch(dirs[last-1]); m != nil {
				inPart = partNumber(m[1])
			}
		}
	}
	for _, at := range append(slices.Clone(dirs), stem) {
		if m := tmdbTag.FindStringSubmatch(at); m != nil {
			out.TMDBID, _ = strconv.ParseInt(m[1], 10, 64)
		}
	}
	out.Source = sourceOf(stem)
	if out.Source == "" && len(dirs) > 0 {
		out.Source = sourceOf(dirs[len(dirs)-1])
	}
	text := idTag.ReplaceAllString(stem, " ")
	if kind := extra(dirs, text); kind != "" {
		out.Kind = kind
		return out
	}
	out.Edition = Edition(stem)
	if out.Edition == "" && len(dirs) > 0 && role != domain.RoleSeries {
		out.Edition = Edition(dirs[len(dirs)-1])
	}
	if number, ok := findEpisode(role, dirs, text); ok {
		return parseEpisode(out, dirs, text, number)
	}
	if role == domain.RoleSeries {
		out.Kind, out.Doubt = domain.FileEpisode, domain.DoubtEpisode
		if episodeDate.MatchString(text) {
			out.Doubt = domain.DoubtDate
		}
		var dir string
		out.Title, out.Year, dir = seriesDir(dirs)
		out.AboveYear = aboveYear(dir, out.Title, out.Year, out.Title)
		if season, ok := seasonOf(dirs); ok {
			out.Season = season
		}
		if out.Title == "" {
			out.Title, out.Year = Title(text)
			out.OwnYear = out.Year
		}
		return out
	}
	out = parseMovie(out, dirs, text)
	if out.Part == 0 {
		out.Part = inPart
	}
	return out
}

// sourceOf looks for the origin behind the title: "Web" can be part of one.
func sourceOf(name string) string {
	at := titleEnd(name)
	if at < 0 {
		return ""
	}
	for _, s := range sources {
		if s.pattern.MatchString(name[at:]) {
			return s.code
		}
	}
	return ""
}

// extra recognizes what only comes with a movie or a series.
func extra(dirs []string, stem string) domain.FileKind {
	for i, dir := range dirs {
		name := strings.ToLower(strings.Join(strings.FieldsFunc(dir, func(r rune) bool { return r == ' ' || r == '.' || r == '_' || r == '-' }), " "))
		if kind, ok := extraDirs[name]; ok {
			return kind
		}
		if i > 0 && bonusDirs[name] {
			return domain.FileExtra
		}
	}
	if m := extraSuffix.FindStringSubmatch(stem); m != nil {
		if strings.EqualFold(m[1], "sample") {
			return domain.FileSample
		}
		return domain.FileTrailer
	}
	if samplePre.MatchString(stem) {
		return domain.FileSample
	}
	// In the middle of a name it only means something after the title.
	if at := titleEnd(stem); at > 0 && samplePart.MatchString(stem[at:]) {
		return domain.FileSample
	}
	if bonusSuffix.MatchString(stem) {
		return domain.FileExtra
	}
	return ""
}

// Edition returns the codes of the cuts a name mentions after the title.
func Edition(name string) string {
	var codes []string
	add := func(text string) {
		for _, m := range edition.FindAllStringIndex(text, -1) {
			if (m[0] > 0 && isWord(text[:m[0]], false)) || (m[1] < len(text) && isWord(text[m[1]:], true)) {
				continue
			}
			codes = append(codes, editionCode(text[m[0]:m[1]]))
		}
	}
	if m := editionTag.FindStringSubmatch(name); m != nil {
		// Whoever writes the tag means a version of its own, whatever it is called.
		before := len(codes)
		add(m[1])
		if text := Key(m[1]); len(codes) == before && text != "" && text != "remastered" {
			codes = append(codes, text)
		}
	}
	// A cut named before anything else is the title of the movie.
	if at := firstWord(name); at < len(name) {
		add(name[at:])
	}
	slices.Sort(codes)
	return strings.Join(slices.Compact(codes), "+")
}

// firstWord returns the end of the first word.
func firstWord(s string) int {
	started := false
	for i, r := range s {
		word := unicode.IsLetter(r) || unicode.IsNumber(r)
		if started && !word {
			return i
		}
		started = started || word
	}
	return len(s)
}

// isWord reports whether the text continues a word at its start or end.
func isWord(s string, start bool) bool {
	r := []rune(s)
	c := r[len(r)-1]
	if start {
		c = r[0]
	}
	return unicode.IsLetter(c) || unicode.IsNumber(c)
}

func editionCode(text string) string {
	t := strings.ToLower(text)
	has := func(words ...string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(t, w) })
	}
	switch {
	case has("director"):
		return "directors"
	case has("extended", "langfassung"):
		return "extended"
	case has("theatrical", "kinofassung"):
		return "theatrical"
	case has("unrated"):
		return "unrated"
	case has("uncut", "ungek", "uncensored"):
		return "uncut"
	case has("final"):
		return "final"
	case has("ultimate"):
		return "ultimate"
	case has("special"):
		return "special"
	case has("imax"):
		return "imax"
	case has("matte"):
		return "openmatte"
	case has("3d", "sbs", "h-ou", "hou"):
		return "3d"
	case has("black"):
		return "black-white"
	default:
		return Key(t)
	}
}

type episodeNumber struct {
	season   int
	episodes []int
	start    int // of the marker in the name, -1 if it says nothing about the title
}

// findEpisode looks for the number of an episode. Forms that can mean something
// else only count in a folder for series or below a directory for a season.
func findEpisode(role domain.FolderRole, dirs []string, stem string) (episodeNumber, bool) {
	if m := episodeSE.FindStringSubmatchIndex(stem); m != nil {
		season, _ := strconv.Atoi(stem[m[2]:m[3]])
		return episodeNumber{season, span(stem[m[4]:m[5]], stem[m[6]:m[7]]), m[0]}, true
	}
	if m := episodeX.FindStringSubmatchIndex(stem); m != nil {
		season, _ := strconv.Atoi(stem[m[2]:m[3]])
		return episodeNumber{season, span(stem[m[4]:m[5]], stem[m[6]:m[7]]), m[0]}, true
	}
	if m := episodeWord.FindStringSubmatchIndex(stem); m != nil {
		season, _ := strconv.Atoi(stem[m[2]:m[3]])
		return episodeNumber{season, span(stem[m[4]:m[5]], ""), m[0]}, true
	}
	season, inSeason := seasonOf(dirs)
	if !inSeason && role != domain.RoleSeries {
		return episodeNumber{}, false
	}
	if episodeDate.MatchString(stem) {
		return episodeNumber{}, false
	}
	known := season
	if !inSeason {
		known = -1
	}
	if m := episodeOnly.FindStringSubmatchIndex(stem); m != nil {
		return episodeNumber{known, span(stem[m[2]:m[3]], stem[m[4]:m[5]]), m[0]}, true
	}
	if inSeason {
		if m := episodeLead.FindStringSubmatch(stem); m != nil {
			return episodeNumber{known, span(m[1], ""), -1}, true
		}
		if m := episodeTail.FindStringSubmatchIndex(stem); m != nil {
			return episodeNumber{known, span(stem[m[2]:m[3]], ""), m[0]}, true
		}
	}
	return episodeNumber{}, false
}

// span reads the numbers after the first episode. "E01-E03" and "E01-03" are
// ranges, "E01E02" is a list.
func span(first, rest string) []int {
	n, _ := strconv.Atoi(first)
	out := []int{n}
	last := n
	at := 0
	for _, m := range digits.FindAllStringIndex(rest, -1) {
		next, _ := strconv.Atoi(rest[m[0]:m[1]])
		between := rest[at:m[0]]
		at = m[1]
		if next <= last || next-last > 50 {
			continue
		}
		if strings.Contains(between, "-") {
			for i := last + 1; i < next; i++ {
				out = append(out, i)
			}
		}
		out = append(out, next)
		last = next
	}
	return out
}

// Season returns the season a directory is for.
func Season(dir string) (int, bool) { return seasonOf([]string{dir}) }

// seasonOf returns the season the directories name, the innermost first.
func seasonOf(dirs []string) (int, bool) {
	for _, dir := range slices.Backward(dirs) {
		if specialsDir[strings.ToLower(strings.TrimSpace(dir))] {
			return 0, true
		}
		for _, form := range []*regexp.Regexp{seasonDir, seasonTail} {
			if m := form.FindStringSubmatch(dir); m != nil {
				n, _ := strconv.Atoi(m[1])
				return n, true
			}
		}
	}
	return 0, false
}

// seriesDir returns the title of a series from the directories above the season.
func seriesDir(dirs []string) (title string, year int, dir string) {
	for _, dir := range slices.Backward(dirs) {
		if specialsDir[strings.ToLower(strings.TrimSpace(dir))] || seasonDir.MatchString(dir) {
			continue
		}
		dir = idTag.ReplaceAllString(dir, " ")
		if m := episodeSE.FindStringIndex(dir); m != nil {
			dir = dir[:m[0]]
		} else if m := seasonTail.FindStringIndex(dir); m != nil {
			dir = dir[:m[0]]
		}
		if title, year := Title(dir); title != "" {
			return title, year, dir
		}
	}
	return "", 0, ""
}

func parseEpisode(out domain.FileName, dirs []string, stem string, n episodeNumber) domain.FileName {
	out.Kind, out.Season, out.Episodes = domain.FileEpisode, n.season, n.episodes
	var dir string
	out.Title, out.Year, dir = seriesDir(dirs)
	title := ""
	if n.start > 0 {
		var year int
		title, year = Title(stem[:n.start])
		out.OwnYear = year
		switch {
		case title == "":
		case out.Title == "":
			out.Title, out.Year = title, year
		case !Same(title, out.Title) || (out.Year == 0 && year > 0):
			out.AltTitle, out.AltYear = title, year
		}
	}
	if dir != "" {
		above, year := Title(dir)
		out.AboveYear = aboveYear(dir, above, year, title)
	}
	if n.season < 0 {
		out.Doubt = domain.DoubtEpisode
	}
	if out.Title == "" {
		out.Doubt = domain.DoubtTitle
	}
	// Titles of episodes are called "Part 1" as well, so only clear forms count.
	if m := partDisc.FindStringSubmatch(stem); m != nil {
		out.Part = partNumber(m[1])
	} else if m := partDash.FindStringSubmatch(stem); m != nil {
		out.Part = partNumber(m[1])
	} else if m := partSoft.FindStringSubmatch(stem[max(n.start, 0):]); m != nil {
		out.MaybePart = partNumber(m[1])
	}
	return out
}

func partNumber(s string) int {
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	return int(strings.ToLower(s)[0]-'a') + 1
}

func parseMovie(out domain.FileName, dirs []string, stem string) domain.FileName {
	out.Kind = domain.FileMovie
	title, year := Title(stem)
	if m := partDisc.FindStringSubmatch(stem); m != nil {
		out.Part = partNumber(m[1])
		title, year = Title(partDisc.ReplaceAllString(stem, " "))
	} else if m := partWord.FindStringSubmatchIndex(stem); m != nil {
		number := partNumber(stem[m[2]:m[3]])
		if m[0] >= titleEnd(stem) && titleEnd(stem) > 0 {
			out.Part = number // behind the year or a technical word
		} else {
			// "Example Part 2" is a sequel or the second half of a movie.
			out.MaybePart = number
			out.AltTitle, out.AltYear = Title(stem[:m[0]])
		}
	}
	out.OwnYear = ownYear(stem, year)
	above, yearAbove := "", 0
	if len(dirs) > 0 {
		dir := idTag.ReplaceAllString(dirs[len(dirs)-1], " ")
		above, yearAbove = Title(partDisc.ReplaceAllString(dir, " "))
		out.AboveYear = aboveYear(dir, above, yearAbove, title)
	}
	// The directory of a movie is usually named with more care than the file.
	described := len(dirs) > 0 && (yearBrackets.MatchString(dirs[len(dirs)-1]) || title == "" || (year == 0 && yearAbove > 0))
	switch {
	case described && above != "":
		if title != "" && !Same(title, above) && out.AltTitle == "" {
			out.AltTitle, out.AltYear = title, year
		}
		out.Title, out.Year = above, cmp.Or(yearAbove, year)
	default:
		out.Title, out.Year = title, year
	}
	if out.Title == "" {
		out.Doubt = domain.DoubtTitle
	}
	return out
}

// titleEnd returns where the title ends for sure, or -1.
func titleEnd(s string) int {
	end := -1
	if m := yearBrackets.FindStringIndex(s); m != nil && m[0] > 0 {
		end = m[1]
	}
	if m := strong.FindStringIndex(s); m != nil && m[0] > 0 && (end < 0 || m[0] < end) {
		end = m[0]
	}
	if at, year := lastYear(s, end); year > 0 {
		return at + 4
	}
	return end
}

// lastYear finds the last year before limit that does not start the name.
func lastYear(s string, limit int) (at, year int) {
	if limit < 0 {
		limit = len(s)
	}
	for _, m := range slices.Backward(yearPlain.FindAllStringIndex(s[:limit], -1)) {
		if m[0] == 0 || isWord(s[:m[0]], false) || (m[1] < len(s) && isWord(s[m[1]:], true)) || strings.TrimLeft(s[:m[0]], " ._-([{") == "" {
			continue
		}
		found, _ := strconv.Atoi(s[m[0]:m[1]])
		if !possible(found) || (year > 0 && !restored.MatchString(s[m[1]:at])) {
			continue
		}
		at, year = m[0], found
	}
	return at, year
}

// Title reads title and year from a name. Everything from the year or the first
// technical word on is left out.
func Title(name string) (string, int) {
	name = groupLead.ReplaceAllString(name, "")
	name = editionTag.ReplaceAllString(name, " ")
	end, year := len(name), 0
	if m := yearBrackets.FindStringSubmatchIndex(name); m != nil && strings.TrimLeft(name[:m[0]], " ._-") != "" {
		end = m[0]
		year, _ = strconv.Atoi(name[m[2]:m[3]])
	} else {
		technical := -1
		if m := strong.FindStringIndex(name); m != nil {
			if strings.TrimLeft(name[:m[0]], " ._-") == "" {
				return "", 0
			}
			technical, end = m[0], m[0]
		}
		if at, found := lastYear(name, technical); found > 0 {
			end, year = at, found
		}
	}
	short := name[:end]
	technical := end < len(name)
	short = bracketed.ReplaceAllString(short, " ")
	if !strings.Contains(strings.TrimSpace(short), " ") {
		short = strings.ReplaceAll(short, ".", " ")
	}
	short = strings.ReplaceAll(short, "_", " ")
	short = strings.Trim(strings.Join(strings.Fields(short), " "), " -–.,([{")
	if technical && year == 0 {
		for {
			m := weak.FindStringIndex(short)
			if m == nil || m[0] == 0 {
				break
			}
			short = strings.TrimRight(short[:m[0]], " -")
		}
	}
	// "Example Director's Cut" is a version of "Example".
	for {
		all := edition.FindAllStringIndex(short, -1)
		if len(all) == 0 {
			break
		}
		last := all[len(all)-1]
		if last[1] != len(short) || last[0] == 0 || isWord(short[:last[0]], false) || strings.EqualFold(strings.TrimSpace(short[:last[0]]), "the") {
			break
		}
		short = strings.TrimRight(short[:last[0]], " -–([")
	}
	if generic.MatchString(short) {
		return "", 0
	}
	return short, year
}
