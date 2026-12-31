package naming

import (
	"cmp"
	"strings"
)

// Compare orders names the way people do: "Part 2" comes before "Part 10".
func Compare(a, b string) int {
	digit := func(c byte) bool { return c >= '0' && c <= '9' }
	number := func(s string) (string, string) {
		end := 0
		for end < len(s) && digit(s[end]) {
			end++
		}
		return strings.TrimLeft(s[:end], "0"), s[end:]
	}
	x, y := strings.ToLower(compose.Replace(a)), strings.ToLower(compose.Replace(b))
	for x != "" && y != "" {
		if digit(x[0]) && digit(y[0]) {
			var m, n string
			m, x = number(x)
			n, y = number(y)
			if c := cmp.Or(cmp.Compare(len(m), len(n)), strings.Compare(m, n)); c != 0 {
				return c
			}
			continue
		}
		if x[0] != y[0] {
			return cmp.Compare(x[0], y[0])
		}
		x, y = x[1:], y[1:]
	}
	return cmp.Or(cmp.Compare(len(x), len(y)), strings.Compare(a, b))
}
