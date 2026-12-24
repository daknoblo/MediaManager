package naming

import "testing"

func TestElsewhere(t *testing.T) {
	const id, year = 7, 2001
	names := []string{"Das Beispiel", "The Example"}
	for _, c := range []struct {
		file, settled string
		want          bool
	}{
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
		{"Season 1/x.mkv", "", false},
	} {
		if got := Elsewhere(c.file, c.settled, id, year, names...); got != c.want {
			t.Errorf("%s (%s): %v", c.file, c.settled, got)
		}
	}
}
