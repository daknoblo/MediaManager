package importers

import (
	"regexp"
	"strconv"
	"strings"
)

// Words for a season. After one of them, a line belongs to a series.
var seasonWords = map[string]string{
	"staffel": "de", "season": "en", "series": "en", "temporada": "es", "saison": "fr", "stagione": "it", "seizoen": "nl",
	"sezon": "pl", "säsong": "sv", "sæson": "da", "sesong": "nb", "kausi": "fi",
}

// Words that also appear in the names of movies, such as "Part 2".
var partWords = map[string]string{
	"teil": "de", "buch": "de", "kapitel": "de", "part": "en", "book": "en", "chapter": "en", "volume": "", "vol": "", "vol.": "",
	"parte": "es", "partie": "fr", "deel": "nl",
}

// Names of a season that is the only one.
var onlySeason = map[string]string{
	"miniserie": "de", "limited series": "en", "miniseries": "en", "mini-series": "en", "miniserie limitada": "es", "mini-série": "fr", "minissérie": "pt",
}

var episodeWords = map[string]string{
	"folge": "de", "episode": "en", "épisode": "fr", "episodio": "es", "episódio": "pt", "aflevering": "nl", "odcinek": "pl", "avsnitt": "sv", "afsnit": "da", "jakso": "fi",
	"ep.": "", "ep": "",
}

var numberWords = map[string]int{
	"eins": 1, "zwei": 2, "drei": 3, "vier": 4, "fünf": 5, "sechs": 6, "sieben": 7, "acht": 8, "neun": 9, "zehn": 10, "elf": 11, "zwölf": 12,
	"one": 1, "two": 2, "three": 3, "four": 4, "five": 5, "six": 6, "seven": 7, "eight": 8, "nine": 9, "ten": 10, "eleven": 11, "twelve": 12,
	"i": 1, "ii": 2, "iii": 3, "iv": 4, "v": 5, "vi": 6, "vii": 7, "viii": 8, "ix": 9, "x": 10,
}

var separator = regexp.MustCompile(`\s*[:：]\s+`)

func number(s string) int {
	s = strings.Trim(strings.ToLower(s), " .#")
	if n, err := strconv.Atoi(s); err == nil && n > 0 && n < 2000 {
		return n
	}
	return numberWords[s]
}

// marked reads "<word> <number>" with a word of the list.
func marked(segment string, words map[string]string) (n int, language string, ok bool) {
	word, rest, found := strings.Cut(strings.ToLower(segment), " ")
	if !found {
		return 0, "", false
	}
	language, ok = words[word]
	n = number(rest)
	return n, language, ok && n > 0
}

var trailingNumber = regexp.MustCompile(`(\d{1,2})$`)

// Split takes the titles of records apart, which have the form "Series: Season
// 1: Episode", and returns their language. A season marks a series
// for certain. Other names of a season are only recognized when several lines
// share them, because movies use them as well.
func Split(records []Record) string {
	votes := map[string]int{}
	type key struct{ series, part string }
	shared := map[key]map[string]bool{}
	parts := make([][]string, len(records))
	for i, r := range records {
		parts[i] = separator.Split(r.Title, -1)
		if p := parts[i]; len(p) >= 3 {
			k := key{strings.ToLower(p[0]), strings.ToLower(p[1])}
			if shared[k] == nil {
				shared[k] = map[string]bool{}
			}
			shared[k][strings.ToLower(strings.Join(p[2:], ": "))] = true
		}
	}
	for i := range records {
		r, p := &records[i], parts[i]
		for n := 1; n < len(p)-1; n++ {
			if season, language, ok := marked(p[n], seasonWords); ok {
				r.Series, r.Season = strings.Join(p[:n], ": "), season
				r.Episode = strings.Join(p[n+1:], ": ")
				votes[language]++
				break
			}
			if language, ok := onlySeason[strings.ToLower(p[n])]; ok {
				r.Series, r.Season = strings.Join(p[:n], ": "), 1
				r.Episode = strings.Join(p[n+1:], ": ")
				votes[language]++
				break
			}
		}
		if r.Series == "" && len(p) >= 3 && len(shared[key{strings.ToLower(p[0]), strings.ToLower(p[1])}]) > 1 {
			r.Series, r.Part, r.Episode = p[0], p[1], strings.Join(p[2:], ": ")
			var language string
			if r.Season, language, _ = marked(p[1], partWords); r.Season == 0 {
				if m := trailingNumber.FindString(p[1]); m != "" {
					r.Season = number(m)
				}
			}
			votes[language]++
		}
		if r.Series != "" {
			var language string
			r.Number, r.Episode, language = EpisodeNumber(r.Episode)
			votes[language]++
		}
	}
	best := ""
	for language, n := range votes {
		if language != "" && (best == "" || n > votes[best] || (n == votes[best] && language < best)) {
			best = language
		}
	}
	return best
}

// EpisodeNumber reads names such as "Folge 3" and "Chapter 3: The End".
func EpisodeNumber(name string) (n int, title, language string) {
	first, rest, _ := strings.Cut(name, ": ")
	for _, words := range []map[string]string{episodeWords, partWords} {
		if n, language, ok := marked(first, words); ok {
			if rest == "" {
				rest = name
			}
			return n, rest, language
		}
	}
	return 0, name, ""
}

// Prefixes offers the ways to read a title as a series and one of its episodes,
// longest name first. The season is known if the name of the part says so.
func Prefixes(title string) []Record {
	p := separator.Split(title, -1)
	var out []Record
	for n := len(p) - 1; n >= 1; n-- {
		r := Record{Title: title, Series: strings.Join(p[:n], ": ")}
		rest := p[n:]
		if season, _, ok := marked(rest[0], partWords); ok && len(rest) > 1 {
			r.Season, r.Part, rest = season, rest[0], rest[1:]
		} else if m := trailingNumber.FindString(rest[0]); m != "" && len(rest) > 1 && strings.HasPrefix(strings.ToLower(rest[0]), strings.ToLower(p[n-1])+" ") {
			// The part repeats the name: "Series: Series 3: Episode".
			r.Season, r.Part, rest = number(m), rest[0], rest[1:]
		}
		r.Number, r.Episode, _ = EpisodeNumber(strings.Join(rest, ": "))
		out = append(out, r)
	}
	return out
}
