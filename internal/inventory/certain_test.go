package inventory

import (
	"cmp"
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/connectors/tmdb"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/naming"
)

type knownTitles map[string][]tmdb.MediaResult

func (k knownTitles) SearchTitles(_ context.Context, _, query string) ([]tmdb.MediaResult, error) {
	return k[query], nil
}

// SearchAll knows more titles than it says for "Everywhere".
func (k knownTitles) SearchAll(_ context.Context, _, query string, year int) ([]tmdb.MediaResult, bool, error) {
	var out []tmdb.MediaResult
	for _, r := range k[query] {
		if date := cmp.Or(r.ReleaseDate, r.FirstAirDate); year == 0 || strings.HasPrefix(date, strconv.Itoa(year)) {
			out = append(out, r)
		}
	}
	return out, query != "Everywhere", nil
}

type broken struct{}

func (broken) SearchAll(context.Context, string, string, int) ([]tmdb.MediaResult, bool, error) {
	return nil, false, errors.New("offline")
}

func (broken) SearchTitles(context.Context, string, string) ([]tmdb.MediaResult, error) {
	return nil, errors.New("offline")
}

// Only what is a title beyond doubt goes with it, whoever has assigned it.
func TestCertain(t *testing.T) {
	f := newFixture(t)
	if _, err := f.cfg.UpdateGlobals(func(c *config.Settings) error { c.TMDB.APIKey = "key"; return nil }); err != nil {
		t.Fatal(err)
	}
	result := func(id int64, name, original, date string, votes int) tmdb.MediaResult {
		return tmdb.MediaResult{ID: id, Title: name, OriginalTitle: original, ReleaseDate: date, Name: name, OriginalName: original, FirstAirDate: date, VoteCount: votes}
	}
	known := knownTitles{
		"Glasshouse":    {result(1, "Glasshouse", "Glashaus", "2015-01-01", 90)},
		"Glashaus":      {result(1, "Glasshouse", "Glashaus", "2015-01-01", 90)},
		"Tidewater":     {result(2, "Tidewater", "Tidewater", "1999-01-01", 9000), result(3, "Tidewater", "Tidewater", "2021-01-01", 60)},
		"Two of a Kind": {result(4, "Two of a Kind", "Two of a Kind", "2010-01-01", 50), result(5, "Two of a Kind", "Two of a Kind", "2010-05-01", 40)},
		"Ashfall":       {result(6, "Ashfall", "Ashfall", "2018-01-01", 900)},
		"Confessions":   {result(9, "Confessions", "Confessions", "2010-02-01", 40), result(10, "Geständnisse", "Kokuhaku", "2010-06-05", 900)},
		"Everywhere":    {result(11, "Everywhere", "", "2012-01-01", 9)},
		"Northbound":    {result(12, "Northbound", "", "2012-01-01", 9), result(13, "Northbound", "", "2013-01-01", 9)},
		"The Office":    {result(7, "The Office", "The Office", "2005-01-01", 9000), result(8, "The Office", "The Office", "2001-01-01", 70)},
	}
	// Another language knows a second movie by the same name.
	other := knownTitles{"Confessions": {result(10, "Confessions", "Kokuhaku", "2010-06-05", 900)}}
	f.finders = func(config.Settings) []finder { return []finder{known, other} }
	title := func(id int64, kind, name, original string, year int) media.Title {
		return media.Title{Kind: kind, TMDBID: id, Name: name, OriginalName: original, Year: year}
	}
	glass, tide := title(1, media.MediaMovie, "Glasshouse", "Glashaus", 2015), title(2, media.MediaMovie, "Tidewater", "Tidewater", 1999)
	kind, ash := title(4, media.MediaMovie, "Two of a Kind", "", 2010), title(6, media.MediaSeries, "Ashfall", "", 2018)
	office := title(8, media.MediaSeries, "The Office", "", 2001)
	confessions, everywhere := title(9, media.MediaMovie, "Confessions", "", 2010), title(11, media.MediaMovie, "Everywhere", "", 2012)
	north := title(12, media.MediaMovie, "Northbound", "", 2012)
	own := title(-1, media.MediaMovie, "Harbour Voices", "", 0)
	for _, c := range []struct {
		path  string
		title media.Title
		match domain.FileMatch
		want  bool
	}{
		{"Glasshouse (2015).mkv", glass, domain.FileFound, true},
		{"Glashaus (2015)/Glashaus (2015) 1080p.mkv", glass, domain.FileFound, true},
		{"Glasshouse.mkv", glass, domain.FileFound, false},                   // the year is missing
		{"Glasshouse.mkv", glass, domain.FileManual, true},                   // a person says so
		{"Something Else (2015).mkv", glass, domain.FileFound, false},        // only a media server says so
		{"xyz.mkv", glass, domain.FileFound, false},                          //
		{"xyz [tmdbid-1].mkv", glass, domain.FileFound, true},                // the number does
		{"Glasshouse (2015) [tmdbid-9].mkv", glass, domain.FileFound, false}, // the number is another one
		{"Glasshouse [tmdbid-1]/Glasshouse.mkv", glass, domain.FileFound, true},
		{"Glasshouse [tmdbid-1]/movie.mkv", glass, domain.FileFound, true},
		{"Glasshouse [tmdbid-1]/Tidewater.mkv", glass, domain.FileFound, false},             // the number is that of the directory
		{"Glasshouse (2015) [tmdbid-1]/More/Tidewater.mkv", glass, domain.FileFound, false}, //
		{"Ashfall [tmdbid-6]/Season 1/Ashfall S01E01.mkv", ash, domain.FileFound, true},
		{"Ashfall [tmdbid-6]/Season 1/S01E01.mkv", ash, domain.FileFound, true},
		{"Ashfall [tmdbid-6]/Season 1/Tidewater S01E01.mkv", ash, domain.FileFound, false},
		{"Glasshouse [tmdbid-8]/Glasshouse [tmdbid-1].mkv", glass, domain.FileFound, false}, // which one is right?
		{"House of Glass [tmdbid-1]/House of Glass.mkv", glass, domain.FileFound, false},    // nobody knows this name
		{"Ashfall [tmdbid-6]/Embers/Season 1/Embers S01E01.mkv", ash, domain.FileFound, false},
		{"Tidewater (1999).mkv", tide, domain.FileFound, true},           // the remake is from another year
		{"Tidewater (2021).mkv", tide, domain.FileFound, false},          // this is the remake
		{"Two of a Kind (2010).mkv", kind, domain.FileFound, false},      // nobody knows which
		{"Confessions (2010).mkv", confessions, domain.FileFound, false}, // in the other language there are two
		{"Everywhere (2012).mkv", everywhere, domain.FileFound, false},   // there are more than were read
		{"Northbound (2012).mkv", north, domain.FileFound, false},        // years are not counted the same everywhere
		{"Glasshouse (2015).mkv", glass, domain.FileReview, false},       //
		{"Ashfall/Season 1/Ashfall S01E01.mkv", ash, domain.FileFound, true},
		{"The Office/Season 1/The Office S01E01.mkv", office, domain.FileFound, false}, // there are two
		{"The Office (2001)/Season 1/The Office S01E01.mkv", office, domain.FileFound, true},
		{"The Office/Season 1/The Office S01E01.mkv", office, domain.FileManual, true},
		{"Harbour Voices.mkv", own, domain.FileFound, true},
		{"Harbour Lights.mkv", own, domain.FileFound, false},
	} {
		role := domain.RoleMovies
		if c.title.Kind == media.MediaSeries {
			role = domain.RoleSeries
		}
		v := &domain.File{Path: c.path, Role: role, Folder: "x", Name: naming.Parse(role, c.path), Match: c.match, Settled: c.path, TitleKind: c.title.Kind, TMDBID: c.title.TMDBID, TitleName: c.title.Name, TitleOriginal: c.title.OriginalName, TitleYear: c.title.Year}
		if got, err := f.Certain(t.Context(), v, nil); err != nil || got != c.want {
			t.Errorf("%s as %s (%d), %s: %v", c.path, c.title.Name, c.title.Year, c.match, got)
		}
		v.Unsure = true
		if sure, _ := f.Certain(t.Context(), v, nil); sure {
			t.Errorf("%s is certain although several titles have this name", c.path)
		}
	}
	// A file that was sorted without a person has its name from what it was taken for.
	const sorted = "Glasshouse (2015)/Glasshouse (2015).mkv"
	for first, want := range map[string]bool{"Glasshouse.2015.1080p-GRP/glasshouse.2015.mkv": true, "Glasshouse.2015.1080p-GRP/0a1b2c3d4e5f6a7b.mkv": true, "Glasshouse.2015.1080p-GRP/tidewater.1080p.mkv": false, "tc-holiday-rec/movie.mkv": false, "Glasshouse.2015.1080p-GRP/Tidewater.mkv": false} {
		v := &domain.File{Path: sorted, Role: domain.RoleMovies, Name: naming.Parse(domain.RoleMovies, sorted), Match: domain.FileFound, TitleKind: media.MediaMovie, TMDBID: 1, TitleName: "Glasshouse", TitleYear: 2015, Origins: []string{first, sorted}}
		if got, err := f.Certain(t.Context(), v, nil); err != nil || got != want {
			t.Errorf("from %s: %v %v", first, got, err)
		}
	}
	// Without an answer nothing is certain.
	f.finders, f.uniques = func(config.Settings) []finder { return []finder{broken{}} }, nil
	if sure, err := f.Certain(t.Context(), &domain.File{Path: "Glasshouse (2015).mkv", Role: domain.RoleMovies, Name: naming.Parse(domain.RoleMovies, "Glasshouse (2015).mkv"), Match: domain.FileFound, TitleKind: media.MediaMovie, TMDBID: 1, TitleName: "Glasshouse", TitleYear: 2015}, nil); sure || err == nil {
		t.Error("certain without TMDB")
	}
}
