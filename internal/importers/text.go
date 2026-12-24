package importers

import (
	"encoding/csv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

const maxLine = 4000 // bytes

// Decode turns the usual encodings into text without a byte order mark.
func Decode(data []byte) string {
	wide := func(data []byte, big bool) string {
		units := make([]uint16, 0, len(data)/2)
		for i := 0; i+1 < len(data); i += 2 {
			lo, hi := uint16(data[i]), uint16(data[i+1])
			if big {
				lo, hi = hi, lo
			}
			units = append(units, hi<<8|lo)
		}
		return string(utf16.Decode(units))
	}
	switch {
	case len(data) >= 3 && data[0] == 0xEF && data[1] == 0xBB && data[2] == 0xBF:
		data = data[3:]
	case len(data) >= 2 && data[0] == 0xFF && data[1] == 0xFE:
		return wide(data[2:], false)
	case len(data) >= 2 && data[0] == 0xFE && data[1] == 0xFF:
		return wide(data[2:], true)
	case len(data) >= 4 && data[1] == 0 && data[3] == 0:
		return wide(data, false)
	}
	// The end may be cut in the middle of a character.
	valid := data
	for i := 0; i < utf8.UTFMax-1 && len(valid) > 0 && !utf8.Valid(valid); i++ {
		valid = valid[:len(valid)-1]
	}
	if utf8.Valid(valid) {
		return string(valid)
	}
	var b strings.Builder
	for _, c := range data {
		if r := rune(c); c >= 0x80 && c <= 0x9F {
			b.WriteRune(windows1252[c-0x80])
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// windows1252 maps the characters that differ from Latin-1.
var windows1252 = [32]rune{'€', ' ', '‚', 'ƒ', '„', '…', '†', '‡', 'ˆ', '‰', 'Š', '‹', 'Œ', ' ', 'Ž', ' ',
	' ', '‘', '’', '“', '”', '•', '–', '—', '˜', '™', 'š', '›', 'œ', ' ', 'ž', 'Ÿ'}

// Lines divides a text, whatever its lines end with.
func Lines(text string) []string {
	return strings.Split(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text), "\n")
}

// Fields reads one line on its own, so that a broken quote cannot swallow the
// lines after it.
func Fields(line string, delimiter rune) []string {
	if len(line) > maxLine {
		return nil
	}
	read := func(line string) []string {
		r := csv.NewReader(strings.NewReader(line))
		r.Comma, r.LazyQuotes, r.TrimLeadingSpace, r.FieldsPerRecord = delimiter, true, true, -1
		out, err := r.Read()
		if err != nil {
			return nil
		}
		for i := range out {
			out[i] = clean(out[i])
		}
		return out
	}
	out := read(line)
	// Spreadsheets sometimes put quotes around the whole line.
	if len(out) == 1 && strings.HasPrefix(line, `"`) && strings.ContainsRune(out[0], delimiter) {
		out = read(out[0])
	}
	return out
}

// clean drops control characters and surrounding space.
func clean(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\uFEFF' || r == '\u200B' {
			return -1
		}
		if r == '\u00A0' {
			return ' '
		}
		return r
	}, s))
}
