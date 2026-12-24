package trakt

import (
	"archive/zip"
	"bytes"
	"errors"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/importers"
	"github.com/daknoblo/MediaManager/internal/media"
)

// All titles in these tests are invented.
const (
	first = `[{"id":11,"watched_at":"2025-03-02T19:30:00.000Z","action":"scrobble","type":"episode",
  "episode":{"season":2,"number":3,"title":"Low Tide","ids":{"trakt":1,"tvdb":2,"imdb":null,"tmdb":3}},
  "show":{"title":"Neon Harbour","year":2015,"ids":{"trakt":4,"slug":"neon-harbour","tvdb":5,"imdb":"tt0000005","tmdb":42}}},
 {"id":12,"watched_at":"2025-03-01T20:00:00.000Z","action":"watch","type":"movie",
  "movie":{"title":"Glasshouse","year":2015,"ids":{"trakt":6,"slug":"glasshouse-2015","imdb":"tt0000006","tmdb":7}}}]`
	second = `[{"id":13,"watched_at":"2025-02-01T20:00:00.000Z","action":"checkin","type":"movie","movie":{"title":"Without a Number","year":0,"ids":{"trakt":8,"tmdb":null}}},
 {"id":14,"watched_at":"2025-02-01T20:00:00.000Z","action":"watch","type":"season","season":{"number":1},"show":{"title":"Neon Harbour","ids":{"tmdb":42}}},
 {"id":15,"watched_at":null,"action":"watch","type":"movie","movie":{"title":"No Date","ids":{"tmdb":9}}},
 {"id":16,"watched_at":"2025-02-01T20:00:00.000Z","action":"watch","type":"episode","show":{"title":"No Episode","ids":{"tmdb":9}}}, 7]`
)

func archive(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	for name, content := range files {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestTheExportIsRead(t *testing.T) {
	local := func(s string) string {
		at, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return at.Local().Format(time.DateOnly)
	}
	want := []importers.Record{
		{Title: "Neon Harbour: S02E03: Low Tide", Date: local("2025-03-02T19:30:00Z"), Series: "Neon Harbour", Season: 2, Number: 3, Episode: "Low Tide", Kind: media.MediaSeries, TMDBID: 42, Year: 2015},
		{Title: "Glasshouse", Date: local("2025-03-01T20:00:00Z"), Kind: media.MediaMovie, TMDBID: 7, Year: 2015},
	}
	whole := archive(t, map[string]string{"watched-history-1.json": first, "watched-history-2.json": second, "ratings-movies.json": `{"not":"read"}`, "user-settings.json": `[]`})
	for name, data := range map[string][]byte{"one file": []byte(first), "one file with a mark": []byte("\uFEFF" + first), "archive": whole} {
		t.Run(name, func(t *testing.T) {
			if !(Importer{}).Detect(data[:min(len(data), 4096)]) {
				t.Fatal("not recognized")
			}
			r, err := (Importer{}).Parse(data, importers.Options{})
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range want {
				found := false
				for _, got := range r.Records {
					found = found || reflect.DeepEqual(got, w)
				}
				if !found {
					t.Errorf("%+v is missing in %+v", w, r.Records)
				}
			}
			if name == "archive" && (len(r.Records) != 3 || r.Skipped != 1 || r.Invalid != 3) {
				t.Errorf("%+v", r)
			}
		})
	}
}

func TestWhatIsNoExportIsRefused(t *testing.T) {
	big := "[" + strings.Repeat(" ", maxUnpacked) + "]"
	for name, c := range map[string]struct {
		data []byte
		want error
	}{
		"no archive":        {[]byte("PK\x03\x04 something else"), importers.ErrFormat},
		"another archive":   {archive(t, map[string]string{"holiday.jpg": "x"}), importers.ErrFormat},
		"no list":           {archive(t, map[string]string{"watched-history.json": `{"a":1}`}), importers.ErrFormat},
		"nothing watched":   {archive(t, map[string]string{"watched-history.json": `[]`}), importers.ErrEmpty},
		"unpacks to a lot":  {archive(t, map[string]string{"watched-history-1.json": big, "watched-history-2.json": big}), importers.ErrTooLarge},
		"strange file name": {archive(t, map[string]string{"../../watched-history.json.exe": first}), importers.ErrFormat},
	} {
		if _, err := (Importer{}).Parse(c.data, importers.Options{}); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, text := range []string{"Title,Date\nA,1/2/24", `{"watched_at":1}`, `[{"rating":5,"movie":{}}]`, ""} {
		if (Importer{}).Detect([]byte(text)) {
			t.Errorf("taken for an export: %s", text)
		}
	}
}

// A small archive can hold more entries than fit into memory.
func TestTooManyEntriesAreNotReadFirst(t *testing.T) {
	var file bytes.Buffer
	z := zip.NewWriter(&file)
	w, err := z.Create("watched-history-1.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("[0" + strings.Repeat(",0", 8<<20) + "]")); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err = Importer{}.Parse(file.Bytes(), importers.Options{})
	runtime.ReadMemStats(&after)
	if used := (after.TotalAlloc - before.TotalAlloc) >> 20; !errors.Is(err, importers.ErrTooLarge) || used > 200 {
		t.Errorf("%d MB, %v", used, err)
	}
}
