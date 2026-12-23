package web

import (
	"context"

	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/planning/suggest"
)

// The result cache can outlive a scan. Filter live real ownership at render
// time without regenerating recommendations or mutating the cached slices.
func unownedSuggestions(ctx context.Context, items []suggest.Item) []suggest.Item {
	out := make([]suggest.Item, 0, len(items))
	for _, item := range items {
		target := Target(ctx, item.TMDBLink)
		owned := unwanted(ctx, target.Kind, target.ID)
		for _, ref := range target.References {
			owned = owned || ref.Type != media.Virtual
		}
		if !owned {
			out = append(out, item)
		}
	}
	return out
}
