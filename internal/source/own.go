package source

import (
	"context"
	"strings"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
)

// ownFiles are files a person has given a title TMDB does not know, by their names. Whatever a
// media server takes them for is wrong, so that it neither counts as there nor has gaps.
type ownFiles map[string][][]string

func ownFilesOf(ctx context.Context, st *store.Store) (ownFiles, error) {
	list, err := st.OwnFiles(ctx)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	out := ownFiles{}
	for _, f := range list {
		parts := pathParts(f.Path)
		if len(parts) == 1 {
			// A name alone can be anywhere, so the media folder has to be the same as well.
			parts = pathParts(f.Folder + "/" + f.Path)
			parts = parts[len(parts)-2:]
		}
		name := parts[len(parts)-1]
		out[name] = append(out[name], parts)
	}
	return out, nil
}

func pathParts(at string) []string {
	return strings.FieldsFunc(strings.ToLower(at), func(r rune) bool { return r == '/' || r == '\\' })
}

func (o ownFiles) has(at string) bool {
	parts := pathParts(at)
	if len(parts) == 0 {
		return false
	}
next:
	for _, own := range o[parts[len(parts)-1]] {
		if len(own) > len(parts) {
			continue
		}
		for i := range own {
			if own[len(own)-1-i] != parts[len(parts)-1-i] {
				continue next
			}
		}
		return true
	}
	return false
}

// covers reports whether everything a server has of an item are such files.
func (o ownFiles) covers(item media.Item) bool {
	if len(o) == 0 {
		return false
	}
	if item.Type != media.Series {
		return item.Path != "" && o.has(item.Path)
	}
	found := false
	for _, ep := range item.Episodes {
		if ep.Path == "" {
			continue
		}
		if !o.has(ep.Path) {
			return false
		}
		found = true
	}
	return found
}

// split separates what belongs to titles a person has named from everything else.
func (o ownFiles) split(items []media.Item) (rest, own []media.Item) {
	if len(o) == 0 {
		return items, nil
	}
	for _, item := range items {
		if o.covers(item) {
			own = append(own, item)
		} else {
			rest = append(rest, item)
		}
	}
	return rest, own
}

// Own returns what the enabled media servers have of titles TMDB does not know, to watch it
// there.
func Own(ctx context.Context, st *store.Store, settings config.Settings) ([]media.Item, error) {
	_, own, err := saved(ctx, st, settings)
	return own, err
}
