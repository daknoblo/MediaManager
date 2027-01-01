package naming

import "testing"

func TestCompanion(t *testing.T) {
	for file, want := range map[string]bool{
		"Alien (1979).srt": true, "Alien (1979).de.srt": true, "Alien (1979).de.forced.srt": true, "Alien (1979)_eng.sub": true, "Alien (1979).nfo": true,
		"Alien (1979)-poster.jpg": true, "Alien (1979)-trailer.mp4": true, "Alien (1979)-2.mkv": false, "Alien (1979).mp4": false, "Alien (1979).jpg": true,
		"Alien (1979) 2.srt": false, "Alien (1979).2.srt": false, "Alien (1979) - Resurrection.srt": false, "Alien (1979)s.srt": false, "Alien (1979).de.nfo": false,
		"alien (1979).srt": false, "Alien (1979).mkv": false, "Alien (1979).txt": false, "Alien (1979).iso": false, "Alien (1979).de.jpg": false, "Alien (1979)-holiday.jpg": false,
		"sub/Alien (1979).srt": false, "Alien.srt": false, "Alien (1979).": false, ".Alien (1979).srt": false, "Alien (1979)-.srt": false,
	} {
		if Companion(file, "Alien (1979).mkv") != want {
			t.Errorf("%s: %v", file, !want)
		}
	}
	// The same letters, written in two ways.
	if !Companion("Mu\u0308ller.srt", "M\u00fcller.mkv") {
		t.Error("composed letters")
	}
	if Companion(".srt", ".mkv") {
		t.Error("nothing but extensions")
	}
}

func TestBonus(t *testing.T) {
	for file, want := range map[string]bool{
		"Extras/Making of.mkv": true, "Behind.The.Scenes/Cast.mkv": true, "trailers/Trailer.mp4": true, "Sample/x.mkv": true,
		"Shorts/Prometheus.mkv": false, "Other/x.mkv": false, "Clips/x.mkv": false, "Extras/Prometheus (2012).mkv": false, "Extras/Show S02E05.mkv": false, "Extras/deep/x.mkv": false,
		"The-Interview.mkv": false, "x-trailer.mkv": false, "Extras/x.iso": false, "Extras/x [tmdbid-5].mkv": false,
	} {
		if Bonus(file) != want {
			t.Errorf("%s: %v", file, !want)
		}
	}
}

func TestArtwork(t *testing.T) {
	for name, want := range map[string]bool{"poster.jpg": true, "Folder.JPG": true, "tvshow.nfo": true, "movie.nfo": true, "poster.txt": false, "holiday.jpg": false, "poster2.jpg": false, "poster": false, "readme.nfo": false} {
		if Artwork(name) != want {
			t.Errorf("%s: %v", name, !want)
		}
	}
}

// A file that could have something of another season does not go with one of them.
func TestShared(t *testing.T) {
	for name, want := range map[string]bool{
		"Show S01E01.mkv": false, "Show S01E01-E02.mkv": false, "Show S01E10 - S01E11.mkv": false, "Show S01E01 1920x1080 x264.mkv": false, "Show S01E01E02.mkv": false,
		"Show.S01.E01.S01.E02.mkv": false, "Movie.mkv": false, "S02/Show S01E01.mkv": false, "Show 105.mkv": false, "Show 105-106.mkv": false, "Show Staffel 1 - 05 - Title.mkv": false,
		"Season 1-05.mkv": false, "Show S01E10.Season.Finale.DD5.1.H.264.mkv": false, "1. Staffel Folge 3.mkv": false, "Show S01E01-1080p.mkv": false, "Show 1x10.mkv": false, "S1-720p.mkv": false,
		"Show S01E05 AAC5.1x264.mkv": false, "Show.S01E05.1080p-S0LITUDE.mkv": false, "Show S01E05-S8N.mkv": false, "Show S01E05 23.97fps.mkv": false, "Show S01E05 3 to 4.mkv": false,
		"Show S01E05 100 - 200 People.mkv": false, "Show S01E05 20.15 Uhr.mkv": false, "Show S01E05 1.05GB.mkv": false,
		"Staffel 1 - 2.mkv": true, "Seasons 1 - 2.mkv": true, "Season Two E01.mkv": true, "zweite Staffel Folge 1.mkv": true, "Staffel II.mkv": true, "Temporada 2 - 01.mkv": true,
		"Show S01E10-S02E01.mkv": true, "Show 1x10-2x01.mkv": true, "Show S01E10S02E01.mkv": true, "Show S01E10+S02E01.mkv": true, "Show S01E10xS02E01.mkv": true,
		"Staffel 1 Folge 10 - Staffel 2 Folge 1.mkv": true, "Season 1 Episode 10 + Season 2 Episode 1.mkv": true, "Show S01 E10 & S02 E01.mkv": true, "Show S01E10-2x01.mkv": true,
		"Show S01E10-S02.mkv": true, "Show S01E10 bis 2. Staffel.mkv": true, "Folge 10 + 2. Staffel Folge 1.mkv": true, "Show S01E10 2.01.mkv": true, "Show S01-S02.mkv": true, "Show S01-02.mkv": true,
		"Staffel 1-2.mkv": true, "Staffel 1 und 2.mkv": true, "Seasons 1-2.mkv": true, "Show S1+S2.mkv": true, "Show 110-201.mkv": true, "E10-S02E01.mkv": true, "Show 2nd Season 01.mkv": true,
	} {
		if Shared(name, 1) != want {
			t.Errorf("%s: %v", name, !want)
		}
	}
	if Shared("Show S2021E05.mkv", 2021) || !Shared("Show S2021E05-S2022E01.mkv", 2021) {
		t.Error("seasons that are called like years")
	}
}
