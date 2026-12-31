package wishes

import (
	"testing"

	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
)

// Only released episodes count: a running season is complete as long as nothing
// that can be had is missing.
func TestPresenceComparesReleasedEpisodes(t *testing.T) {
	series := media.Title{Kind: media.MediaSeries, NextEpisode: &media.Episode{Season: 3, Number: 3},
		Seasons: []media.Season{{Number: 0, EpisodeCount: 5}, {Number: 1, EpisodeCount: 8}, {Number: 2, EpisodeCount: 8}, {Number: 3, EpisodeCount: 8}, {Number: 4, EpisodeCount: 8}}}
	for name, tc := range map[string]struct {
		title  media.Title
		have   library.Presence
		season int
		want   string
	}{
		"nothing":                 {series, library.Presence{}, 0, Missing},
		"a movie":                 {media.Title{Kind: media.MediaMovie}, library.Presence{Owned: true}, 0, Complete},
		"another season":          {series, library.Presence{Owned: true, Episodes: map[int]int{1: 8}}, 2, Missing},
		"the season":              {series, library.Presence{Owned: true, Episodes: map[int]int{2: 8}}, 2, Complete},
		"part of the season":      {series, library.Presence{Owned: true, Episodes: map[int]int{2: 3}}, 2, Partial},
		"a running season":        {series, library.Presence{Owned: true, Episodes: map[int]int{3: 2}}, 3, Complete},
		"an announced season":     {series, library.Presence{Owned: true, Episodes: map[int]int{1: 8}}, 4, Missing},
		"some seasons of all":     {series, library.Presence{Owned: true, Episodes: map[int]int{1: 8, 2: 8}}, 0, Partial},
		"everything there is":     {series, library.Presence{Owned: true, Episodes: map[int]int{1: 8, 2: 8, 3: 2}}, 0, Complete},
		"specials do not make up": {series, library.Presence{Owned: true, Episodes: map[int]int{0: 5}}, 0, Missing},
	} {
		if got := presence(tc.title, tc.have, tc.season); got != tc.want {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
}

// A wish only ends by itself if nothing is left to wait for.
func TestAWishComesTrueWithTheLastEpisode(t *testing.T) {
	numbers := func(counts map[int]int) library.Presence {
		p := library.Presence{Owned: true, Episodes: map[int]int{}, Numbers: map[[2]int]bool{}}
		for season, n := range counts {
			p.Episodes[season] = n
			for i := range n {
				p.Numbers[[2]int{season, i + 1}] = true
			}
		}
		return p
	}
	series := func(next *media.Episode, seasons ...int) media.Title {
		t := media.Title{Kind: media.MediaSeries, NextEpisode: next, Seasons: []media.Season{{Number: 0, EpisodeCount: 4}}}
		for i, n := range seasons {
			t.Seasons = append(t.Seasons, media.Season{Number: i + 1, EpisodeCount: n})
		}
		return t
	}
	special := &media.Episode{Season: 0, Number: 5}
	misnumbered := numbers(map[int]int{1: 7})
	misnumbered.Episodes[1], misnumbered.Numbers[[2]int{1, 9}] = 8, true
	onward := series(nil, 2, 2)
	onward.Seasons[2].Episodes = []media.Episode{{Number: 3}, {Number: 4}}
	twice := library.Presence{Owned: true, Episodes: map[int]int{1: 8}, Numbers: map[[2]int]bool{{1, 1}: true, {1, 2}: true}}
	for name, tc := range map[string]struct {
		title  media.Title
		have   library.Presence
		season int
		want   bool
	}{
		"a movie":                           {media.Title{Kind: media.MediaMovie}, library.Presence{Owned: true}, 0, true},
		"no movie":                          {media.Title{Kind: media.MediaMovie}, library.Presence{}, 0, false},
		"the whole series":                  {series(nil, 8, 8), numbers(map[int]int{1: 8, 2: 8}), 0, true},
		"one season of the series":          {series(nil, 8, 8), numbers(map[int]int{1: 8}), 0, false},
		"the season":                        {series(nil, 8, 8), numbers(map[int]int{2: 8}), 2, true},
		"most of the season":                {series(nil, 8, 8), numbers(map[int]int{2: 7}), 2, false},
		"another season":                    {series(nil, 8, 8), numbers(map[int]int{1: 8}), 2, false},
		"a season that is running":          {series(&media.Episode{Season: 2, Number: 4}, 8, 8), numbers(map[int]int{1: 8, 2: 3}), 2, false},
		"a season before the running one":   {series(&media.Episode{Season: 2, Number: 4}, 8, 8), numbers(map[int]int{1: 8, 2: 3}), 1, true},
		"a series with an announced season": {series(&media.Episode{Season: 3, Number: 1}, 8, 8, 8), numbers(map[int]int{1: 8, 2: 8}), 0, false},
		"a season that is not out":          {series(&media.Episode{Season: 1, Number: 5}, 8, 8), numbers(map[int]int{1: 4}), 2, false},
		"an episode TMDB does not count":    {series(&media.Episode{Season: 2, Number: 4}, 8, 3), numbers(map[int]int{1: 8, 2: 3}), 2, false},
		"a season TMDB does not count":      {series(&media.Episode{Season: 3, Number: 1}, 8, 8), numbers(map[int]int{1: 8, 2: 8}), 0, false},
		"an announced special":              {series(special, 8, 8), numbers(map[int]int{1: 8, 2: 8}), 0, true},
		"a season and a special":            {series(special, 8, 8), numbers(map[int]int{1: 8}), 1, true},
		"a season nobody knows anything of": {series(nil, 8, 0), numbers(map[int]int{1: 8}), 0, false},
		"a wrong number":                    {series(nil, 8), misnumbered, 1, false},
		"numbers that go on":                {onward, library.Presence{Owned: true, Episodes: map[int]int{2: 2}, Numbers: map[[2]int]bool{{2, 3}: true, {2, 4}: true}}, 2, true},
		"numbers that should go on":         {onward, numbers(map[int]int{2: 2}), 2, false},
		"no known seasons":                  {series(nil), numbers(map[int]int{1: 8}), 0, false},
		"the same episodes several times":   {series(nil, 8), twice, 1, false},
	} {
		if got := fulfilled(tc.title, tc.have, tc.season); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
