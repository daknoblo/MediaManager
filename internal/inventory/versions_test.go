package inventory

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/quality"
)

var inventoryNames = map[int64]string{1: "Tidewater", 2: "Midnight in Vienna", 3: "Salt and Static", 4: "The Long Thaw Part 1", 5: "The Long Thaw Part 2", 6: "Ashfall", 7: "Rook", 8: "Winterlight",
	9: "Glasshouse", 10: "Foxglove", 11: "Kite Season", 12: "Harbour", 13: "Harbour", 14: "The Last Train", 15: "Anvil", 20: "Neon Harbour"}

// Der letzte Zug is a translation of it, as only the year says.
var inventoryYears = map[int64]int{14: 2002}

// The inventory of testdata/versions.txt, compared with the profile of a new
// installation.
func TestVersionsOfAnInventedInventory(t *testing.T) {
	b, err := os.ReadFile("testdata/versions.txt")
	if err != nil {
		t.Fatal(err)
	}
	var files []*domain.File
	want := map[string]string{}
	for line := range strings.Lines(string(b)) {
		if line = strings.TrimSpace(line); line == "" || line[0] == '#' {
			continue
		}
		c := strings.Split(line, "|")
		for i := range c {
			c[i] = strings.TrimSpace(c[i])
		}
		number := func(i int) float64 {
			n, err := strconv.ParseFloat(c[i], 64)
			if err != nil {
				t.Fatalf("%s: %v", line, err)
			}
			return n
		}
		f := &domain.File{ID: int64(len(files) + 1), Role: domain.FolderRole(c[2]), Path: c[3], Size: int64(number(4) * 1e9), Confirmed: true, Match: domain.FileFound, TitleKind: media.MediaMovie, TMDBID: int64(number(1))}
		f.TitleName = inventoryNames[f.TMDBID]
		f.Name = naming.Parse(f.Role, f.Path)
		f.TitleYear = inventoryYears[f.TMDBID]
		f.Season, f.Episodes = f.Name.Season, f.Name.Episodes
		if f.Role == domain.RoleSeries {
			f.TitleKind = media.MediaSeries
		}
		if width, height, ok := strings.Cut(c[5], "x"); ok {
			w, _ := strconv.Atoi(width)
			h, _ := strconv.Atoi(height)
			f.Probe = domain.ProbeOK
			f.Tech = domain.Technical{Width: w, Height: h, Codec: c[6], Range: c[7], Duration: number(8) * 60}
			for language := range strings.SplitSeq(c[9], ",") {
				f.Tech.Audio = append(f.Tech.Audio, domain.Track{Language: language, Channels: 6})
			}
		}
		files, want[f.Path] = append(files, f), c[0]
	}
	v := build(files, quality.Defaults())
	names := map[*Group]string{}
	for _, f := range files {
		got := "-"
		if g := v.groupOf[f.ID]; g != nil {
			letter := strings.TrimSuffix(want[f.Path], "*")
			if names[g] == "" {
				names[g] = letter
			}
			got = names[g]
			if g.Keep == f {
				got += "*"
			}
		}
		if got != want[f.Path] {
			t.Errorf("%s: %s, want %s", f.Path, got, want[f.Path])
		}
	}
	if len(names) != 12 || v.totals.Suggests != 10 {
		t.Errorf("%d groups, %d suggestions", len(names), v.totals.Suggests)
	}
}
