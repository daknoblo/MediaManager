package library

import (
	"encoding/json"

	"github.com/daknoblo/MediaManager/internal/media"
)

// closed takes out of a gap what has arrived since the last comparison, so that nobody
// looks for something that is there. It reports false if nothing is missing any more. The
// next comparison confirms it.
func (inv *inventory) closed(f media.Finding) (media.Finding, bool) {
	list := "missingEpisodes"
	switch f.Kind {
	case media.KindMissingMovie:
		return f, !inv.owned[media.Key(media.MediaMovie, f.TMDBID)]
	case media.KindMissingCollection:
		list = "missingParts"
	case media.KindMissingSeason, media.KindMissingEpisodes:
		if f.SeasonNumber == nil {
			return f, true
		}
	default:
		return f, true
	}
	var there map[[2]int]bool
	if f.Kind != media.KindMissingCollection {
		at, ok := inv.items[media.Key(media.MediaSeries, f.TMDBID)]
		if !ok {
			return f, true
		}
		there = map[[2]int]bool{}
		for _, ep := range inv.catalog.Items[at].Episodes {
			if ep.ParentIndexNumber != nil && ep.IndexNumber != nil {
				there[[2]int{*ep.ParentIndexNumber, *ep.IndexNumber}] = true
			}
		}
	}
	left, removed, ok := without(f, list, func(raw json.RawMessage) bool {
		if there == nil {
			var part struct {
				TMDBID int64 `json:"tmdbId"`
			}
			return json.Unmarshal(raw, &part) == nil && inv.owned[media.Key(media.MediaMovie, part.TMDBID)]
		}
		var number int
		return json.Unmarshal(raw, &number) == nil && there[[2]int{*f.SeasonNumber, number}]
	})
	if ok && removed > 0 && left.Kind == media.KindMissingSeason {
		left.Kind = media.KindMissingEpisodes
	}
	return left, ok
}
