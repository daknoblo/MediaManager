package releases

import (
	"slices"
	"testing"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/quality"
)

func spoken(t domain.Technical) []string {
	var out []string
	for _, a := range t.Audio {
		out = append(out, a.Language)
	}
	return out
}

func TestNamesOfReleases(t *testing.T) {
	for name, want := range map[string]struct {
		series   bool
		original string
		title    string
		year     int
		season   int
		last     int
		episodes []int
		height   int
		codec    string
		rng      string
		spoken   []string
		check    func(Release) bool
	}{
		"Example.Movie.2015.German.DL.2160p.UHD.BluRay.HDR10.x265-GRP": {original: "en", title: "Example Movie", year: 2015, season: -1, height: 2160, codec: "hevc", rng: "pq", spoken: []string{"de", "en"}},
		"Example.Movie.2015.1080p.WEB-DL.H.264-GRP":                    {original: "en", title: "Example Movie", year: 2015, season: -1, height: 1080, codec: "h264", spoken: []string{"en"}, check: func(r Release) bool { return !r.Dual }},
		"Example Movie (2015) German 720p BluRay AV1":                  {original: "en", title: "Example Movie", year: 2015, season: -1, height: 720, codec: "av1", spoken: []string{"de"}},
		"Example.Movie.2015.MULTi.2160p.WEB.DV.HDR.HEVC-GRP":           {original: "en", title: "Example Movie", year: 2015, season: -1, height: 2160, codec: "hevc", rng: "dv", check: func(r Release) bool { return r.Multi }},
		"Example.Movie.2015.GERMAN.DVDRip.XviD-GRP":                    {original: "en", title: "Example Movie", year: 2015, season: -1, height: 576, codec: "mpeg4", spoken: []string{"de"}},
		"Example.Movie.2015.HDTS.1080p.x264-GRP":                       {original: "en", title: "Example Movie", year: 2015, season: -1, height: 1080, codec: "h264", spoken: []string{"en"}, check: func(r Release) bool { return r.Recorded }},
		"Dual.Example.2015.1080p.WEB.x264-GRP":                         {original: "en", title: "Dual Example", year: 2015, season: -1, height: 1080, codec: "h264", spoken: []string{"en"}, check: func(r Release) bool { return !r.Dual }},
		"Example.Show.S01E02.German.1080p.WEB.h264-GRP":                {series: true, original: "en", title: "Example Show", season: 1, episodes: []int{2}, height: 1080, codec: "h264", spoken: []string{"de"}, check: func(r Release) bool { return !r.Pack }},
		"Example.Show.S01E02E03.1080p.WEB.h264-GRP":                    {series: true, original: "en", title: "Example Show", season: 1, episodes: []int{2, 3}, height: 1080, codec: "h264", spoken: []string{"en"}},
		"Example.Show.S02.German.DL.1080p.BluRay.x264-GRP":             {series: true, original: "en", title: "Example Show", season: 2, height: 1080, codec: "h264", spoken: []string{"de", "en"}, check: func(r Release) bool { return r.Pack }},
		"Example.Show.S01-S03.1080p.WEB.x265-GRP":                      {series: true, original: "en", title: "Example Show", season: 1, last: 3, height: 1080, codec: "hevc", spoken: []string{"en"}, check: func(r Release) bool { return r.Pack }},
		"Example Show Staffel 2 German 720p":                           {series: true, original: "en", title: "Example Show", season: 2, height: 720, spoken: []string{"de"}, check: func(r Release) bool { return r.Pack }},
		"Example.Movie.2015.1080p.WEB.x264-GRP{{secret}}":              {original: "en", title: "Example Movie", year: 2015, season: -1, height: 1080, codec: "h264", spoken: []string{"en"}},
	} {
		r := Parse(name, want.series)
		r.complete(want.original)
		if r.Title != want.title || r.Year != want.year || r.Season != want.season || r.LastSeason != want.last || !slices.Equal(r.Episodes, want.episodes) ||
			r.Tech.Height != want.height || r.Tech.Codec != want.codec || r.Tech.Range != want.rng || !slices.Equal(spoken(r.Tech), want.spoken) || (want.check != nil && !want.check(r)) {
			t.Errorf("%s: %+v", name, r)
		}
	}
	if name, secret := Password("Example{{a b}}"); name != "Example" || secret != "a b" {
		t.Errorf("%q, %q", name, secret)
	}
}

