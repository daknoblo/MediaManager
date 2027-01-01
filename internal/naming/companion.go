package naming

import (
	"path"
	"slices"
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
		Seasons(name) == 0 && !yearPlain.MatchString(name) && !tmdbTag.MatchString(name)
}

// Content reports whether a file can be a movie or an episode, also in an image of a disc or
// packed: nobody can tell from outside what is lost with it.
func Content(name string) bool { return videos[Extension(name)] || Archive(name) }

// Seasons returns how many different seasons the own name of a file speaks of. In doubt it is one
// more, which only keeps files.
func Seasons(file string) int {
	found := map[string]bool{}
	name := path.Base(file)
	for _, m := range everySeason.FindAllStringSubmatch(name, -1) {
		found["s"+strings.TrimLeft(m[1]+m[2]+m[3], "0")] = true
	}
	return len(found)
}

// The mark of a second episode can follow the first one without anything in between.
var everySeason = rx(`(?:(?:^|[^a-z])s([0-9]{1,4})[\s._-]*(?:e|ep|episode|folge)[\s._-]*[0-9]|(?:^|[^0-9a-z])([0-9]{1,2})x[0-9]{2}|(?:staffel|season|series|saison)[\s._-]*([0-9]{1,4}))`)
