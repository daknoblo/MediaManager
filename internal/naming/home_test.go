package naming

import (
	"testing"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

func TestElsewhere(t *testing.T) {
	const id, year = 7, 2001
	names := []string{"Das Beispiel", "The Example"}
	for _, c := range []struct {
		file, settled string
		want          bool
	}{
		{"The Example Season 2/x.mkv", "", false},
		{"The Example 2001/x.mkv", "", false},
		{"Das Beispiel (2001)/x.mkv", "", false},
		{"The.Example.2001.1080p.BluRay-GRP/x.mkv", "", false},
		{"The Example - Director's Cut (2001)/x.mkv", "", false},
		{"The Example/Season 02/x.mkv", "", false},
		{"The Example (2001)/CD1/x.mkv", "", false},
		{"Whatever [tmdbid-7]/x.mkv", "", false},
		{"The Example [tmdbid-8]/x.mkv", "", true},
		{"The Example (1975)/x.mkv", "", true}, // the original of a remake
		{"Another (2001)/x.mkv", "", true},
		{"Another (2001)/x.mkv", "The Example (2001)/x.mkv", true},
		{"The Example Collection/Another/x.mkv", "The Example Collection/x.mkv", true},
		{"Odd Folder/x.mkv", "", true},
		{"Odd Folder/x.mkv", "Odd Folder/x.mkv", false}, // it was there when somebody looked
		{"Odd Folder/Season 1/x.mkv", "odd folder/x.mkv", false},
		{"x.mkv", "The Example (2001)/x.mkv", false}, // it lies with all others
		{"Season 1/x.mkv", "", true},                 // of which series?
		{"Season 1/x.mkv", "Season 1/x.mkv", false},
	} {
		if got := Elsewhere(c.file, c.settled, media.MediaSeries, id, year, names...); got != c.want {
			t.Errorf("%s (%s): %v", c.file, c.settled, got)
		}
	}
	for file, want := range map[string]bool{
		"The Example (2001)/x.mkv":            false,
		"The Example (2001)/CD1/x.mkv":        false,
		"The Example/x.mkv":                   true, // it can be the original of a remake
		"S21 - The Winners/x.mkv":             true,
		"Series 7 - The Winners/x.mkv":        true,
		"The Example Season 3/x.mkv":          true,
		"The Example (2001)/Season 7/x.mkv":   true,
		"Collection/The Example (2002)/x.mkv": false,
	} {
		if got := Elsewhere(file, "", media.MediaMovie, id, year, names...); got != want {
			t.Errorf("movie %s: %v", file, got)
		}
	}
	if Elsewhere("The Example/x.mkv", "The Example/y.mkv", media.MediaMovie, id, year, names...) {
		t.Error("somebody has seen it there")
	}
}

func TestSaysOther(t *testing.T) {
	for _, c := range []struct {
		file    string
		origins []string
		want    bool
	}{
		{"The Example (2001)/The.Example.2001.1080p.mkv", nil, false},
		{"The Example (2001)/Another.2002.720p.mkv", nil, true},
		{"The Example (2001)/grp-tex.mkv", nil, true},
		{"The Example (2001)/grp-tex.mkv", []string{"The.Example.2001.1080p.WEB-GRP/grp-tex.mkv"}, false},
		{"The Example (2001)/grp-tex.mkv", []string{"Another.2002.1080p.WEB-GRP/grp-tex.mkv"}, true},
		{"The Example (2001)/Another.2002.720p.mkv", []string{"The.Example.2001.Double.Feature-GRP/Another.2002.720p.mkv"}, true},
	} {
		if got := SaysOther(c.file, Parse(domain.RoleMovies, c.file), c.origins, "The Example"); got != c.want {
			t.Errorf("%s from %v: %v", c.file, c.origins, got)
		}
	}
	// A number of TMDB at the directory counts for everything in there, but not if a file says
	// that it is something else.
	for file, want := range map[string]bool{
		"The Example [tmdbid-5]/The Example.mkv": false, "The Example [tmdbid-5]/movie.mkv": false, "The Example [tmdbid-5]/The Example (2001) 1080p.mkv": false,
		"Das Beispiel [tmdbid-5]/Das Beispiel.mkv": false, "The Example [tmdbid-5]/Another.mkv": true, "The Example [tmdbid-5]/The Example 3.mkv": true,
		"The Example [tmdbid-5]/Another [tmdbid-5].mkv": false, "The Example (2001) [tmdbid-5]/More/Another.mkv": true, "Somebody [tmdbid-5]/Another.mkv": true, "The Example [tmdbid-5]/The Example CD1.mkv": false,
	} {
		if got := SaysOther(file, Parse(domain.RoleMovies, file), nil, "The Example"); got != want {
			t.Errorf("%s: %v", file, got)
		}
	}
	const second = "The Example Part 2 (2003)/The Example Part 2.mkv"
	if SaysOther(second, Parse(domain.RoleMovies, second), nil, "The Example Part 2") {
		t.Error("a number in the title is no other title")
	}
	const sequel = "The Example (2001)/The Example Part 2.mkv"
	if !SaysOther(sequel, Parse(domain.RoleMovies, sequel), nil, "The Example") {
		t.Error("a sequel is another title")
	}
	for file, want := range map[string]int{"A (2001)/a.mkv": 2, "Season 1/a.mkv": 3, "A/Season 1/a.mkv": 3, "x/A/Season 1/a.mkv": 3, "a.mkv": 2} {
		if got := Below(media.MediaSeries, file); got != want {
			t.Errorf("%s: %d parts", file, got)
		}
	}
	for file, want := range map[string]bool{
		"The Example/Season 1/The.Example.S01E05.mkv": false,
		"The Example/Season 1/S01E05.mkv":             false,
		"The Example/Season 1/Another.S01E05.mkv":     true,
	} {
		if got := SaysOther(file, Parse(domain.RoleSeries, file), nil, "The Example"); got != want {
			t.Errorf("%s: %v", file, got)
		}
	}
}
