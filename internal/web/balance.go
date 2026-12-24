package web

import (
	"slices"

	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/i18n"
)

// signedSize is a size that can be less than nothing.
func signedSize(t *i18n.Translator, bytes int64) string {
	if bytes < 0 {
		return "−" + sizeText(t, -bytes)
	}
	return sizeText(t, bytes)
}

type shownMonth struct {
	fileops.MonthBalance
	share int // percent of the best month
}

const monthsShown = 24

// shownMonths returns the last months, the newest first.
func shownMonths(b fileops.Balance) []shownMonth {
	most := int64(1)
	for _, m := range b.Months {
		most = max(most, m.Bytes)
	}
	var out []shownMonth
	for _, m := range slices.Backward(b.Months) {
		if len(out) < monthsShown {
			out = append(out, shownMonth{m, int(max(0, m.Bytes) * 100 / most)})
		}
	}
	return out
}
