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

func TestArtworkAndSeasons(t *testing.T) {
	for name, want := range map[string]bool{"poster.jpg": true, "Folder.JPG": true, "tvshow.nfo": true, "movie.nfo": true, "poster.txt": false, "holiday.jpg": false, "poster2.jpg": false, "poster": false, "readme.nfo": false} {
		if Artwork(name) != want {
			t.Errorf("%s: %v", name, !want)
		}
	}
	for name, want := range map[string]int{"Show S01E01.mkv": 1, "Show S01E01-E02.mkv": 1, "Show S01E10-S02E01.mkv": 2, "Show S01E10 - S01E11.mkv": 1, "Show 1x10-2x01.mkv": 2, "Show S01E10S02E01.mkv": 2, "Show S01E10+S02E01.mkv": 2, "Staffel 1 Folge 10 - Staffel 2 Folge 1.mkv": 2, "Season 1 Episode 10 + Season 2 Episode 1.mkv": 2,
		"Show S01 E10 & S02 E01.mkv": 2, "Show S01E10-2x01.mkv": 2, "Show S01E01 1920x1080 x264.mkv": 1, "Show S01E01E02.mkv": 1, "Show.S01.E01.S01.E02.mkv": 1, "Movie.mkv": 0, "S02/Show S01E01.mkv": 1} {
		if got := Seasons(name); got != want {
			t.Errorf("%s: %d", name, got)
		}
	}
}
