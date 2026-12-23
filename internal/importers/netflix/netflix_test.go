package netflix

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/daknoblo/MediaManager/internal/importers"
)

// All titles in these tests are invented.
var importer = Importer{Now: func() time.Time { return time.Date(2024, 6, 30, 12, 0, 0, 0, time.UTC) }}

func dates(r importers.Result) []string {
	var out []string
	for _, rec := range r.Records {
		out = append(out, rec.Date)
	}
	return out
}

func parse(t *testing.T, text string, o importers.Options) importers.Result {
	t.Helper()
	if !importer.Detect([]byte(text)[:min(len(text), 4096)]) {
		t.Fatalf("not recognized: %q", text)
	}
	r, err := importer.Parse([]byte(text), o)
	if err != nil {
		t.Fatalf("%q: %v", text, err)
	}
	return r
}

func TestFilesInManyShapesGiveTheSameRecords(t *testing.T) {
	want := []importers.Record{
		{Title: "Der Möwenturm: Staffel 2: Ebbe", Date: "2024-01-31", Series: "Der Möwenturm", Season: 2, Episode: "Ebbe"},
		{Title: "Zug, der nie hält", Date: "2023-12-05"},
	}
	plain := "Title,Date\n\"Der Möwenturm: Staffel 2: Ebbe\",\"31.01.24\"\n\"Zug, der nie hält\",\"05.12.23\"\n"
	utf16le := func(s string) string {
		b := []byte{0xFF, 0xFE}
		for _, u := range utf16.Encode([]rune(s)) {
			b = append(b, byte(u), byte(u>>8))
		}
		return string(b)
	}
	latin := strings.NewReplacer("ö", "\xf6", "ä", "\xe4").Replace(plain)
	for name, text := range map[string]string{
		"plain":            plain,
		"byte order mark":  "\uFEFF" + plain,
		"UTF-16":           utf16le(plain),
		"Windows encoding": latin,
		"Windows lines":    strings.ReplaceAll(plain, "\n", "\r\n"),
		"old Mac lines":    strings.ReplaceAll(plain, "\n", "\r"),
		"semicolons":       "Titel;Datum\nDer Möwenturm: Staffel 2: Ebbe;31.01.2024\nZug, der nie hält;5.12.2023\n",
		"tabs":             "Title\tDate\nDer Möwenturm: Staffel 2: Ebbe\t2024-01-31\nZug, der nie hält\t2023-12-05\n",
		"separator line":   "sep=;\nTitle;Date\nDer Möwenturm: Staffel 2: Ebbe;31/01/24\nZug, der nie hält;05/12/23\n",
		"US dates":         "Title,Date\n\"Der Möwenturm: Staffel 2: Ebbe\",\"1/31/24\"\n\"Zug, der nie hält\",\"12/5/23\"\n",
		"British dates":    "Title,Date\n\"Der Möwenturm: Staffel 2: Ebbe\",\"31/01/2024\"\n\"Zug, der nie hält\",\"05/12/2023\"\n",
		"date first":       "Date,Title\n31.01.24,\"Der Möwenturm: Staffel 2: Ebbe\"\n05.12.23,\"Zug, der nie hält\"\n",
		"missing quotes":   "Title,Date\nDer Möwenturm: Staffel 2: Ebbe,31.01.24\nZug, der nie hält,05.12.23\n",
		"quoted lines":     "Title,Date\n\"Der Möwenturm: Staffel 2: Ebbe,\"\"31.01.24\"\"\"\n\"Zug, der nie hält\",\"05.12.23\"\n",
		"no header":        "\"Der Möwenturm: Staffel 2: Ebbe\",\"31.01.24\"\n\"Zug, der nie hält\",\"05.12.23\"\n",
		"unknown header":   "Názov,Dátum\n\"Der Möwenturm: Staffel 2: Ebbe\",\"31.01.24\"\n\"Zug, der nie hält\",\"05.12.23\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			if r := parse(t, text, importers.Options{}); !reflect.DeepEqual(r.Records, want) || r.Invalid != 0 || r.Language != "de" {
				t.Errorf("%+v", r)
			}
		})
	}
}

