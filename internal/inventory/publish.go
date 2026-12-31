package inventory

import (
	"cmp"
	"context"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

// publish passes the titles in the media folders on to everything that asks what
// the library has: lists, gaps, suggestions and wishes. The media folders count
// like another media server there, so both cannot contradict each other.
//
// Only what everybody may know is published: folders for administrators and for
// other files are left out, and so are downloads, which are not sorted yet.
//
// Once a folder is hidden this must not fail to happen, so it does not depend on
// whether somebody still waits for the answer.
func (s *Service) publish(ctx context.Context) error {
	ctx, cancel := settled(ctx)
	defer cancel()
	s.publishing.Lock()
	defer s.publishing.Unlock()
	folders, err := s.store.Folders(ctx)
	if err != nil {
		return err
	}
	files, err := s.current(ctx)
	if err != nil {
		return err
	}
	snapshot := media.Snapshot{Items: []media.Item{}, Libraries: []media.Library{}}
	stale := map[int64]bool{}
	for _, f := range folders {
		if f.Role.Library() && !f.AdminOnly {
			snapshot.Libraries = append(snapshot.Libraries, media.Library{ID: libraryID(f.ID), Name: f.Path, Type: string(f.Role)})
			stale[f.ID] = f.Problem != ""
		}
	}
	index := map[string]int{}
	episodes := map[string]map[[2]int]bool{}
	for _, f := range files {
		if !f.Match.Assigned() || !f.Name.Kind.Main() || !f.Role.Library() || f.AdminOnly || f.TMDBID <= 0 {
			continue
		}
		key := media.Key(f.TitleKind, f.TMDBID)
		at, ok := index[key]
		if !ok {
			at = len(snapshot.Items)
			index[key] = at
			episodes[key] = map[[2]int]bool{}
			kind := media.Movie
			if f.TitleKind == media.MediaSeries {
				kind = media.Series
			}
			snapshot.Items = append(snapshot.Items, media.Item{ID: media.Qualify(media.Disk, key), Name: f.TitleName, Type: kind, ProductionYear: f.TitleYear,
				ProviderIDs: map[string]string{"Tmdb": strconv.FormatInt(f.TMDBID, 10)}})
		}
		item := &snapshot.Items[at]
		if !slices.ContainsFunc(item.References, func(r media.Reference) bool { return r.LibraryID == libraryID(f.FolderID) }) {
			item.References = append(item.References, media.Reference{ID: media.Disk, Type: media.Disk, Name: media.Disk, LibraryID: libraryID(f.FolderID), LibraryName: f.Folder, ItemID: key, Stale: stale[f.FolderID],
				URL: media.TitlePath(f.TitleKind, f.TMDBID)})
		}
		if item.Type != media.Series {
			continue
		}
		for _, number := range f.Episodes {
			if number > 0 && !episodes[key][[2]int{f.Season, number}] {
				episodes[key][[2]int{f.Season, number}] = true
				season := f.Season
				item.Episodes = append(item.Episodes, media.Item{Type: "Episode", ParentIndexNumber: &season, IndexNumber: &number})
			}
		}
	}
	slices.SortFunc(snapshot.Items, func(a, b media.Item) int { return cmp.Compare(a.ID, b.ID) })
	for i := range snapshot.Items {
		slices.SortFunc(snapshot.Items[i].Episodes, func(a, b media.Item) int {
			return cmp.Or(cmp.Compare(*a.ParentIndexNumber, *b.ParentIndexNumber), cmp.Compare(*a.IndexNumber, *b.IndexNumber))
		})
	}
	// Titles TMDB does not know are not published. But what media servers take them for does
	// not count any more, and that changes gaps as well.
	renamed, err := s.store.NoteOwnFiles(ctx)
	if err != nil {
		return err
	}
	saved, err := s.store.SourceSnapshot(ctx, media.Disk, media.Disk)
	if err != nil {
		return err
	}
	// Without a change nothing has to be compared again.
	if (saved.Snapshot == nil && len(snapshot.Libraries) == 0) || (saved.Snapshot != nil && reflect.DeepEqual(*saved.Snapshot, snapshot)) {
		if renamed && s.changed != nil {
			s.changed()
		}
		return nil
	}
	if err := s.store.SaveSourceAttempt(ctx, media.Disk, media.Disk, &snapshot, ""); err != nil {
		return err
	}
	if s.changed != nil {
		s.changed()
	}
	return nil
}

// Refresh publishes what an earlier process may have left undone. If that is not
// possible, nothing about the media folders stays published.
func (s *Service) Refresh(ctx context.Context) error {
	err := s.publish(ctx)
	if err != nil {
		err = errors.Join(err, s.store.SaveSourceAttempt(ctx, media.Disk, media.Disk, &media.Snapshot{Items: []media.Item{}, Libraries: []media.Library{}}, ""))
	}
	return err
}

// settled returns a context for what has to follow a stored change.
func settled(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
}

func libraryID(folder int64) string {
	return media.Qualify(media.Disk, strconv.FormatInt(folder, 10))
}

// logFor returns the log for messages about a folder. Those only administrators may
// see are not mentioned.
func (s *Service) logFor(f domain.Folder) logger {
	if f.AdminOnly || f.Role == domain.RoleOther {
		return silent{}
	}
	return s.log
}

type logger interface {
	Info(msg string, args ...any)
	Warn(msg string, args ...any)
}

type silent struct{}

func (silent) Info(string, ...any) {}
func (silent) Warn(string, ...any) {}
