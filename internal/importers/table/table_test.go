package table

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/importers"
	"github.com/daknoblo/MediaManager/internal/media"
)

var now = time.Date(2025, 6, 30, 12, 0, 0, 0, time.UTC)

// All titles in these tests are invented.
func TestTablesInManyShapes(t *testing.T) {
	const day = "2025-01-31"
	movie := importers.Record{Title: "Glasshouse", Date: day}
	episode := importers.Record{Title: "Neon Harbour: S02E03: Low Tide", Date: day, Series: "Neon Harbour", Season: 2, Number: 3, Episode: "Low Tide"}
	for name, c := range map[string]struct {
		text    string
		columns Mapping
		want    []importers.Record
	}{
		"series in the title column": {"Date Watched,Type,Title,Episode Title,Season,Episode\n2025-01-31T20:15:00Z,Movie,Glasshouse,,,\n2025-01-31T21:00:00Z,Series,Neon Harbour,Low Tide,Season 2,3\n",
			Mapping{Title: 2, Date: 0, Episode: 3, Season: 4, Number: 5}, []importers.Record{movie, episode}},
		"a column for the series": {"Serie;Titel;Datum;Staffel;Folge\n;Glasshouse;31.01.2025;;\nNeon Harbour;Low Tide;31.01.2025;2;3\n",
			Mapping{Title: 1, Date: 2, Series: 0, Season: 3, Number: 4}, []importers.Record{movie, episode}},
		"both numbers in one column": {"name\tno\twhen\nNeon Harbour\tS02E03: Low Tide\tJan 31, 2025\n", Mapping{Title: 0, Number: 1, Date: 2},
			[]importers.Record{{Title: "Neon Harbour: S02E03", Date: day, Series: "Neon Harbour", Season: 2, Number: 3}}},
		"dates with words": {"t|d\nGlasshouse|31. Januar 2025\n", Mapping{Title: 0, Date: 1}, []importers.Record{movie}},
		"seconds":          {"t,d\nGlasshouse,1738324800\nGlasshouse,1738324800000\n", Mapping{Title: 0, Date: 1}, []importers.Record{movie, movie}},
		"all in the title": {"t,x\nNeon Harbour: Staffel 2: Ebbe,1\n", Mapping{Title: 0},
			[]importers.Record{{Title: "Neon Harbour: Staffel 2: Ebbe", Series: "Neon Harbour", Season: 2, Episode: "Ebbe"}}},
		"no date":                {"t,d\nGlasshouse,\n", Mapping{Title: 0, Date: 1}, []importers.Record{{Title: "Glasshouse"}}},
		"the export of this one": {"Date,Type,Title,Season,Episode,Source,TMDB\n2025-01-31,movie,'=Glasshouse,,,trakt,movie/7\n2025-01-31,series,Neon Harbour,2,3,trakt,series/42\n", Mapping{Title: 2, Date: 0, Season: 3, Number: 4, TMDB: 6},
			[]importers.Record{{Title: "=Glasshouse", Date: day, Kind: media.MediaMovie, TMDBID: 7}, {Title: "Neon Harbour: S02E03", Date: day, Series: "Neon Harbour", Season: 2, Number: 3, Kind: media.MediaSeries, TMDBID: 42}}},
	} {
		t.Run(name, func(t *testing.T) {
			r, err := Parse([]byte(c.text), c.columns, importers.Options{}, now)
			if err != nil || !reflect.DeepEqual(r.Records, c.want) || r.Invalid != 0 {
				t.Errorf("%+v, %v", r, err)
			}
		})
	}
}

func TestQuestionsAboutATable(t *testing.T) {
	ask := Ask([]byte("sep=;\nDate_Watched;Show Title;Episode Title;Season Number;Film;x\n" + strings.Repeat("1;2;3;4;5\n", 5)))
	if ask == nil || len(ask.Columns) != 6 || len(ask.Rows) != mostSample || ask.Rows[0][5] != "" ||
		!reflect.DeepEqual(ask.Guess, map[string]int{Date: 0, Series: 1, Episode: 2, Season: 3, Title: 4}) {
		t.Errorf("%+v", ask)
	}
	for _, text := range []string{"", "one line", "<html>\n<body>", `{"a":1}` + "\n1", `[{"a":1},` + "\n1", strings.Repeat("a,", 100) + "\n1"} {
		if Ask([]byte(text)) != nil {
			t.Errorf("taken for a table: %.20q", text)
		}
	}
	var again *ColumnsError
	if _, err := Parse([]byte("a,b\n1,2"), Mapping{Date: 1}, importers.Options{}, now); !errors.As(err, &again) {
		t.Errorf("without a title: %v", err)
	}
	if _, err := Parse([]byte("a,b\n1,2"), Mapping{Title: 2}, importers.Options{}, now); !errors.Is(err, importers.ErrFormat) {
		t.Errorf("a column that is not there: %v", err)
	}
	if _, err := Parse([]byte("a,b\nGlasshouse,3/2/25"), Mapping{Title: 0, Date: 1}, importers.Options{}, now); !errors.Is(err, importers.ErrDates) {
		t.Errorf("day or month: %v", err)
	}
	if r, err := Parse([]byte("a,b\nGlasshouse,yesterday\nReihe,31.01.2025\n"), Mapping{Title: 0, Date: 1}, importers.Options{}, now); err != nil || r.Invalid != 1 || len(r.Records) != 1 {
		t.Errorf("%+v, %v", r, err)
	}
}