func TestBrokenLinesDoNotAffectOthers(t *testing.T) {
	r := parse(t, "Title,Date\n\"Never closed,\"1/31/24\"\n\"Say \"\"hello\"\" twice\",\"1/30/24\"\n\"A \"loud\" title\",\"1/29/24\"\n"+
		"no date at all,\n"+strings.Repeat("x", 5000)+",1/28/24\n\"\",\"1/27/24\"\nLast\x00 one,1/26/24\nImpossible,2/31/24\n", importers.Options{})
	var titles []string
	for _, rec := range r.Records {
		titles = append(titles, rec.Title)
	}
	for _, want := range []string{`Say "hello" twice`, `A "loud" title`, "Last one"} {
		if !slices.Contains(titles, want) {
			t.Errorf("%q is missing in %q", want, titles)
		}
	}
	if r.Invalid < 4 {
		t.Errorf("%d lines reported as unreadable", r.Invalid)
	}
}

func TestTrailersAreLeftOut(t *testing.T) {
	r, err := (Importer{}).Parse([]byte("Title,Date\n"+
		"\"Der Möwenturm: Staffel 2 (Trailer)\",\"03.12.2024\"\n\"Der Möwenturm: Offizieller Trailer 2\",\"03.12.2024\"\n\"Copper Lake: Teaser\",\"03.12.2024\"\n"+
		"\"Trailer Park Sommer\",\"03.12.2024\"\n\"Der Trailer\",\"03.12.2024\"\n\"Copper Lake: Staffel 1: Der Trailer brennt\",\"03.12.2024\"\n"), importers.Options{})
	if err != nil || r.Skipped != 3 || len(r.Records) != 3 {
		t.Fatalf("%d left out, %d records, %v", r.Skipped, len(r.Records), err)
	}
}

func TestDayAndMonthAreToldApart(t *testing.T) {
	file := func(days ...string) string {
		text := "Title,Date\n"
		for i, d := range days {
			text += fmt.Sprintf("Invented %d,%s\n", i, d)
		}
		return text
	}
	// No day is larger than twelve, but only one reading is in order.
	if got := dates(parse(t, file("5/6/24", "4/6/24", "12/5/24", "11/5/24", "2/5/24"), importers.Options{})); got[0] != "2024-06-05" || got[4] != "2024-05-02" {
		t.Errorf("day first: %v", got)
	}
	if got := dates(parse(t, file("5/6/24", "5/2/24", "4/11/24", "4/9/24", "3/12/24"), importers.Options{})); got[0] != "2024-05-06" || got[4] != "2024-03-12" {
		t.Errorf("month first: %v", got)
	}
	// Entries from the future rule a reading out.
	if got := dates(parse(t, file("1/12/24"), importers.Options{})); got[0] != "2024-01-12" {
		t.Errorf("future: %v", got)
	}
	open := file("3/2/24")
	if _, err := importer.Parse([]byte(open), importers.Options{}); !errors.Is(err, importers.ErrDates) {
		t.Fatalf("an open question must be asked: %v", err)
	}
	yes, no := true, false
	if got := dates(parse(t, open, importers.Options{DayFirst: &yes})); got[0] != "2024-02-03" {
		t.Errorf("answered: %v", got)
	}
	if got := dates(parse(t, open, importers.Options{DayFirst: &no})); got[0] != "2024-03-02" {
		t.Errorf("answered: %v", got)
	}
	// What the file proves wins over a wrong answer.
	if got := dates(parse(t, file("1/31/24", "1/3/24"), importers.Options{DayFirst: &yes})); got[1] != "2024-01-03" {
		t.Errorf("wrong answer: %v", got)
	}
}

func TestSeriesAndMoviesAreToldApart(t *testing.T) {
	r := parse(t, `Title,Date
"Copper Lake: Season 3: The Ferry","1/31/24"
"Copper Lake: Season 3: Chapter 4: Low Water","1/30/24"
"Das Pendel: Miniserie: Folge 2","1/29/24"
"Night Archive: Night Archive 4: Chapter One: Dust","1/28/24"
"Night Archive: Night Archive 4: Chapter Two: Ash","1/27/24"
"Harbor Heist: Part 2: Episode 5","1/26/24"
"Harbor Heist: Part 2: Episode 6","1/25/24"
"Star Orchard: Part 2","1/24/24"
"Star Orchard: Part 1: The Seed","1/23/24"
"Mission: Orchid – The Fall","1/22/24"
"Quiet","1/21/24"
`, importers.Options{})
	want := []importers.Record{
		{Series: "Copper Lake", Season: 3, Episode: "The Ferry"},
		{Series: "Copper Lake", Season: 3, Episode: "Low Water", Number: 4},
		{Series: "Das Pendel", Season: 1, Episode: "Folge 2", Number: 2},
		{Series: "Night Archive", Season: 4, Part: "Night Archive 4", Episode: "Dust", Number: 1},
		{Series: "Night Archive", Season: 4, Part: "Night Archive 4", Episode: "Ash", Number: 2},
		{Series: "Harbor Heist", Season: 2, Part: "Part 2", Episode: "Episode 5", Number: 5},
		{Series: "Harbor Heist", Season: 2, Part: "Part 2", Episode: "Episode 6", Number: 6},
		{}, {}, {}, {}, // may be movies
	}
	for i, w := range want {
		got := r.Records[i]
		got.Title, got.Date = "", ""
		if got != w {
			t.Errorf("%s:\n got %+v\nwant %+v", r.Records[i].Title, got, w)
		}
	}
	if r.Language != "en" {
		t.Errorf("language %q", r.Language)
	}
	p := importers.Prefixes("Harbor Heist: Part 2: Episode 5: Smoke")
	if len(p) != 3 || p[2].Series != "Harbor Heist" || p[2].Season != 2 || p[2].Number != 5 || p[2].Episode != "Smoke" {
		t.Errorf("%+v", p)
	}
}

