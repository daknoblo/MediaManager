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
		// Directories.
		{"Glasshouse (2020)/film.mkv", "Glasshouse", 1998, true},
		{"Glasshouse (2020)/Glasshouse.mkv", "Glasshouse", 1998, true},
		{"Glasshouse (1998)/Glasshouse.2020.mkv", "Glasshouse", 1998, true},
		{"Glasshouse (1998)/Glasshouse.2020.mkv", "Glasshouse", 2020, false},
		{"Collection 2020/Glasshouse.mkv", "Glasshouse", 1998, false},
		{"Glasshouse.2020.1080p.mkv", "Glasshouse", 0, false}, // nobody knows
		{"Glasshouse (2020)/720p/glasshouse.mkv", "Glasshouse", 1998, true},
		{"Glasshouse (2020)/Glasshouse.720p-GRP/abc.mkv", "Glasshouse", 1998, true},
		{"Glasshouse (2020)/Glasshouse.720p-GRP/abc.mkv", "Glasshouse", 2020, false},
		{"Glasshouse2020.1080p.mkv", "Glasshouse", 1998, true},
		{"Area2020.1080p.mkv", "Area2020", 1998, false},
		// A new release of an old movie.
		{"Glasshouse.2020.Remastered.1080p.mkv", "Glasshouse", 1998, false},
		{"Glasshouse.Remastered.2020.1080p.mkv", "Glasshouse", 2011, true}, // the title is not certain
		{"Glasshouse.1998.Remastered.2020.1080p.mkv", "Glasshouse", 1998, false},
		// The title has the number, the movie is older or newer.
		{"Glasshouse.2000.1975.Remastered.1080p.mkv", "Glasshouse 2000", 1975, false},
		{"Glasshouse.2000.1975.Remastered.1080p.mkv", "Glasshouse", 2000, true},
		{"Glasshouse.1984 - 2020.mkv", "Glasshouse", 1984, true},
		{"Glasshouse.1984.Extended.2020.1080p.mkv", "Glasshouse", 1984, true},
		{"Glasshouse 2020 x264.mkv", "Glasshouse", 1998, true},
		{"[Team2012] Glasshouse.mkv", "Glasshouse", 1998, false},
		{"Added (2019)/Glasshouse/Glasshouse.mkv", "Glasshouse", 1998, false},
		{"Glasshouse.1998.Remastered.1080p.mkv", "Glasshouse", 2020, true},
		{"Lantern.2009.Remastered.1080p.mkv", "Another Lantern", 1980, true},
		// Numbers that are no years of the title.
		{"Glasshouse [1920 x 800].mkv", "Glasshouse", 1998, false},
		{"Glasshouse.1080p.WEB-DL.2023-05-12.mkv", "Glasshouse", 1998, false},
		{"Glasshouse Trilogy (2001)/Glasshouse.3.mkv", "Glasshouse 3", 2007, false},
	} {
		if got := OtherYear(Parse(domain.RoleMovies, c.file), media.MediaMovie, c.year, c.title); got != c.other {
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
		{"Neon Harbour (2015-2018)/Season 03/S03E01.mkv", 2015, false},
		{"Neon Harbour/Season 03/Neon.Harbour.2018.S03E01.mkv", 2015, true}, // see SeasonYear
		{"Neon Harbour/Season 01/Neon.Harbour.2018.S01E01.mkv", 2015, true},
		{"Neon Harbour/Season 03/Neon.Harbour.2018.S03E01.mkv", 1987, true},
		{"Neon Harbour (2015)/Season 01/Neon.Harbour.S01E01.720p-GRP/a.S01E01.mkv", 1987, true},
		{"Neon Harbour/Season 2015/Neon.Harbour.S2015E01.mkv", 1987, false},
	} {
		if got := OtherYear(Parse(domain.RoleSeries, c.file), media.MediaSeries, c.year, "Neon Harbour"); got != c.other {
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
		{"f/Glasshouse (1998)/720p/a.mkv", "f/Glasshouse (2020)/1080p/a.mkv", true},
		{"f/Glasshouse (1998)/BDMV/STREAM/00001.m2ts", "f/Glasshouse (2020)/BDMV/STREAM/00001.m2ts", true},
		{"in/Glasshouse.2020.1080p-GRP/film/a.mkv", "f/Glasshouse (1998)/Glasshouse.mkv", true},
		{"f/Glasshouse (1998)/Glasshouse.2020.mkv", "f/Glasshouse (2020)/Glasshouse.1998.mkv", true},
		{"f/Glasshouse1998.720p.mkv", "f/Glasshouse2020.1080p.mkv", true},
		{"f/Glasshouse.1998.720p.mkv", "f/Glasshouse.1998.Remastered.2020.1080p.mkv", true},
		{"s/Neon Harbour (1987)/Season 1/Neon.Harbour.S01E01-GRP/a.mkv", "s/Neon Harbour (2015)/Season 1/Neon.Harbour.S01E01-GRP/a.mkv", true},
		{"f/Glasshouse 1998 x264.mkv", "f/Glasshouse 2015 x265.mkv", true},
		{"f/Glasshouse.1984.720p.mkv", "f/Glasshouse 1984 - 2020.mkv", true},
		{"f/Glasshouse.2000.720p.mkv", "f/Glasshouse.2000.1975.Remastered.mkv", true},
		{"f/Glasshouse.1984.mkv", "f/Glasshouse.1984.Extended.2020.mkv", true},
		{"New (2024)/1998 - Glasshouse/film.mkv", "New (2024)/2020 - Glasshouse/film.mkv", true},
		{"Films 2024/1998/film.mkv", "Films 2024/2020/film.mkv", true},
		{"f/Glasshouse.1998.720p-TEAM2012/team2012-glasshouse.mkv", "f/Glasshouse.2020.720p-TEAM2012/team2012-glasshouse.mkv", true},
		{"f/Quarry.2000.1975.720p-GRP/quarry.2000.mkv", "f/Quarry.2000.2008.1080p-GRP/quarry.2000.mkv", true},
		{"s/Neon Harbour/Season 1 (1987)/S01E01.mkv", "s/Neon Harbour/Season 1 (2015)/S01E01.mkv", true},
		{"s/Neon Harbour/S01.1987.1080p-GRP/a.mkv", "s/Neon Harbour/S01.2015.1080p-GRP/a.mkv", true},
		{"f/Quarry.2000.720p.mkv", "f/1975/Quarry.2000.1080p.mkv", true},
		{"f/Glasshouse.1998.720p-GRP/Team2012/gh.mkv", "f/Glasshouse.2020.720p-GRP/Team2012/gh.mkv", true},
		{"f/Glasshouse.1998HD.mkv", "f/Glasshouse.2020HD.mkv", true},
		{"f/1917/1917.mkv", "f/1917 (2019)/1917.2019.mkv", true}, // a directory that is only a year is one
		{"f/Glasshouse 1920 x 800.mkv", "f/Glasshouse.2020.mkv", false},
		{"f/Glasshouse 1920x1080.mkv", "f/Glasshouse.2020.mkv", false},
		{"s/Neon Harbour (1987)/Season 01/S01E01.mkv", "s/Neon Harbour (2015)/Season 01/S01E01.mkv", true},
		{"s/Neon Harbour/Season 01/Neon.Harbour.1987.S01E01.mkv", "s/Neon Harbour/Season 01/Neon.Harbour.2015.S01E01.mkv", true},
	} {
		if Contradict(c.a, c.b) != c.want || Contradict(c.b, c.a) != c.want {
			t.Errorf("%s and %s: want %v", c.a, c.b, c.want)
		}
	}
}

func TestAFileCanBeForeignToItsTitle(t *testing.T) {
	for file, want := range map[string]bool{
		"Glasshouse.mkv": false, "Glasshouse.1998.mkv": false, "Glasshouse.1998.Remastered.2020.mkv": false, "Glasshouse (1998)/a.mkv": false,
		"2001.Glasshouse.mkv": true, "1998/Glasshouse.mkv": false, "2020/Glasshouse.mkv": true, "Glasshouse.2020.Remastered.mkv": true, "Glasshouse (2020)/720p/a.mkv": true, "Glasshouse.2020.mkv": true,
	} {
		if got := Foreign(file, 1998, "Glasshouse"); got != want {
			t.Errorf("%s: %v", file, got)
		}
	}
	if Foreign("Harbour.1984.mkv", 2020, "Harbour 1984") || Foreign("Glasshouse.2020.mkv", 0, "Glasshouse") {
		t.Error("a number of the title or no year at all")
	}
}

func TestTheYearOfASeason(t *testing.T) {
	for file, want := range map[string]bool{
		"Neon Harbour/Neon.Harbour.2018.S03E01.mkv": true, "Neon Harbour/Neon.Harbour.2018.S01E01.mkv": false, "Neon Harbour/Neon.Harbour.2030.S03E01.mkv": false,
		"Neon Harbour/Neon.Harbour.2010.S03E01.mkv": false, "Neon Harbour (2018)/Neon.Harbour.2018.S03E01.mkv": false, "Neon Harbour/Neon.Harbour.S03E01.mkv": false,
	} {
		if got := SeasonYear(Parse(domain.RoleSeries, file), media.MediaSeries, 2015); got != want {
			t.Errorf("%s: %v", file, got)
		}
	}
}
