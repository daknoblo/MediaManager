package finder

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/naming"
)

// MostQuery is how many characters somebody can look for.
const MostQuery = 200

// Query is what somebody looks for.
type Query struct {
	Text  string       // as typed, with single spaces
	Name  string       // without year, season and episode
	Year  int          // 0 if none is given
	Scope domain.Scope // of a series
	Part  bool         // a season or an episode is given

	whole string // the folded text, for names that end with a year
	words string // the folded name
}

var (
	// S02E05, S2 E5, S02, 2x05 and the words people use.
	partMarks = []*regexp.Regexp{
		regexp.MustCompile(`(?i)(?:^|\s)s([0-9]{1,3})\s*(?:e|ep)\s*([0-9]{1,4})(?:\s|$)`),
		regexp.MustCompile(`(?i)(?:^|\s)([0-9]{1,2})x([0-9]{1,3})(?:\s|$)`),
		regexp.MustCompile(`(?i)(?:^|\s)(?:staffel|season)\s*([0-9]{1,3})[\s,]*(?:folge|episode|ep\.?)\s*([0-9]{1,4})(?:\s|$)`),
		regexp.MustCompile(`(?i)(?:^|\s)(?:s|staffel\s*|season\s*)([0-9]{1,3})()(?:\s|$)`),
	}
	yearMark = regexp.MustCompile(`^(.+?)\s*[(\[]?\b((?:18|19|20)[0-9]{2})\b[)\]]?$`)
)

// Parse reads what somebody has typed.
func Parse(text string) Query {
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(text, " "))
	text = strings.Join(strings.Fields(text), " ")
	if utf8.RuneCountInString(text) > MostQuery {
		text = strings.TrimSpace(string([]rune(text)[:MostQuery]))
	}
	q := Query{Text: text, Name: text, whole: fold(text)}
	for _, mark := range partMarks {
		at := mark.FindStringSubmatchIndex(q.Name)
		if at == nil {
			continue
		}
		rest := strings.Join(strings.Fields(q.Name[:at[0]]+" "+q.Name[at[1]:]), " ")
		if rest == "" {
			break // that is the name of something
		}
		q.Scope.Season, _ = strconv.Atoi(q.Name[at[2]:at[3]])
		if at[4] < at[5] {
			q.Scope.Episode, _ = strconv.Atoi(q.Name[at[4]:at[5]])
		}
		q.Name, q.Part = rest, true
		break
	}
	if m := yearMark.FindStringSubmatch(q.Name); m != nil {
		q.Name = m[1]
		q.Year, _ = strconv.Atoi(m[2])
	}
	q.words = fold(q.Name)
	return q
}

var spelled = strings.NewReplacer("ae", "a", "oe", "o", "ue", "u")

// fold reduces a name to what people agree on when they type it: no accents, no signs, and
// umlauts written either way are the same.
func fold(name string) string { return spelled.Replace(naming.Key(name)) }

// How well a name fits, the best first.
const (
	fitsExactly = 100
	fitsBegin   = 80
	fitsWords   = 60
	fitsInside  = 40
	fitsNearly  = 20
)

// score says how well a title with these folded names fits, or 0.
func (q Query) score(names []string, year int, series bool) int {
	if q.Part && !series {
		return 0
	}
	best := 0
	for _, n := range names {
		if n == "" {
			continue
		}
		// "Blade 2049" can be a name as well as a name with a year.
		if q.Year > 0 && !q.Part {
			if v := fit(q.whole, n); v > fitsNearly {
				best = max(best, v+2)
			}
		}
		v := fit(q.words, n)
		if v == 0 {
			continue
		}
		if q.Year > 0 && year > 0 {
			switch q.Year - year {
			case 0:
				v += 3
			case 1, -1:
				v++ // countries disagree about the year
			default:
				continue
			}
		}
		best = max(best, v)
	}
	return best
}

func fit(words, name string) int {
	switch {
	case words == "":
		return 0
	case words == name:
		return fitsExactly
	case utf8.RuneCountInString(words) < 2:
		return 0
	case strings.HasPrefix(name, words):
		return fitsBegin
	}
	typed, has := strings.Fields(words), strings.Fields(name)
	if begins(typed, has) {
		return fitsWords
	}
	if utf8.RuneCountInString(words) >= 3 && strings.Contains(strings.ReplaceAll(name, " ", ""), strings.ReplaceAll(words, " ", "")) {
		return fitsInside
	}
	if nearly(typed, has) {
		return fitsNearly
	}
	return 0
}

// begins reports whether every typed word begins another word of the name.
func begins(typed, has []string) bool {
	rest := slices.Clone(has)
	for _, w := range typed {
		i := slices.IndexFunc(rest, func(n string) bool { return strings.HasPrefix(n, w) })
		if i < 0 {
			return false
		}
		rest = slices.Delete(rest, i, i+1)
	}
	return true
}

// nearly is begins with typing mistakes: one in a short word, two in a long one.
func nearly(typed, has []string) bool {
	rest, wrong := slices.Clone(has), 0
	for _, w := range typed {
		i, least := -1, 3
		for j, n := range rest {
			if d := away(w, n); d < least {
				i, least = j, d
			}
		}
		if i < 0 {
			return false
		}
		wrong += least
		rest = slices.Delete(rest, i, i+1)
	}
	return wrong <= 1+len(typed)
}

// away returns how many letters have to change for a word to begin another one, or 3 if that
// is too many.
func away(word, name string) int {
	a, b := []rune(word), []rune(name)
	allowed := 0
	switch n := len(a); {
	case n >= 8:
		allowed = 2
	case n >= 4:
		allowed = 1
	}
	if strings.HasPrefix(name, word) {
		return 0
	}
	if allowed == 0 || a[0] != b[0] && len(a) < 6 {
		return 3
	}
	// The distance to the best beginning of the name, letters that changed places count once.
	b = b[:min(len(b), len(a)+allowed)]
	before, last, row := make([]int, len(b)+1), make([]int, len(b)+1), make([]int, len(b)+1)
	for j := range last {
		last[j] = j
	}
	for i := 1; i <= len(a); i++ {
		row[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			row[j] = min(last[j]+1, row[j-1]+1, last[j-1]+cost)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				row[j] = min(row[j], before[j-2]+1)
			}
		}
		before, last, row = last, row, before
	}
	if d := slices.Min(last); d <= allowed {
		return d
	}
	return 3
}