// What can only be read must not count as what can be heard.
func TestSubtitlesAreNoVoices(t *testing.T) {
	for name, want := range map[string]struct{ heard, read []string }{
		"Example.2015.German.Subbed.1080p.WEB.x264-GRP":           {[]string{"en"}, []string{"de"}},
		"Example.2015.GERMAN.SUBBED.DL.1080p.WEB.x264-GRP":        {[]string{"en"}, []string{"de"}},
		"Example.2015.German.1080p.WEB-DL.SUBBED.x264-GRP":        {[]string{"en"}, []string{"de"}},
		"Example.2015.Subbed.German.1080p.WEB.x264-GRP":           {[]string{"en"}, []string{"de"}},
		"Example.2015.German.Subs.720p.HDTV-GRP":                  {[]string{"en"}, []string{"de"}},
		"Example.2015.GerSub.1080p.WEB.x264-GRP":                  {[]string{"en"}, []string{"de"}},
		"Example 2015 (deutsche Untertitel) 1080p":                {[]string{"en"}, []string{"de"}},
		"Example.2015.OmU.1080p.BluRay.x264-GRP":                  {[]string{"en"}, []string{"de"}},
		"Example.2015.VOSTFR.1080p.WEB.x264-GRP":                  {[]string{"en"}, []string{"fr"}},
		"Example.2015.VOST.FR.1080p.WEB.x264-GRP":                 {[]string{"en"}, []string{"fr"}},
		"Example.2015.SUBFRENCH.1080p.WEB.x264-GRP":               {[]string{"en"}, []string{"fr"}},
		"Example.2015.1080p.NLSubs.WEB.x264-GRP":                  {[]string{"en"}, []string{"nl"}},
		"Example.2015.German.Eng.Subs.1080p.WEB.x264-GRP":         {[]string{"de"}, []string{"en"}},
		"Example.2015.iTA.ENG.SUB.iTA.1080p.WEB.x264-GRP":         {[]string{"en", "it"}, []string{"it"}},
		"Example.2015.German.1080p.BluRay.x264.Subs-GRP":          {[]string{"de"}, nil},
		"Example.2015.German.DL.1080p.BluRay.x264.SUBBED-GRP":     {[]string{"de", "en"}, nil},
		"Example.2015.MULTi.SUBS.1080p.WEB.x264-GRP":              {[]string{"en"}, nil},
		"Example.2015.German.Dubbed.DL.1080p.WEB.x264-GRP":        {[]string{"de", "en"}, nil},
		"Example.2015.NoSubs.1080p.WEB.x264-GRP":                  {[]string{"en"}, nil},
		"Example.2015.German.1080p.WEB.x264-SUBMARiNE":            {[]string{"de"}, nil},
		"Example.2015.German.DL.English.Subbed.1080p.WEB.x264-GR": {[]string{"de", "en"}, []string{"en"}},
	} {
		r := Parse(name, false)
		r.complete("en")
		heard, read := spoken(r.Tech), spoken(domain.Technical{Audio: r.Tech.Subtitles})
		slices.Sort(heard)
		if !slices.Equal(heard, want.heard) || !slices.Equal(read, want.read) || r.Multi {
			t.Errorf("%s: heard %v, read %v, several %v", name, heard, read, r.Multi)
		}
	}
	g := Goal{Purpose: domain.PurposeMissing, Names: []string{"Example"}, Year: 2015, Original: "en", Profile: quality.Defaults()}
	g.Profile.Language = "de"
	v := g.Assess("Example.2015.German.Subbed.1080p.WEB.x264-GRP", 5e9, false)
	if v.Fits || !slices.Contains(codes(v.Against), quality.NoLanguage) || !slices.Contains(codes(v.Hints), OnlyWritten) {
		t.Errorf("subtitles count as the wanted language: %+v", v)
	}
}

