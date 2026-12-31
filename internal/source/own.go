package source

import (
	"context"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
)

// ownFiles are files a person has given a title TMDB does not know. Whatever a media server
// takes them for is wrong, so that it neither counts as there nor has gaps.
type ownFiles struct {
	byName  map[string][]ownFile
	folders map[string]bool // names of all media folders
}

type ownFile struct {
	parts []string // from the media folder on
	// strict is set if the name of the media folder has to be the same as well. Servers can call
	// it something else, so what is below it is enough as long as nothing else can be meant.
	strict bool
}

func ownFilesOf(ctx context.Context, st *store.Store) (ownFiles, error) {
	o := ownFiles{}
	list, err := st.OwnFiles(ctx)
	if err != nil || len(list) == 0 {
		return o, err
	}
	folders, err := st.Folders(ctx)
	if err != nil {
		return o, err
	}
	names := make([]string, 0, len(folders))
	for _, f := range folders {
		names = append(names, f.Path)
	}
	return newOwnFiles(list, names), nil
}

func newOwnFiles(list []store.OwnFile, folders []string) ownFiles {
	o := ownFiles{map[string][]ownFile{}, map[string]bool{}}
	for _, f := range folders {
		if parts := pathParts(f); len(parts) > 0 {
			o.folders[parts[len(parts)-1]] = true
		}
	}
	for _, f := range list {
		folder, below := pathParts(f.Folder), pathParts(f.Path)
		if len(below) == 0 {
			continue
		}
		parts := append(slices.Clone(folder[max(0, len(folder)-1):]), below...)
		name := below[len(below)-1]
		o.byName[name] = append(o.byName[name], ownFile{parts, len(below) == 1 || f.Twin})
	}
	return o
}

func pathParts(at string) []string {
	return strings.FieldsFunc(strings.ToLower(norm.NFC.String(at)), func(r rune) bool { return r == '/' || r == '\\' })
}

// ends reports whether a path ends with these parts.
func ends(at, with []string) bool {
	return len(at) >= len(with) && slices.Equal(at[len(at)-len(with):], with)
}

// learn finds out from its items which media folders a server calls by the same name. For those, and wherever
// it has two files at the same place below different ones, the name has to be right.
func (o ownFiles) learn(items []media.Item) ownFiles {
	byName := make(map[string][]ownFile, len(o.byName))
	for name, list := range o.byName {
		byName[name] = slices.Clone(list) // the next server may call them something else
	}
	o.byName = byName
	known := map[string]bool{}
	places := map[*ownFile]string{}
	look := func(at string) {
		parts := pathParts(at)
		if len(parts) == 0 {
			return
		}
		for _, p := range parts[:len(parts)-1] {
			if o.folders[p] {
				known[p] = true
			}
		}
		list := o.byName[parts[len(parts)-1]]
		for i := range list {
			f := &list[i]
			if !ends(parts, f.parts[1:]) {
				continue
			}
			above := strings.Join(parts[:len(parts)-len(f.parts)+1], "/")
			if other, ok := places[f]; ok && other != above {
				f.strict = true
			}
			places[f] = above
		}
	}
	for _, item := range items {
		if item.Type != media.Series {
			look(item.Path)
		}
		for _, ep := range item.Episodes {
			look(ep.Path)
		}
	}
	for _, list := range o.byName {
		for i := range list {
			list[i].strict = list[i].strict || known[list[i].parts[0]]
		}
	}
	return o
}

func (o ownFiles) has(at string) bool {
	parts := pathParts(at)
	return len(parts) > 0 && slices.ContainsFunc(o.byName[parts[len(parts)-1]], func(f ownFile) bool {
		if ends(parts, f.parts) {
			return true
		}
		n := len(parts) - len(f.parts)
		return !f.strict && ends(parts, f.parts[1:]) && (n < 0 || !o.folders[parts[n]])
	})
}

// split separates what belongs to titles a person has named from everything else. A server can
// also have put such a file among the episodes of a real series.
func (o ownFiles) split(items []media.Item) (rest, own []media.Item) {
	if len(o.byName) == 0 {
		return items, nil
	}
	o = o.learn(items)
	for _, item := range items {
		if item.Type != media.Series {
			if item.Path != "" && o.has(item.Path) {
				own = append(own, item)
			} else {
				rest = append(rest, item)
			}
			continue
		}
		var theirs, ours []media.Item
		for _, ep := range item.Episodes {
			if ep.Path != "" && o.has(ep.Path) {
				ours = append(ours, ep)
			} else {
				theirs = append(theirs, ep)
			}
		}
		if len(ours) > 0 {
			named := item
			named.Episodes = ours
			own = append(own, named)
		}
		if len(ours) == 0 || len(theirs) > 0 {
			if len(ours) > 0 {
				item.Episodes = theirs
			}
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
