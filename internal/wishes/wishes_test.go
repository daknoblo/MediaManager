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
