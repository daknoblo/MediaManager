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
	// A spin-off below its series, a second movie and a disc of it.
	for file, want := range map[string]bool{
		"Ashfall (2018) [tmdbid-6]/Season 1/Ashfall S01E01.mkv": false, "Ashfall (2018) [tmdbid-6]/Season 1/S01E01.mkv": false, "Ashfall [tmdbid-6]/Specials/S00E01.mkv": false,
		"Ashfall (2018) [tmdbid-6]/Embers/Season 1/Embers S01E01.mkv": true, "Ashfall (2018) [tmdbid-6]/Embers/Season 1/S01E01.mkv": true, "Ashfall [tmdbid-6]/Ashfall S01 1080p/S01E01.mkv": false,
	} {
		if got := SaysOther(file, Parse(domain.RoleSeries, file), nil, "Ashfall"); got != want {
			t.Errorf("%s: %v", file, got)
		}
	}
	for file, want := range map[string]bool{
		"The Example [tmdbid-5]/Another/movie.mkv": true, "The Example [tmdbid-5]/Another/VIDEO_TS/VTS_01_1.vob": true, "The Example [tmdbid-5]/VIDEO_TS/VTS_01_1.vob": false,
		"The Example [tmdbid-5]/Another/0a1b2c3d4e5f6a7b.mkv": true, "The Example [tmdbid-5]/CD1/movie.mkv": false,
	} {
		if got := SaysOther(file, Parse(domain.RoleMovies, file), nil, "The Example"); got != want {
			t.Errorf("%s: %v", file, got)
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

// A title nobody has confirmed is only certain if the file said so before it was sorted.
func TestSupports(t *testing.T) {
	for at, want := range map[string]bool{
		"The.Example.2001.1080p-GRP/grp-tex.mkv": false, "The.Example.2001.1080p-GRP/another.1080p.mkv": false, "The.Example.2001.1080p-GRP/0a1b2c3d4e5f6a7b.mkv": true, "The.Example.2001.1080p-GRP/the.example.2001.mkv": true, "The.Example.2001.mkv": true, "The Example [tmdbid-5]/a1b2c3d4e5f6a7b8c9d0.mkv": true,
		"tc-holiday-rec/movie.mkv": false, "a1b2c3d4e5f6a7b8c9d0.mkv": false, "The.Example.2001.1080p-GRP/Another.mkv": false, "The Example (2001)/Another/movie.mkv": false,
		"The Example [tmdbid-5]/Another/movie.mkv": false, "The Example [tmdbid-5]/Another.mkv": false, "The Example [tmdbid-6]/movie.mkv": false, "": false,
	} {
		if got := Supports(domain.RoleMovies, at, 5, "The Example"); got != want {
			t.Errorf("%s: %v", at, got)
		}
	}
	for at, want := range map[string]bool{
		"The.Example.S01.Complete.1080p-GRP/the.example.s01e01.mkv": true, "The.Example.S01.1080p-GRP/another.s01e03.mkv": false, "The Example/Season 1/S01E01.mkv": true, "The.Example.2001.Complete.1080p-GRP/Another.S01E01.mkv": false,
		"The Example [tmdbid-5]/Another/S01E01.mkv": false,
	} {
		if got := Supports(domain.RoleSeries, at, 5, "The Example"); got != want {
			t.Errorf("%s: %v", at, got)
		}
	}
}

func TestSeveral(t *testing.T) {
	for file, want := range map[string]bool{
		"Alien (1979) + Aliens (1986).mkv": true, "Alien (1979) + Aliens.mkv": true, "Kill Bill Vol. 1 (2003) & Vol. 2 (2004).mkv": true, "Death Proof (2007) - Planet Terror (2007).mkv": true,
		"Alien [tmdbid-348] Aliens [tmdbid-679].mkv": true, "Arrow S02E08 + The Flash S01E01.mkv": true, "Arrow 2x08 - Flash 1x01.mkv": true,
		"Arrow (2012) + The Flash (2014)/Season 1/S01E01.mkv": true, "Alien (1979) 1080p + Aliens 1080p.mkv": true, "Alien (1979) 1080p DTS + AC3.mkv": false, "Alien (1979) HDR10+ 1080p.mkv": false,
		"Alien.1979.and.Aliens.1080p.BluRay.x264-GRP.mkv": true, "Alien 1979 + Aliens.mkv": true, "Arrow S02E08 + The Flash S02E08.mkv": true, "Arrow (2012) + The Flash (2014)/Specials/S00E01.mkv": true, "Show S01E01 - Salt & Pepper - S01E02 - Storm.mkv": false, "Alien.1979.1080p.mkv": false,
		"Alien (1979) + Aliens (1986)/CD2.mkv": true, "Eiswelten S01E08 + Neon Harbour S01E01.mkv": true,
		"Show - S01E01 - Pilot - S01E02 - Storm.mkv": false, "Show.S02E05.German.DL.AAC5.1x264-GRP.mkv": false, "Show (2015) - S01E01 - Summer (1984).mkv": false, "Show (2015) - S01E01 [2015].mkv": false,
		"Alien (1979) [1979].mkv": false, "Movie (1998) Remastered (2020).mkv": false, "Metropolis (1927) (2010).mkv": false, "Scream (1996) + Extras.mkv": false, "Scream (1996) & Bonus.mkv": false,
		"Scream (1996) + Commentary.mkv": false, "Show S01E01 - Pilot (1x01).mkv": false, "Show (2015)/Season 1/S01E01.mkv": false,
		"Alien (1979).mkv": false, "Alien (1979) - 1080p.mkv": false, "Blade Runner 2049 (2017).mkv": false, "Alien (1979) [tmdbid-348].mkv": false,
		"Show S01E01-E02.mkv": false, "Show S01E01 - S01E02.mkv": false, "Show S01E01 und S01E02.mkv": false, "Show S01E01 Title.mkv": false, "Me & You (2012).mkv": false,
	} {
		if Several(file) != want {
			t.Errorf("%s: %v", file, !want)
		}
	}
	for file, want := range map[string]bool{
		"Alien (1979).mkv": false, "Alien (1979) - 1080p.mkv": false, "Alien (1979) - Director's Cut.mkv": false, "Alien (1979) 2160p UHD BluRay REMUX HDR HEVC-GRP.mkv": false, "Alien (1979) German DL 1080p BluRay x264-GRP.mkv": false,
		"Alien.1979.Remastered.2003.1080p.mkv": false, "Alien (1979) CD1.mkv": false, "Alien (1979) - Version 2.mkv": false, "Alien.1979.1080p.BluRay.x264-GRP.mkv": false,
		"Alien (1979) SDTV.mkv": false, "Alien.1979.AMZN.WEB-DL.1080p.mkv": false, "Alien.1979.German.OmU.DVDRip.mkv": false, "Alien.1979.Directors.Cut.1080p.mkv": false, "Alien (1979)/movie.mkv": false,
		"Alien.1979.and.Aliens.1080p.BluRay.x264-GRP.mkv": true, "Alien.1979.Aliens.1080p.mkv": true, "Alien 1979 + Aliens.mkv": true, "Alien (1979) Directors Cut + Aliens.mkv": true, "Alien (1979) Part 2.mkv": true,
		"Alien (1979) - Aliens.mkv": true, "Alien.1979.Aliens.1986.mkv": true, "Alien 1979 Aliens 1986.mkv": true,
	} {
		if More(file, 1979, "Alien") != want {
			t.Errorf("more in %s: %v", file, !want)
		}
	}
	for file, want := range map[string]bool{
		"Ashfall/Season 1/a.mkv": false, "Ashfall/Season 01 Complete German 1080p/a.mkv": false, "Ashfall/Season 1 (2018)/a.mkv": false, "Ashfall/Staffel 1 (German)/a.mkv": false, "Ashfall/a.mkv": false, "a.mkv": false, "Ashfall/Season 1 Embers/a.mkv": true,
	} {
		if SeasonOfOther(file) != want {
			t.Errorf("season of another one in %s: %v", file, !want)
		}
	}
	if More("Wonder Woman 1984 (2020).mkv", 2020, "Wonder Woman 1984") || More("2001 A Space Odyssey (1968).mkv", 1968, "2001: A Space Odyssey") {
		t.Error("a year in a title")
	}
}

func TestDiffer(t *testing.T) {
	file := func(path string, match domain.FileMatch, origins ...string) *domain.File {
		return &domain.File{Path: path, Role: domain.RoleSeries, Name: Parse(domain.RoleSeries, path), Match: match, TitleKind: media.MediaSeries, TMDBID: 6, TitleYear: 2018, TitleName: "Ashfall", TitleOriginal: "Aschefall", Origins: origins}
	}
	plain, spin := file("Ashfall/Season 1/Ashfall S01E01.mkv", domain.FileFound), file("Ashfall/Embers/Season 1/S01E01.mkv", domain.FileFound)
	for name, c := range map[string]struct {
		files []*domain.File
		want  bool
	}{
		"a spin-off":                 {[]*domain.File{plain, spin}, true},
		"a person has said so":       {[]*domain.File{plain, file("Ashfall/Embers/Season 1/S01E01.mkv", domain.FileManual)}, false},
		"a person, and another name": {[]*domain.File{file("x/Season 1/S01E01.mkv", domain.FileManual), spin}, true},
		"the same":                   {[]*domain.File{plain, file("Aschefall/Season 1/S01E01.mkv", domain.FileFound)}, false},
		"all in another language":    {[]*domain.File{file("Cendres/Season 1/S01E01.mkv", domain.FileFound), file("Cendres/Season 1/S01E01 1080p.mkv", domain.FileFound)}, false},
		"a year proves nothing":      {[]*domain.File{plain, file("Ashfall/Embers (2018)/Season 1/S01E01.mkv", domain.FileFound)}, true},
		"two other names":            {[]*domain.File{file("Cendres/Season 1/S01E01.mkv", domain.FileFound), file("Cendres/Embers/Season 1/S01E01.mkv", domain.FileFound)}, true},
		"only one":                   {[]*domain.File{spin}, false},
		"the download said it":       {[]*domain.File{plain, file("Embers/S01E01.mkv", domain.FileFound, "Ashfall.S01.1080p-GRP/Ashfall.S01E01.mkv")}, false},
	} {
		if got := Differ(c.files); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
