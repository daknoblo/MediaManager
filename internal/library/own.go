package library

import (
	"context"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"

	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/source"
)

// OwnReferences returns where the media servers have files with a title TMDB does not know, by
// the paths of the files below their media folders. Servers call them whatever they like.
func (s *Service) OwnReferences(ctx context.Context, files []string) ([]media.Reference, error) {
	items, err := source.Own(ctx, s.store, s.cfg.Get())
	if err != nil {
		return nil, err
	}
	clean := func(at string) string {
		return "/" + strings.ToLower(strings.TrimLeft(strings.ReplaceAll(norm.NFC.String(at), `\`, "/"), "/"))
	}
	ours := func(at string) bool {
		return at != "" && slices.ContainsFunc(files, func(f string) bool { return strings.HasSuffix(clean(at), clean(f)) })
	}
	var out []media.Reference
	for _, item := range items {
		here := ours(item.Path)
		for _, ep := range item.Episodes {
			here = here || ours(ep.Path)
		}
		if here {
			out = append(out, item.References...)
		}
	}
	return out, nil
}
