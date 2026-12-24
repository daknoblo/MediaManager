package inventory

import (
	"context"
	"strings"

	"github.com/daknoblo/MediaManager/internal/domain"
)

// ServerFolders returns under which paths a media server sees the media folders, by their
// path below the root. It follows from files both know: whatever comes before their common
// part. A folder is left out if they do not agree about it.
func (s *Service) ServerFolders(ctx context.Context, id string) (map[string]string, error) {
	src, ok := s.cfg.Get().Source(id)
	if !ok {
		return nil, domain.ErrNotFound
	}
	saved, err := s.store.SourceSnapshot(ctx, src.ID, src.Fingerprint())
	if err != nil || saved.Snapshot == nil {
		return nil, err
	}
	files, err := s.store.Files(ctx)
	if err != nil {
		return nil, err
	}
	type place struct{ folder, inside string }
	byName := map[string][]place{}
	base := func(at string) string { return at[strings.LastIndexByte(at, '/')+1:] }
	for _, f := range files {
		if f.Role.Library() {
			byName[base(f.Path)] = append(byName[base(f.Path)], place{f.Folder, f.Path})
		}
	}
	votes := map[string]map[string]int{}
	add := func(at string) {
		at = strings.ReplaceAll(at, `\`, "/")
		for _, p := range byName[base(at)] {
			// Only a file in a directory of its own says enough.
			if prefix, ok := strings.CutSuffix(at, "/"+p.inside); ok && strings.Contains(p.inside, "/") {
				if votes[p.folder] == nil {
					votes[p.folder] = map[string]int{}
				}
				votes[p.folder][prefix]++
			}
		}
	}
	for _, item := range saved.Snapshot.Items {
		add(item.Path)
		for _, ep := range item.Episodes {
			add(ep.Path)
		}
	}
	out := map[string]string{}
	for folder, prefixes := range votes {
		if len(prefixes) == 1 {
			for prefix := range prefixes {
				out[folder] = prefix
			}
		}
	}
	return out, nil
}
