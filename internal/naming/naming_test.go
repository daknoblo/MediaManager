package naming

import (
	"slices"
	"testing"

	"github.com/daknoblo/MediaManager/internal/domain"
)

func TestMovies(t *testing.T) {
	for file, want := range map[string]domain.FileName{
		"The.Cartographer.2011.German.DL.1080p.BluRay.x265-GRP.mkv":                   {Title: "The Cartographer", Year: 2011, Source: "bluray"},
		"Tidewater (2014)/Tidewater.mkv":                                              {Title: "Tidewater", Year: 2014},
		"Tidewater (2014) [tmdbid-77]/film.mkv":                                       {Title: "Tidewater", Year: 2014, TMDBID: 77},
		"Kite.Season.German.DTS.DL.1080p.BluRay.x264-GRP.mkv":                         {Title: "Kite Season", Source: "bluray"},
		"1999.2021.1080p.WEB-DL.mkv":                                                  {Title: "1999", Year: 2021, Source: "web"},
		"2099.mkv":                                                                    {Title: "2099"},
		"Harbour 2049 (2017).mkv":                                                     {Title: "Harbour 2049", Year: 2017},
		"Mara's Web.mkv":                                                              {Title: "Mara's Web"},
		"Mr. Nemo (2009).mkv":                                                         {Title: "Mr. Nemo", Year: 2009},
		"Glasshouse.1998.Directors.Cut.1080p.mkv":                                     {Title: "Glasshouse", Year: 1998, Edition: "directors"},
		"Glasshouse Director's Cut (1998).mkv":                                        {Title: "Glasshouse", Year: 1998, Edition: "directors"},
		"Glasshouse (1998)/Glasshouse (1998) {edition-Midnight Version}.mkv":          {Title: "Glasshouse", Year: 1998, Edition: "midnight version"},
		"Glasshouse.1998.Remastered.1080p.mkv":                                        {Title: "Glasshouse", Year: 1998},
		"Glasshouse.1998.UNGEKÜRZT.720p.mkv":                                          {Title: "Glasshouse", Year: 1998, Edition: "uncut"},
		"Final Cut (2022).mkv":                                                        {Title: "Final Cut", Year: 2022},
		"Pale Horizon (2001)/Pale.Horizon.2001.CD1.avi":                               {Title: "Pale Horizon", Year: 2001, Part: 1},
		"Pale Horizon (2001)/Pale Horizon (2001) - part2.avi":                         {Title: "Pale Horizon", Year: 2001, Part: 2},
		"Pale Horizon (2001)/pale-horizon-cd2.avi":                                    {Title: "Pale Horizon", Year: 2001, Part: 2},
		"Sternenrand.Part.2.2024.2160p.WEB.mkv":                                       {Title: "Sternenrand Part 2", Year: 2024, Source: "web"},
		"Sternenrand Part 2.mkv":                                                      {Title: "Sternenrand Part 2", AltTitle: "Sternenrand", MaybePart: 2},
		"Sternenrand Part II (2024).mkv":                                              {Title: "Sternenrand Part II", Year: 2024},
		"Der Weg nach Norden (2019)/a8f3c0d91b7e4f6a8f3c0d91b7e4f6a8.mkv":             {Title: "Der Weg nach Norden", Year: 2019},
		"Anvil Collection/Anvil 2 (2005)/anvil2.mkv":                                  {Title: "Anvil 2", Year: 2005, AltTitle: "anvil2"},
		"Der ha\u0308rteste Tag (2003).mkv":                                           {Title: "Der härteste Tag", Year: 2003},
		"Rook.2012.3D.HSBS.1080p.mkv":                                                 {Title: "Rook", Year: 2012, Edition: "3d"},
		"[GRP] Winterlight (2016) [1080p].mkv":                                        {Title: "Winterlight", Year: 2016},
		"Sample People (2000).mkv":                                                    {Title: "Sample People", Year: 2000},
		"Northbound.2008.German.AC3.DVDRip.XviD-GRP/grp-north-xvid.avi":               {Title: "Northbound", Year: 2008, AltTitle: "grp-north", Source: "dvd"},
		"Foxglove (2010)/Foxglove (2010) - 1080p.mkv":                                 {Title: "Foxglove", Year: 2010},
		"The.Sixth.Harbour.1992.Extended.Uncut.German.1080p.BluRay.Remux.AVC-GRP.mkv": {Title: "The Sixth Harbour", Year: 1992, Edition: "extended+uncut", Source: "remux"},
	} {
		got := Parse(domain.RoleMovies, file)
		want.Kind, want.Season = domain.FileMovie, -1
		if !equal(got, want) {
			t.Errorf("%s\n got %+v\nwant %+v", file, got, want)
		}
	}
}

