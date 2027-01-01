package naming

import (
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/text/unicode/norm"
)

var (
	// What stands behind the name of a video in the name of a file that belongs to it. Only
	// what is listed here counts: "Example 2.srt" belongs to another movie than "Example.mkv".
	companionWords = words(`de deu ger german deutsch en eng english englisch fr fra fre french es spa spanish it ita italian nl nld dut dutch pl pol polish pt por portuguese
		ru rus russian ja jpn japanese zh zho chi chinese ko kor korean tr tur turkish sv swe swedish da dan danish no nor norwegian fi fin finnish cs ces cze czech hu hun hungarian
		forced sdh cc hi default full foreign commentary`)
	pictureWords = words(`poster fanart banner thumb landscape logo clearlogo clearart disc backdrop cover keyart`)
	clipWords    = words(`trailer sample`)
	pictures     = words(`jpg jpeg png webp tbn`)
	artworkNames = words(`poster folder cover fanart backdrop banner thumb landscape logo clearlogo clearart disc discart keyart movie show`)
	infoNames    = words(`movie tvshow season`)
)

func words(list string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(list) {
		out[w] = true
	}
	return out
}

// Companion reports whether a file certainly belongs to a video next to it and to nothing else:
// a subtitle, an information file, a picture or a trailer with exactly its name, and behind that
// nothing but a language or what it is.
func Companion(file, video string) bool {
	if path.Dir(file) != path.Dir(video) || strings.HasPrefix(path.Base(file), ".") {
		return false
	}
	a, b := path.Base(file), path.Base(video)
	ext := Extension(a)
	picture := pictures[ext]
	film := Video(a)
	if !Subtitle(a) && ext != "nfo" && !picture && !film {
		return false
	}
	a, b = norm.NFC.String(strings.TrimSuffix(a, path.Ext(a))), norm.NFC.String(strings.TrimSuffix(b, path.Ext(b)))
	rest, ok := strings.CutPrefix(a, b)
	if !ok || b == "" {
		return false
	}
	if rest == "" {
		return !film // another version of it
	}
	if ext == "nfo" || !strings.ContainsRune(".-_", rune(rest[0])) {
		return false
	}
	known := companionWords
	if film {
		known = clipWords
	}
	if picture {
		known = pictureWords
	}
	parts := strings.FieldsFunc(strings.ToLower(rest), func(r rune) bool { return strings.ContainsRune(".-_", r) })
	return len(parts) > 0 && len(parts) <= 4 && !slices.ContainsFunc(parts, func(p string) bool { return !known[p] })
}

// Artwork reports whether a file describes the title of the directory it lies in, by a name that
// media servers use for nothing else. It says nothing about which title that is.
func Artwork(name string) bool {
	stem, ext := strings.ToLower(strings.TrimSuffix(name, path.Ext(name))), Extension(name)
	return (pictures[ext] && artworkNames[stem]) || (ext == "nfo" && infoNames[stem])
}

// bonusOnly are directories for what comes with a title and never for a title itself. Others, such
// as "Shorts" or "Other", can hold anything.
var bonusOnly = words(`sample samples trailer trailers extra extras featurette featurettes interviews bonus`)

// Bonus reports whether a video certainly comes with the title whose directory it is in: it lies
// directly in a directory that is only there for such files, and its own name is not that of an
// episode or of anything with a year. file is relative to the directory of the title.
func Bonus(file string) bool {
	dir, name, ok := strings.Cut(file, "/")
	if !ok || strings.Contains(name, "/") || !Video(name) {
		return false
	}
	dir = strings.ToLower(strings.Join(strings.FieldsFunc(dir, func(r rune) bool { return strings.ContainsRune(" ._-", r) }), " "))
	return (bonusOnly[dir] || dir == "behind the scenes" || dir == "deleted scenes" || dir == "making of" || dir == "bonus material") &&
		len(seasonsIn(name)) == 0 && !yearPlain.MatchString(name) && !tmdbTag.MatchString(name)
}

// Content reports whether a file can be a movie or an episode, also in a format that is not read,
// as a pointer to another place, in an image of a disc or packed: nobody can tell from outside
// what is lost with it.
func Content(name string) bool {
	ext := Extension(name)
	return videos[ext] || otherVideos[ext] || Archive(name)
}

