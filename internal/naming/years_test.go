package naming

import (
	"testing"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

func TestTheYearInANameDecides(t *testing.T) {
	for _, c := range []struct {
		file  string
		title string
		year  int
		other bool
	}{
		{"Glasshouse.1998.1080p.mkv", "Glasshouse", 1998, false},
		{"Glasshouse.1999.1080p.mkv", "Glasshouse", 1998, false}, // counted differently
		{"Glasshouse.1997.1080p.mkv", "Glasshouse", 1998, false},
		{"Glasshouse.2000.1080p.mkv", "Glasshouse", 1998, true},
		{"Glasshouse.2020.1080p.mkv", "Glasshouse", 1998, true},
		{"Lantern.2009.1080p.mkv", "Another Lantern", 1980, true},
		{"Glasshouse.1080p.BluRay.2020.x264.mkv", "Glasshouse", 1998, true}, // behind the technical words
		{"Glasshouse.1080p.mkv", "Glasshouse", 1998, false},
		// A number at the start belongs to the title.
		{"2001.Voyage.To.Nowhere.1080p.mkv", "2001: Voyage To Nowhere", 1968, false},
		{"2001.Voyage.To.Nowhere.1080p.mkv", "Reise nach Nirgendwo", 1968, false},
		{"2001.Voyage.To.Nowhere.1968.1080p.mkv", "2001: Voyage To Nowhere", 1968, false},
		{"2001.Voyage.To.Nowhere.1995.1080p.mkv", "2001: Voyage To Nowhere", 1968, true},
		{"1917.mkv", "1917", 2019, false},
		// So does one the title has, and one that is yet to come.
		{"Harbour.1984.1080p.mkv", "Harbour 1984", 2020, false},
		{"Harbour.2049.1080p.mkv", "Harbour 2049", 2017, false},
		{"Harbour.2049.1080p.mkv", "Hafen", 2017, false},
		{"Harbour.1984.2020.1080p.mkv", "Harbour 1984", 1984, true},
		{"Glasshouse.1998.Remastered.2020.1080p.mkv", "Glasshouse", 1998, false},
		// Directories.
		{"Glasshouse (2020)/film.mkv", "Glasshouse", 1998, true},
		{"Glasshouse (2020)/Glasshouse.mkv", "Glasshouse", 1998, true},
		{"Glasshouse (1998)/Glasshouse.2020.mkv", "Glasshouse", 1998, true},
		{"Glasshouse (1998)/Glasshouse.2020.mkv", "Glasshouse", 2020, false},
		{"Collection 2020/Glasshouse.mkv", "Glasshouse", 1998, false},
		{"Glasshouse.2020.1080p.mkv", "Glasshouse", 0, false}, // nobody knows
	} {
		if got := OtherYear(Parse(domain.RoleMovies, c.file), media.MediaMovie, c.title, c.year); got != c.other {
			t.Errorf("%s as %s (%d): %v", c.file, c.title, c.year, got)
		}
	}
	for _, c := range []struct {
		file  string
		year  int
		other bool
	}{
		{"Neon Harbour (2015)/Season 01/Neon.Harbour.S01E01.mkv", 2015, false},
		{"Neon Harbour (2015)/Season 01/Neon.Harbour.S01E01.mkv", 1987, true},
		{"Neon.Harbour.2015.S01E01.mkv", 1987, true},
		{"Neon.Harbour.S01E01.2015.mkv", 1987, false}, // when it was shown
		{"Neon Harbour (2015)/Season 03/Neon.Harbour.2018.S03E01.mkv", 2015, false},
		{"Neon Harbour (2015)/Season 01/Neon.Harbour.1987.S01E01.mkv", 2015, true},
		{"Neon Harbour/Season 2015/Neon.Harbour.S2015E01.mkv", 1987, false},
	} {
		if got := OtherYear(Parse(domain.RoleSeries, c.file), media.MediaSeries, "Neon Harbour", c.year); got != c.other {
			t.Errorf("%s of %d: %v", c.file, c.year, got)
		}
	}
}

func TestFilesOfDifferentYearsContradict(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"f/Glasshouse.1998.720p.mkv", "f/Glasshouse.2020.1080p.mkv", true},
		{"f/Glasshouse.1998.720p.mkv", "f/Glasshouse.1998.1080p.mkv", false},
		{"f/Glasshouse.1998.720p.mkv", "f/Glasshouse.1999.1080p.mkv", false},
		{"f/Glasshouse.1998.720p.mkv", "f/Glasshouse.2000.1080p.mkv", true},
		{"f/Glasshouse.1998.720p.mkv", "f/Glasshouse.mkv", false},
		{"f/Glasshouse (1998)/a.mkv", "f/Glasshouse (2020)/a.mkv", true},
		{"f/Glasshouse (1998)/CD1/a.mkv", "f/Glasshouse (2020)/CD1/a.mkv", true},
		// The remake lies in the directory of the original.
		{"f/Glasshouse (1998)/Glasshouse.1998.mkv", "f/Glasshouse (1998)/Glasshouse.2020.mkv", true},
		{"f/Glasshouse (1998)/Glasshouse.mkv", "f/Glasshouse (1998)/Glasshouse.2020.mkv", true},
		{"f/Glasshouse.1998.Remastered.2020.mkv", "f/Glasshouse.2020.mkv", true},
		{"f/1998 - Glasshouse.mkv", "f/2020 - Glasshouse.mkv", true},
		{"f/1998 - Glasshouse.mkv", "f/Glasshouse.2020.mkv", true},
		{"f/2001.Voyage.1080p.mkv", "f/2001.Voyage.1968.720p.mkv", false},
		{"f/1917.mkv", "f/1917.2019.mkv", false},
		{"f/Harbour.2049.mkv", "f/Harbour.2049.2017.mkv", false},
		{"f/Glasshouse (1998) [tmdbid-1995]/a.mkv", "f/Glasshouse (1998) [tmdbid-2010]/b.mkv", false},
		{"f/Glasshouse 1920x1080.mkv", "f/Glasshouse.2020.mkv", false},
		{"s/Neon Harbour (1987)/Season 01/S01E01.mkv", "s/Neon Harbour (2015)/Season 01/S01E01.mkv", true},
		{"s/Neon Harbour/Season 01/Neon.Harbour.1987.S01E01.mkv", "s/Neon Harbour/Season 01/Neon.Harbour.2015.S01E01.mkv", true},
	} {
		if Contradict(c.a, c.b) != c.want || Contradict(c.b, c.a) != c.want {
			t.Errorf("%s and %s: want %v", c.a, c.b, c.want)
		}
	}
}