func equal(a, b domain.FileName) bool {
	same := slices.Equal(a.Episodes, b.Episodes)
	a.Episodes, b.Episodes = nil, nil
	return same && a.Kind == b.Kind && a.Title == b.Title && a.Year == b.Year && a.AltTitle == b.AltTitle && a.AltYear == b.AltYear && a.Season == b.Season &&
		a.Edition == b.Edition && a.Part == b.Part && a.MaybePart == b.MaybePart && a.TMDBID == b.TMDBID && a.Source == b.Source && a.Doubt == b.Doubt
}

func TestEpisodes(t *testing.T) {
	for file, want := range map[string]domain.FileName{
		"Neon Harbour (2015)/Season 01/Neon.Harbour.S01E02.1080p.WEB.mkv": {Title: "Neon Harbour", Year: 2015, Season: 1, Episodes: []int{2}, Source: "web"},
		"Neon Harbour/Staffel 2/S02E03E04.mkv":                            {Title: "Neon Harbour", Season: 2, Episodes: []int{3, 4}},
		"Neon Harbour/S02E03-E06.mkv":                                     {Title: "Neon Harbour", Season: 2, Episodes: []int{3, 4, 5, 6}},
		"Neon Harbour/S02E03-05 720p.mkv":                                 {Title: "Neon Harbour", Season: 2, Episodes: []int{3, 4, 5}},
		"Neon Harbour/S02E03-720p.mkv":                                    {Title: "Neon Harbour", Season: 2, Episodes: []int{3}},
		"Neon Harbour/Neon Harbour 1x05.mkv":                              {Title: "Neon Harbour", Season: 1, Episodes: []int{5}},
		"Neon Harbour/Specials/Neon Harbour S00E01.mkv":                   {Title: "Neon Harbour", Season: 0, Episodes: []int{1}},
		"Neon Harbour/Specials/03 - Behind the Waves.mkv":                 {Title: "Neon Harbour", Season: 0, Episodes: []int{3}},
		"Neon Harbour/Season 1/07 - Ebbe.mkv":                             {Title: "Neon Harbour", Season: 1, Episodes: []int{7}},
		"Neon Harbour/Staffel 1/Folge 8.mkv":                              {Title: "Neon Harbour", Season: 1, Episodes: []int{8}},
		"Neon Harbour/Staffel 1 Folge 9.mkv":                              {Title: "Neon Harbour", Season: 1, Episodes: []int{9}},
		"Neon Harbour/Folge 10.mkv":                                       {Title: "Neon Harbour", Season: -1, Episodes: []int{10}, Doubt: domain.DoubtEpisode},
		"Neon Harbour/Neon Harbour 2024-03-05.mkv":                        {Title: "Neon Harbour", Season: -1, Doubt: domain.DoubtDate},
		"Neon Harbour/Ebbe und Flut.mkv":                                  {Title: "Neon Harbour", Season: -1, Doubt: domain.DoubtEpisode},
		"Neon.Harbour.S03E01.German.1080p.mkv":                            {Title: "Neon Harbour", Season: 3, Episodes: []int{1}},
		"Neon Harbour/S01E01 - Sturm Part 1.mkv":                          {Title: "Neon Harbour", Season: 1, Episodes: []int{1}, MaybePart: 1},
		"Neon Harbour/Neon.Harbour.S01E01-part2.mkv":                      {Title: "Neon Harbour", Season: 1, Episodes: []int{1}, Part: 2},
		"Nordlicht/Season 1/Nordlicht - S01E100.mkv":                      {Title: "Nordlicht", Season: 1, Episodes: []int{100}},
		"Neon Harbour US/The.Neon.Harbour.US.2019.S01E01.mkv":             {Title: "Neon Harbour US", AltTitle: "The Neon Harbour US", AltYear: 2019, Season: 1, Episodes: []int{1}},
		"Neon.Harbour.S01.German.1080p.WEB-GRP/neon.s01e04.mkv":           {Title: "Neon Harbour", AltTitle: "neon", Season: 1, Episodes: []int{4}, Source: "web"},
	} {
		got := Parse(domain.RoleSeries, file)
		want.Kind = domain.FileEpisode
		if !equal(got, want) {
			t.Errorf("%s\n got %+v\nwant %+v", file, got, want)
		}
	}
}

