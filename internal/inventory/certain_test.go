package inventory

import (
	"context"
	"errors"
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

type broken struct{}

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
		"The Office":    {result(7, "The Office", "The Office", "2005-01-01", 9000), result(8, "The Office", "The Office", "2001-01-01", 70)},
	}
	f.finders = func(config.Settings) []finder { return []finder{known} }
	title := func(id int64, kind, name, original string, year int) media.Title {
		return media.Title{Kind: kind, TMDBID: id, Name: name, OriginalName: original, Year: year}
	}
	glass, tide := title(1, media.MediaMovie, "Glasshouse", "Glashaus", 2015), title(2, media.MediaMovie, "Tidewater", "Tidewater", 1999)
	kind, ash := title(4, media.MediaMovie, "Two of a Kind", "", 2010), title(6, media.MediaSeries, "Ashfall", "", 2018)
	office := title(8, media.MediaSeries, "The Office", "", 2001)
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
		{"Tidewater (1999).mkv", tide, domain.FileFound, true},               // the remake is from another year
		{"Tidewater (2021).mkv", tide, domain.FileFound, false},              // this is the remake
		{"Two of a Kind (2010).mkv", kind, domain.FileFound, false},          // nobody knows which
		{"Glasshouse (2015).mkv", glass, domain.FileReview, false},           //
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
		if got := f.Certain(t.Context(), v, nil); got != c.want {
			t.Errorf("%s as %s (%d), %s: %v", c.path, c.title.Name, c.title.Year, c.match, got)
		}
		v.Unsure = true
		if f.Certain(t.Context(), v, nil) {
			t.Errorf("%s is certain although several titles have this name", c.path)
		}
	}
	// Without an answer nothing is certain.
	f.finders, f.uniques = func(config.Settings) []finder { return []finder{broken{}} }, nil
	if f.Certain(t.Context(), &domain.File{Path: "Glasshouse (2015).mkv", Role: domain.RoleMovies, Name: naming.Parse(domain.RoleMovies, "Glasshouse (2015).mkv"), Match: domain.FileFound, TitleKind: media.MediaMovie, TMDBID: 1, TitleName: "Glasshouse", TitleYear: 2015}, nil) {
		t.Error("certain without TMDB")
	}
}
