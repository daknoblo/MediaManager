package sorting

import (
	"context"
	"encoding/json"
	"path"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/store"
)

// nearbyFor is how long a file is looked for in directories that have the name of its title.
// After that only a scan of the media folders finds it.
const nearbyFor = 30 * time.Minute

// nearby looks for files other programs have taken out of the download folders in
// directories that are called like their titles. Other programs have their own idea of names,
// and this is much less than reading all media folders again. Every directory is read once.
type nearby struct {
	s       *Service
	folders []domain.Folder
	titles  map[int64][]string // directories of titles by media folder
}

func (n *nearby) find(ctx context.Context, d store.SortDecision) string {
	var about domain.StepNote
	if d.LeftAt.IsZero() || n.s.now().Sub(d.LeftAt) > nearbyFor || json.Unmarshal(d.Title, &about) != nil || about.TMDBID <= 0 {
		return ""
	}
	for _, folder := range n.folders {
		if !folder.Role.Library() {
			continue
		}
		names, known := n.titles[folder.ID]
		if !known {
			// What cannot be read now is found later.
			names, _, _ = n.s.disk.Folders(ctx, folder.Path, mostFolders)
			if n.titles == nil {
				n.titles = map[int64][]string{}
			}
			n.titles[folder.ID] = names
		}
		for _, name := range names {
			title, year := naming.Title(name)
			if (!naming.Same(title, about.Title) && !naming.Same(title, about.Original)) || (year > 0 && about.Year > 0 && year != about.Year) {
				continue
			}
			if found := n.in(ctx, folder.Path+"/"+name, about.Season, d, true); found != "" {
				return found
			}
		}
	}
	return ""
}

func (n *nearby) in(ctx context.Context, dir string, season int, d store.SortDecision, deeper bool) string {
	list, err := n.s.disk.List(ctx, dir)
	if err != nil {
		return ""
	}
	for _, f := range list.Files {
		if f.Size == d.Size && naming.Video(f.Name) && (fileops.Alike(f.Name, path.Base(d.Source)) || f.ModTime.UnixNano() == d.ModTime) {
			return dir + "/" + f.Name
		}
	}
	for _, name := range list.Folders {
		if number, ok := naming.Season(name); deeper && ok && number == season {
			if found := n.in(ctx, dir+"/"+name, season, d, false); found != "" {
				return found
			}
		}
	}
	return ""
}
