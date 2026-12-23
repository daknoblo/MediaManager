// Package identify compares titles that different sources spell differently.
package identify

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

var (
	folds = strings.NewReplacer("ä", "a", "á", "a", "à", "a", "â", "a", "ã", "a", "å", "a", "ā", "a", "æ", "ae", "ç", "c", "č", "c", "ć", "c",
		"é", "e", "è", "e", "ê", "e", "ë", "e", "ě", "e", "ę", "e", "í", "i", "ì", "i", "î", "i", "ï", "i", "ı", "i", "ł", "l", "ñ", "n", "ń", "n",
		"ö", "o", "ó", "o", "ò", "o", "ô", "o", "õ", "o", "ø", "o", "œ", "oe", "ř", "r", "ß", "ss", "š", "s", "ś", "s", "ş", "s",
		"ü", "u", "ú", "u", "ù", "u", "û", "u", "ů", "u", "ý", "y", "ž", "z", "ź", "z", "ż", "z", "'", "", "’", "", "`", "", "´", "")
	addition = regexp.MustCompile(`\s*\([^()]*\)\s*$`)
	// Numbers are written either way.
	roman = map[string]string{"ii": "2", "iii": "3", "iv": "4", "vi": "6", "vii": "7", "viii": "8", "ix": "9"}
	// Words that differ between spellings of the same title.
	ignored = map[string]bool{"and": true, "und": true}
)

// Normalize reduces a title to what has to agree between two sources:
// punctuation, case and accents do not matter.
func Normalize(s string) string {
	words := strings.FieldsFunc(folds.Replace(strings.ToLower(s)), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
	out := words[:0]
	for _, w := range words {
		if ignored[w] {
			continue
		}
		if n, ok := roman[w]; ok {
			w = n
		}
		out = append(out, w)
	}
	return strings.Join(out, " ")
}

// Identity is a normalized title that is never empty.
func Identity(s string) string {
	if n := Normalize(s); n != "" {
		return n
	}
	return strings.ToLower(strings.TrimSpace(s))
}

// Plain removes an addition such as "(U.S.)" or "(2019)".
func Plain(s string) string {
	if short := addition.ReplaceAllString(s, ""); short != "" {
		return short
	}
	return s
}

// Similarity compares two normalized titles: 1 is equal, 0 has nothing in common.
func Similarity(a, b string) float64 {
	if a == b {
		return 1
	}
	x, y := []rune(a), []rune(b)
	if len(x) == 0 || len(y) == 0 {
		return 0
	}
	if len(x) > 200 || len(y) > 200 {
		return 0
	}
	row := make([]int, len(y)+1)
	for j := range row {
		row[j] = j
	}
	for i := 1; i <= len(x); i++ {
		diagonal := row[0]
		row[0] = i
		for j := 1; j <= len(y); j++ {
			cost := diagonal
			if x[i-1] != y[j-1] {
				cost++
			}
			diagonal = row[j]
			row[j] = min(row[j]+1, row[j-1]+1, cost)
		}
	}
	return 1 - float64(row[len(y)])/float64(max(len(x), len(y)))
}

// Year returns the year in an addition such as "(2019)", or 0.
func Year(s string) int {
	n, _ := strconv.Atoi(strings.Trim(addition.FindString(s), " ()\t"))
	if n < 1870 || n > 2200 {
		return 0
	}
	return n
}