func have(gb float64, height int, rng string, languages ...string) *domain.File {
	f := &domain.File{Size: int64(gb * 1e9), Confirmed: true, Probe: domain.ProbeOK, Tech: domain.Technical{Height: height, Width: height * 16 / 9, Range: rng, Codec: "h264"}}
	f.Name.Kind = domain.FileMovie
	for _, l := range languages {
		f.Tech.Audio = append(f.Tech.Audio, domain.Track{Language: l})
	}
	return f
}

func codes(notes []quality.Note) []string {
	var out []string
	for _, n := range notes {
		out = append(out, n.Code)
	}
	return out
}

func TestReleasesAreJudgedByWhatIsWantedAndWhatIsThere(t *testing.T) {
	movie := Goal{Purpose: domain.PurposeMissing, Names: []string{"Beispielfilm", "Example Movie"}, Year: 2015, Original: "en", Minutes: 100, Profile: quality.Defaults()}
	with := func(change func(*Goal)) Goal { g := movie; change(&g); return g }
	german := with(func(g *Goal) { g.Profile.Language = "de" })
	smaller := with(func(g *Goal) {
		g.Purpose, g.Have = domain.PurposeSmaller, []*domain.File{have(12, 1080, "sdr", "de", "en")}
	})
	better := with(func(g *Goal) {
		g.Purpose, g.Have = domain.PurposeBetter, []*domain.File{have(12, 1080, "sdr", "de", "en")}
	})
	episode := Goal{Purpose: domain.PurposeMissing, Series: true, Scope: domain.Scope{Season: 1, Episode: 2}, Names: []string{"Example Show"}, Original: "en", Profile: quality.Defaults()}
	season := episode
	season.Scope.Episode = 0
	for name, test := range map[string]struct {
		goal    Goal
		release string
		gb      float64
		byID    bool
		fits    bool
		code    string // expected among the reasons
	}{
		"what is missing":                {movie, "Example.Movie.2015.1080p.WEB.x264-GRP", 5, false, true, FitsProfile},
		"translated title":               {movie, "Beispielfilm.2015.German.1080p.WEB.x264-GRP", 5, false, true, FitsProfile},
		"another movie":                  {movie, "Example.Movie.Returns.2015.1080p.WEB.x264-GRP", 5, false, false, OtherTitle},
		"another name, known by its ID":  {movie, "Beispiel.2015.1080p.WEB.x264-GRP", 5, true, true, NameDiffers},
		"a remake":                       {movie, "Example.Movie.2021.1080p.WEB.x264-GRP", 5, true, false, OtherYear},
		"the year after":                 {movie, "Example.Movie.2016.1080p.WEB.x264-GRP", 5, false, true, FitsProfile},
		"filmed in a cinema":             {movie, "Example.Movie.2015.TS.1080p.x264-GRP", 5, false, false, Recorded},
		"a sample":                       {movie, "Example.Movie.2015.1080p.WEB.x264-GRP-sample", 0.04, false, false, ExtraFile},
		"nothing in it":                  {movie, "Example.Movie.2015.1080p.WEB.x264-GRP", 0.001, false, false, TooSmall},
		"no size":                        {movie, "Example.Movie.2015.1080p.WEB.x264-GRP", 0, false, false, NoSize},
		"compressed a lot":               {movie, "Example.Movie.2015.2160p.WEB.x265-GRP", 1.5, false, true, Compressed},
		"without the wanted language":    {german, "Example.Movie.2015.1080p.WEB.x264-GRP", 5, false, false, quality.NoLanguage},
		"with the wanted language":       {german, "Example.Movie.2015.German.DL.1080p.WEB.x264-GRP", 5, false, true, FitsProfile},
		"several languages":              {german, "Example.Movie.2015.MULTi.1080p.WEB.x264-GRP", 5, false, true, SeveralParts},
		"smaller":                        {smaller, "Example.Movie.2015.German.DL.1080p.WEB.x265-GRP", 5, false, true, Smaller},
		"smaller with fewer lines":       {smaller, "Example.Movie.2015.German.DL.720p.WEB.x265-GRP", 3, false, false, quality.LowerHeight},
		"not smaller":                    {smaller, "Example.Movie.2015.German.DL.1080p.WEB.x265-GRP", 14, false, false, NotSmaller},
		"hardly smaller":                 {smaller, "Example.Movie.2015.German.DL.1080p.WEB.x265-GRP", 11.8, false, false, HardlySmall},
		"better":                         {better, "Example.Movie.2015.German.DL.2160p.WEB.HDR.x265-GRP", 20, false, true, quality.MoreHeight},
		"not better":                     {better, "Example.Movie.2015.German.DL.1080p.WEB.x265-GRP", 8, false, false, NotBetter},
		"another cut than what is there": {better, "Example.Movie.2015.Directors.Cut.German.DL.2160p.WEB.x265-GRP", 20, false, false, OtherCut},
		"the episode":                    {episode, "Example.Show.S01E02.1080p.WEB.x264-GRP", 2, false, true, FitsProfile},
		"another episode":                {episode, "Example.Show.S01E03.1080p.WEB.x264-GRP", 2, true, false, OtherEpisode},
		"another season":                 {episode, "Example.Show.S02E02.1080p.WEB.x264-GRP", 2, true, false, OtherSeason},
		"the season for an episode":      {episode, "Example.Show.S01.1080p.WEB.x264-GRP", 20, true, false, WholeSeason},
		"the season":                     {season, "Example.Show.S01.1080p.WEB.x264-GRP", 20, false, true, FitsProfile},
		"several seasons":                {season, "Example.Show.S01-S03.1080p.WEB.x264-GRP", 60, false, true, FitsProfile},
		"an episode for the season":      {season, "Example.Show.S01E02.1080p.WEB.x264-GRP", 2, false, false, OnlyPart},
	} {
		v := test.goal.Assess(test.release, int64(test.gb*1e9), test.byID)
		all := slices.Concat(codes(v.Against), codes(v.For), codes(v.Hints))
		if v.Fits != test.fits || !slices.Contains(all, test.code) {
			t.Errorf("%s: fits %v, against %v, for %v, hints %v", name, v.Fits, codes(v.Against), codes(v.For), codes(v.Hints))
		}
	}
}

func TestTheMostUsefulReleaseComesFirst(t *testing.T) {
	type offer struct {
		name string
		gb   float64
	}
	first := func(g Goal, offers ...offer) string {
		slices.SortStableFunc(offers, func(a, b offer) int {
			x, y := int64(a.gb*1e9), int64(b.gb*1e9)
			return g.Rank(g.Assess(a.name, x, true), g.Assess(b.name, y, true), x, y)
		})
		return offers[0].name
	}
	g := Goal{Purpose: domain.PurposeMissing, Names: []string{"Example"}, Minutes: 100, Profile: quality.Defaults()}
	uhd, hd, wrong := offer{"Example.2015.2160p.WEB.x265-GRP", 15}, offer{"Example.2015.1080p.WEB.x265-GRP", 4}, offer{"Other.Example.2021.2160p.WEB.TS.x265-GRP", 9}
	if got := first(g, wrong, hd, uhd); got != uhd.name {
		t.Errorf("without a wanted height: %s", got)
	}
	g.Profile.Height = 1080
	if got := first(g, wrong, uhd, hd); got != hd.name {
		t.Errorf("with 1080 lines wanted: %s", got)
	}
}
