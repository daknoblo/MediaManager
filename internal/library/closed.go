package library

import (
	"encoding/json"
	"slices"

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
	var detail map[string]json.RawMessage
	if json.Unmarshal([]byte(f.Details), &detail) != nil {
		return f, true
	}
	var missing []json.RawMessage
	if json.Unmarshal(detail[list], &missing) != nil || len(missing) == 0 {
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
	left := slices.DeleteFunc(slices.Clone(missing), func(raw json.RawMessage) bool {
		if there == nil {
			var part struct {
				TMDBID int64 `json:"tmdbId"`
			}
			return json.Unmarshal(raw, &part) == nil && inv.owned[media.Key(media.MediaMovie, part.TMDBID)]
		}
		var number int
		return json.Unmarshal(raw, &number) == nil && there[[2]int{*f.SeasonNumber, number}]
	})
	if len(left) == len(missing) {
		return f, true
	}
	if len(left) == 0 {
		return f, false
	}
	raw, err := json.Marshal(left)
	if err != nil {
		return f, true
	}
	detail[list] = raw
	if raw, err = json.Marshal(detail); err != nil {
		return f, true
	}
	f.Details = string(raw)
	if f.Kind == media.KindMissingSeason {
		f.Kind = media.KindMissingEpisodes
	}
	return f, true
}
