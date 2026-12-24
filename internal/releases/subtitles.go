package releases

import (
	"regexp"
	"slices"
	"strings"

	"github.com/daknoblo/MediaManager/internal/domain"
)

// How a word speaks of subtitles.
const (
	subsBefore = iota + 1 // "German.Subbed": the languages in front of it are only written
	subsAfter             // "SUB.ITA": the language behind it
	subsBeside            // "Eng.Subs": only the language next to it
)

var (
	// subtitled are words that name the language of the subtitles themselves. The voices are
	// the original ones, unless another word says something else.
	subtitled = map[string]string{
		"vostfr": "fr", "vostf": "fr", "subfrench": "fr", "stfr": "fr", "vosta": "en", "vosten": "en", "vose": "es", "vostes": "es", "subesp": "es", "subitulado": "es", "subtitulado": "es", "subtitulada": "es",
		"omu": "de", "omdu": "de", "omeu": "en", "esub": "en", "esubs": "en", "subita": "it", "sottotitolato": "it", "legendado": "pt", "legendada": "pt", "napisy": "pl",
	}
	subsWords = map[string]int{
		"subbed": subsBefore, "subtitled": subsBefore, "hardsub": subsBefore, "hardsubs": subsBefore, "hardsubbed": subsBefore, "hardcoded": subsBefore, "softsub": subsBefore, "softsubs": subsBefore, "softsubbed": subsBefore,
		"fansub": subsBefore, "fansubs": subsBefore, "untertitelt": subsBefore,
		"sub": subsAfter, "subs": subsBeside, "subtitle": subsBeside, "subtitles": subsBeside, "untertitel": subsBeside, "ut": subsBeside, "vost": subsAfter,
	}
	severalSubs = map[string]bool{"multisub": true, "multisubs": true, "msub": true, "msubs": true, "mehrfachuntertitel": true}
	// attachedSubs are languages written together with the word, as in "GerSub".
	attachedSubs = regexp.MustCompile(`(?i)^(.{2,10}?)(?:sub(?:s|bed|titles?|titled)?)$`)
	severalWords = map[string]bool{"multi": true, "ml": true}
	wordsOnly    = regexp.MustCompile(`[\pL\pN]+`)
	shortNames   = map[string]string{
		"de": "de", "dt": "de", "deutsche": "de", "deutschen": "de", "deutscher": "de", "german": "de", "en": "en", "englische": "en", "englischen": "en", "fr": "fr", "it": "it", "es": "es", "nl": "nl", "pl": "pl", "pt": "pt", "ru": "ru", "tr": "tr",
		"sv": "sv", "se": "sv", "da": "da", "dk": "da", "no": "no", "fi": "fi", "cz": "cs", "hu": "hu", "kr": "ko", "jp": "ja", "cn": "zh", "chs": "zh", "cht": "zh", "swe": "sv", "nordic": "",
	}
)

// spokenWord returns the language a single word stands for.
func spokenWord(word string) string {
	for _, l := range languages {
		if l.pattern.MatchString(word) {
			return l.code
		}
	}
	return ""
}

// written takes the words about subtitles out of the part of a name behind the title, so
// that a language that can only be read does not count as one that can be heard. It returns
// the rest, the languages of the subtitles and whether there are any at all.
func written(text string) (rest string, subs []string, any bool) {
	at := wordsOnly.FindAllStringIndex(text, -1)
	words := make([]string, len(at))
	for i, m := range at {
		words[i] = strings.ToLower(text[m[0]:m[1]])
	}
	gone := make([]bool, len(words))
	add := func(code string) {
		if any = true; code != "" && !slices.Contains(subs, code) {
			subs = append(subs, code)
		}
	}
	// A short name such as "de" or "it" only means a language next to the word itself.
	language := func(i int, short bool) (string, bool) {
		if i < 0 || i >= len(words) || gone[i] {
			return "", false
		}
		if code := spokenWord(words[i]); code != "" {
			return code, true
		}
		code, ok := shortNames[words[i]]
		return code, ok && short
	}
	take := func(i int, short bool) bool {
		code, ok := language(i, short)
		if ok {
			gone[i] = true
			add(code)
		}
		return ok
	}
	for i, w := range words {
		if gone[i] {
			continue
		}
		if code, ok := subtitled[w]; ok {
			gone[i] = true
			add(code)
			continue
		}
		if severalSubs[w] {
			gone[i] = true
			add("")
			continue
		}
		how := subsWords[w]
		if how == 0 {
			if m := attachedSubs.FindStringSubmatch(w); m != nil && m[1] != "no" {
				code, known := shortNames[m[1]]
				if code == "" {
					code = spokenWord(m[1])
				}
				if known || code != "" {
					gone[i] = true
					add(code)
				}
			}
			continue
		}
		gone[i] = true
		add("")
		if i > 0 && !gone[i-1] && severalWords[words[i-1]] {
			gone[i-1] = true // "MULTi.SUBS" says nothing about voices
			continue
		}
		switch how {
		case subsAfter:
			if n := i + 1; take(n, true) {
				for n++; take(n, false); n++ {
				}
			} else {
				take(i-1, true)
			}
		case subsBeside:
			if !take(i-1, true) {
				for n := i + 1; take(n, n == i+1); n++ {
				}
			}
		case subsBefore:
			n := i - 1
			for ; take(n, n == i-1); n-- {
			}
			if n < i-1 || take(i+1, true) {
				continue
			}
			// The words are apart. If there is only one language it is that of the subtitles,
			// unless the name promises a second one to hear.
			if only := alone(words, gone); only >= 0 && !dual.MatchString(webDL.ReplaceAllString(text, " ")) {
				take(only, false)
			}
		}
	}
	var b strings.Builder
	last := 0
	for i, m := range at {
		if gone[i] {
			b.WriteString(text[last:m[0]])
			b.WriteString(" ")
			last = m[1]
		}
	}
	b.WriteString(text[last:])
	return b.String(), subs, any
}

// alone returns the only word that is a language, or -1.
func alone(words []string, gone []bool) int {
	found := -1
	for i, w := range words {
		if gone[i] || spokenWord(w) == "" {
			continue
		}
		if found >= 0 {
			return -1
		}
		found = i
	}
	return found
}

func tracks(languages []string) []domain.Track {
	var out []domain.Track
	for _, l := range languages {
		out = append(out, domain.Track{Language: l})
	}
	return out
}