var otherVideos = words(`3g2 3gp amv asf bdmv dav divx drc dv dvr-ms evo f4p f4v flv h264 h265 hevc ifo ivf m1v m2p m2v mk3d mod mpe mpls mpv mts mxf nsv ogm ogv pva qt rec rm rmvb strm svi swf tod tp trp vc1 vdr vob vro webm wtv xvid y4m yuv`)

// Shared reports whether the own name of a file speaks of another season than this one, alone or
// together with it. In doubt it does, which only keeps files.
func Shared(file string, season int) bool {
	for n := range seasonsIn(file) {
		if n != season {
			return true
		}
	}
	return false
}

// seasonsIn returns the seasons the own name of a file speaks of.
func seasonsIn(file string) map[int]bool {
	found := map[int]bool{}
	name := codec.ReplaceAllString(path.Base(file), " ")
	add := func(s string) {
		if n, err := strconv.Atoi(s); err == nil {
			found[n] = true
		}
	}
	for _, form := range everySeason {
		// What ends one mark can begin the next one, so each is looked for behind the last number.
		for rest := name; ; {
			m := form.FindStringSubmatchIndex(rest)
			if m == nil {
				break
			}
			first, end := rest[m[2]:m[3]], m[3]
			add(first)
			// "Seasons 1-2", but not "Season 1-05", where an episode follows.
			if len(m) > 4 && m[4] >= 0 && m[5]-m[4] == len(first) {
				add(rest[m[4]:m[5]])
				end = m[5]
			}
			rest = rest[end:]
		}
	}
	for n, form := range seasonWords {
		if form.MatchString(name) {
			add(n)
		}
	}
	if m := hundreds.FindStringSubmatch(name); m != nil && m[1] != m[2] {
		add(m[1])
		add(m[2])
	}
	return found
}

// What can stand between two numbers of seasons, and the second one.
const more = `(?:-|–|[\s._]*(?:\+|&|,|und|and|bis|to|et)[\s._]*)([0-9]{1,4})(?:[^0-9p]|$)`

var (
	codec = rx(`x26[456]`)

	seasonWords = map[string]*regexp.Regexp{"2": seasonWord(`two|zwei|zweite|second|ii`), "3": seasonWord(`three|drei|dritte|third|iii`), "4": seasonWord(`four|vier|vierte|fourth|iv`)}

	everySeason = []*regexp.Regexp{
		// The mark of a second episode can follow the first one without anything in between.
		rx(`(?:^|[^a-z]|[0-9]x)s([0-9]{1,4})(?:[^0-9a-z]|e|f|x?s[0-9]|x[0-9]|$)`),
		rx(`(?:^|[^a-z])s([0-9]{1,2})` + more),
		rx(`(?:^|[^0-9a-z])([0-9]{1,2})x[0-9]{2}(?:[^0-9]|$)`),
		rx(`(?:e|x|folge|episode)[\s._-]*[0-9]+[\s._+&-]+([0-9])\.[0-9]{2}(?:[^0-9.a-z]|\.[^0-9]|$)`),
		rx(`(?:staffeln?|seasons?|series|saisons?|stagion[ei]|temporadas?)[\s._-]*([0-9]{1,4})(?:` + more + `)?`),
		// "Seasons 1 - 2". "Staffel 1 - 05" has an episode.
		rx(`(?:staffeln?|seasons?)[\s._-]*([0-9])\s+[-–]\s+([0-9])(?:[^0-9]|$)`),
		rx(`(?:^|[^0-9a-z])([0-9]{1,2})(?:\.|st|nd|rd|th|te)[\s._-]*(?:staffel|season|series|saison)`),
	}
)

// 110-201 are the tenth episode of a season and the first of the next one.
var hundreds = rx(`(?:^|[^0-9])([1-9])[0-9]{2}(?:-|[\s._]*[+&][\s._]*)([1-9])[0-9]{2}(?:[^0-9p]|$)`)

func seasonWord(words string) *regexp.Regexp {
	return rx(`(?:^|[^\p{L}])(?:` + words + `)[\s._-]*(?:staffel|season)|(?:staffel|season)[\s._-]*(?:` + words + `)(?:[^\p{L}]|$)`)
}