func TestDataCopyIsReadPerProfile(t *testing.T) {
	text := `Profile Name,Start Time,Duration,Attributes,Title,Supplemental Video Type,Device Type,Bookmark,Latest Bookmark,Country
Ada,2024-01-31 20:15:00,00:41:10,,Copper Lake: Season 3: The Ferry,,TV,00:41:10,00:41:10,DE (Germany)
Ada,2024-01-31 22:15:00,00:21:10,,Copper Lake: Season 3: The Ferry,,TV,00:41:10,00:41:10,DE (Germany)
Ada,2024-01-30 20:15:00,00:01:10,Autoplayed: user action: None; ,Quiet,TRAILER,TV,00:01:10,00:01:10,DE (Germany)
Ada,2024-01-29 20:15:00,00:00:40,,Clicked by mistake,,TV,00:00:40,00:00:40,DE (Germany)
Ben,2024-01-28 20:15:00,01:41:10,,Quiet,,TV,01:41:10,01:41:10,DE (Germany)
`
	var several *importers.ProfilesError
	if _, err := importer.Parse([]byte(text), importers.Options{}); !errors.As(err, &several) || !slices.Equal(several.Profiles, []string{"Ada", "Ben"}) {
		t.Fatalf("%v", err)
	}
	if _, err := importer.Parse([]byte(text), importers.Options{Profile: "Cleo"}); !errors.As(err, &several) {
		t.Fatalf("an unknown profile must not import everything: %v", err)
	}
	r := parse(t, text, importers.Options{Profile: "Ada"})
	if len(r.Records) != 1 || r.Records[0].Date != "2024-01-31" || r.Skipped != 3 {
		t.Fatalf("%+v", r)
	}
}

func TestForeignAndHugeFilesAreRefused(t *testing.T) {
	for _, text := range []string{"", "\n\n", "<html><body>Sign in</body></html>", "PK\x03\x04zip", "name,email\nx,y\n", "{\"a\":1}"} {
		if importer.Detect([]byte(text)) {
			t.Errorf("recognized %q", text)
		}
		if _, err := importer.Parse([]byte(text), importers.Options{}); !errors.Is(err, importers.ErrFormat) {
			t.Errorf("%q: %v", text, err)
		}
	}
	if _, err := importer.Parse([]byte("Title,Date\n"), importers.Options{}); !errors.Is(err, importers.ErrEmpty) {
		t.Errorf("only a header: %v", err)
	}
	var many strings.Builder
	many.WriteString("Title,Date\n")
	for range importers.MaxRows + 1 {
		many.WriteString("Quiet,1/31/24\n")
	}
	if _, err := importer.Parse([]byte(many.String()), importers.Options{}); !errors.Is(err, importers.ErrTooLarge) {
		t.Errorf("too many rows: %v", err)
	}
	if _, err := importer.Parse(make([]byte, importers.MaxBytes+1), importers.Options{}); !errors.Is(err, importers.ErrTooLarge) {
		t.Errorf("too many bytes: %v", err)
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte("Title,Date\n\"A: Season 1: B\",\"1/2/24\"\n"))
	f.Add([]byte("sep=;\nTitel;Datum\nA;1.2.24\n"))
	f.Add([]byte{0xFF, 0xFE, 'T', 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		r, err := importer.Parse(data, importers.Options{})
		if err != nil {
			return
		}
		for _, rec := range r.Records {
			if _, err := time.Parse(time.DateOnly, rec.Date); err != nil || rec.Title == "" {
				t.Fatalf("%+v", rec)
			}
		}
	})
}
