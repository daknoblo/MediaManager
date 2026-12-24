// Package importers turns viewing histories of other services into records that
// do not depend on where they come from. Files are only read, never stored.
package importers

import (
	"errors"
	"slices"
	"time"
)

// Limits every importer keeps. They are far above a real history.
const (
	MaxBytes = 8 << 20
	MaxRows  = 100_000
	MaxTitle = 400 // characters
)

// Record is one line of a history.
type Record struct {
	Title string // as written in the file
	Date  string // ISO 8601
	// Series is set if the line certainly belongs to a series.
	Series  string
	Season  int    // 0 if unknown
	Part    string // name of the season if it has no number
	Episode string // title of the episode
	Number  int    // of the episode, 0 if unknown
	// The title itself, if the file names it by a number of TMDB. Then nothing has to be
	// recognized. Kind is one of media.MediaMovie and media.MediaSeries.
	Kind   string
	TMDBID int64
	Year   int
}

// Result is everything an importer read from a file.
type Result struct {
	Records  []Record
	Language string // of the titles, such as "de", empty if unknown
	Skipped  int    // lines that are no viewing, such as trailers
	Invalid  int    // lines that could not be read
}

// Options answer questions a file raises.
type Options struct {
	DayFirst *bool  // order of day and month where the file leaves it open
	Profile  string // whose lines to read if the file covers several people
	// Columns say what the columns of a table mean, and From where it comes from. With them,
	// no other format is tried. See importers/table.
	Columns map[string]int
	From    string
}

// Reasons a file cannot be read. None of them repeats its content.
var (
	ErrFormat   = errors.New("the file is not a known viewing history")
	ErrTooLarge = errors.New("the file is too large")
	ErrEmpty    = errors.New("the file contains no entries")
	// ErrDates asks whether the day or the month comes first.
	ErrDates = errors.New("the order of day and month is ambiguous")
)

// ProfilesError asks whose lines to read.
type ProfilesError struct{ Profiles []string }

func (e *ProfilesError) Error() string { return "the file covers several profiles" }

// Importer reads the history of one service.
type Importer interface {
	// Source identifies the service in stored data.
	Source() string
	// Detect reports whether the beginning of a file looks familiar.
	Detect(head []byte) bool
	Parse(data []byte, o Options) (Result, error)
}

// Find returns the importer for a file, or nil.
func Find(all []Importer, data []byte) Importer {
	head := data[:min(len(data), 4096)]
	i := slices.IndexFunc(all, func(i Importer) bool { return i.Detect(head) })
	if i < 0 {
		return nil
	}
	return all[i]
}

// ISO formats a day.
func ISO(t time.Time) string { return t.Format(time.DateOnly) }