func TestSamplesTrailersAndExtrasAreRecognized(t *testing.T) {
	for file, want := range map[string]domain.FileKind{
		"Rook (2012)/Sample/rook-sample.mkv":                 domain.FileSample,
		"Rook (2012)/rook.2012.1080p-sample.mkv":             domain.FileSample,
		"Rook (2012)/sample-rook.mkv":                        domain.FileSample,
		"Rook (2012)/Rook.2012.sample.1080p.x264.mkv":        domain.FileSample,
		"Rook (2012)/Rook (2012)-trailer.mp4":                domain.FileTrailer,
		"Rook (2012)/Trailers/Teaser.mp4":                    domain.FileTrailer,
		"Rook (2012)/Featurettes/On the Set.mkv":             domain.FileExtra,
		"Rook (2012)/Behind the Scenes/Interview.mkv":        domain.FileExtra,
		"Rook (2012)/Rook-deleted.mkv":                       domain.FileExtra,
		"Rook (2012)/Rook Making of.mkv":                     domain.FileExtra,
		"Shorts/Rook (2012)/Rook.mkv":                        domain.FileMovie,
		"Trailer Park Tales (2001)/Trailer Park Tales.mkv":   domain.FileMovie,
		"The Sample Shop (2005)/The.Sample.Shop.2005.mkv":    domain.FileMovie,
		"Rook (2012)/Rook (2012).mkv":                        domain.FileMovie,
		"Rook.2012.1080p.WEB-GRP/Rook.2012.1080p.WEB-GRP.ts": domain.FileMovie,
	} {
		if got := Parse(domain.RoleMovies, file); got.Kind != want {
			t.Errorf("%s: %s, want %s", file, got.Kind, want)
		}
	}
	if got := Parse(domain.RoleSeries, "Neon Harbour/Season 1/Extras/S01E01 Gag Reel.mkv"); got.Kind != domain.FileExtra {
		t.Errorf("extra of a series: %+v", got)
	}
}

func TestOtherFoldersAreNotRead(t *testing.T) {
	if got := Parse(domain.RoleOther, "Rook (2012)/Rook (2012).mkv"); got.Kind != domain.FileOther || got.Title != "" || got.Year != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestDocumentariesCanBeBoth(t *testing.T) {
	if got := Parse(domain.RoleDocs, "Eiswelt (2018)/Eiswelt (2018).mkv"); got.Kind != domain.FileMovie || got.Year != 2018 {
		t.Errorf("%+v", got)
	}
	if got := Parse(domain.RoleDocs, "Eiswelten/Staffel 1/02 - Walrosse.mkv"); got.Kind != domain.FileEpisode || got.Season != 1 || got.Episodes[0] != 2 {
		t.Errorf("%+v", got)
	}
}

func TestSpellingsOfTheSameTitle(t *testing.T) {
	for a, b := range map[string]string{
		"Sternenrand: Part Two": "Sternenrand Part 2", "Anvil III": "anvil 3", "Der härteste Tag": "Der haerteste Tag", "Loewenherz": "Löwenherz",
		"Ha\u0308fen": "Häfen", "Salt & Static": "Salt and Static", "Mara’s Web": "Maras Web",
	} {
		if !Same(a, b) {
			t.Errorf("%q and %q differ: %q, %q", a, b, Key(a), Key(b))
		}
	}
	for a, b := range map[string]string{"Anvil": "Anvil 2", "One Harbour": "1 Harbour II", "": ""} {
		if Same(a, b) {
			t.Errorf("%q and %q are the same", a, b)
		}
	}
}

func FuzzParseNeverFails(f *testing.F) {
	for _, seed := range []string{"A/B.S01E01-E03.mkv", "[x] y (2001).mkv", "-.mkv", "cd1.avi", "S01E01.mkv", "ü/2001/part a.mkv"} {
		f.Add(seed)
	}
	f.Fuzz(func(_ *testing.T, name string) {
		for _, role := range domain.FolderRoles {
			Parse(role, name)
		}
	})
}

func TestHalves(t *testing.T) {
	for _, pair := range [][2]string{
		{"CD1/film.avi", "CD2/film.avi"}, {"Film (2015) CD1/a.avi", "Film (2015) CD2/a.avi"}, {"CD 1 of 2/a.avi", "CD 2 of 2/a.avi"}, {"Film.2015.1of2.avi", "Film.2015.2of2.avi"},
		{"Film.Part.One.avi", "Film.Part.Two.avi"}, {"Film.Part.I.avi", "Film.Part.II.avi"}, {"film.2015-a.avi", "film.2015-b.avi"}, {"Show.S01E01a.avi", "Show.S01E01b.avi"},
		{"Show/Part 1/Show.S01E01.avi", "Show/Part 2/Show.S01E01.avi"},
	} {
		if got := Halves(pair[:]); !got[pair[0]] || !got[pair[1]] {
			t.Errorf("%v are no halves", pair)
		}
	}
	for _, pair := range [][2]string{{"Film.2015.720p.x264.mkv", "Film.2015.1080p.x265.mkv"}, {"Film/a-GRP.mkv", "Film/a-OTHER.mkv"}, {"Film (2015).mkv", "Film (2015) (2).avi"}} {
		if got := Halves(pair[:]); got[pair[0]] || got[pair[1]] {
			t.Errorf("%v count as halves", pair)
		}
	}
}
