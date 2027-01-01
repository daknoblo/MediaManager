package inventory

import (
	"context"
	"slices"
	"strconv"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/naming"
)

// uniqueFor is how long an answer of TMDB counts that only one title has a name.
const uniqueFor = 24 * time.Hour

type unique struct {
	ok bool
	at time.Time
}

// Certain reports whether a file is the title it is assigned to beyond doubt, so that it can be
// deleted together with it. That a media server says so is not enough: it can have taken a
// remake for the original. Either a person has said it, or the number of TMDB is in the name, or
// the file is called like the title, and no other title is called the same. names are further
// names of the title. An error says that TMDB did not answer, so that nobody knows.
func (s *Service) Certain(ctx context.Context, f *domain.File, names []string) (bool, error) {
	if !f.Match.Assigned() || naming.Misplaced(f) || Foreign(f) || f.Unsure {
		return false, nil
	}
	if f.Match == domain.FileManual {
		return true, nil
	}
	own, above := naming.Numbers(f.Path)
	if (own > 0 && own != f.TMDBID) || (above > 0 && above != f.TMDBID) {
		return false, nil
	}
	names = append([]string{f.TitleName, f.TitleOriginal}, names...)
	if f.TitleKind == media.MediaMovie && naming.More(f.Path, f.TitleYear, names...) || f.TitleKind == media.MediaSeries && naming.SeasonOfOther(f.Path) || slices.ContainsFunc(f.Origins, naming.Several) {
		return false, nil
	}
	// The name it has now can come from what it was taken for when it was sorted, so only the
	// first one counts.
	if len(f.Origins) > 0 && !naming.Supports(f.Role, f.Origins[0], f.TMDBID, names...) {
		return false, nil
	}
	if own > 0 {
		return true, nil
	}
	called := ""
	for _, name := range []string{f.Name.Title, f.Name.AltTitle} {
		if name != "" && slices.ContainsFunc(names, func(n string) bool { return n != "" && naming.Same(n, name) }) {
			called = name
			break
		}
	}
	if called == "" {
		return false, nil
	}
	if above > 0 || media.Own(f.TMDBID) {
		return true, nil // or nobody else knows this title
	}
	year := 0
	for _, y := range []int{f.Name.Year, f.Name.AltYear, f.Name.OwnYear, f.Name.AboveYear} {
		if y > 0 && f.TitleYear > 0 && y >= f.TitleYear-1 && y <= f.TitleYear+1 {
			year = y
			break
		}
	}
	if year == 0 && f.TitleKind == media.MediaMovie {
		return false, nil // movies are made again under the same name
	}
	return s.only(ctx, f.TitleKind, f.TMDBID, called, year)
}

// only reports whether TMDB knows exactly one title of this name and year, and that it is this
// one. Without an answer nothing is certain.
func (s *Service) only(ctx context.Context, kind string, id int64, name string, year int) (bool, error) {
	key := kind + "\x00" + strconv.FormatInt(id, 10) + "\x00" + naming.Key(name) + "\x00" + strconv.Itoa(year)
	s.mu.Lock()
	known, there := s.uniques[key]
	s.mu.Unlock()
	if there && s.now().Sub(known.at) < uniqueFor {
		return known.ok, nil
	}
	settings := s.cfg.Get()
	if settings.TMDB.APIKey == "" {
		return false, nil
	}
	same, all, err := everyone(ctx, s.finders(settings), kind, name, year)
	if err != nil {
		return false, err
	}
	now := unique{ok: all && len(same) == 1 && same[id], at: s.now()}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.uniques == nil || len(s.uniques) > 20_000 {
		s.uniques = map[string]unique{}
	}
	s.uniques[key] = now
	return now.ok, nil
}

// everyone returns all titles TMDB calls like this in one of the languages, for a year also
// from the ones next to it, as not everybody counts from the same day. all is false if there are
// more than were read.
func everyone(ctx context.Context, finders []finder, kind, name string, year int) (same map[int64]bool, all bool, err error) {
	typ := media.Movie
	if kind == media.MediaSeries {
		typ = media.Series
	}
	same = map[int64]bool{}
	years := []int{0}
	if year > 0 {
		years = []int{year, year - 1, year + 1}
	}
	for _, y := range years {
		for _, f := range finders {
			results, complete, err := f.SearchAll(ctx, typ, name, y)
			if err != nil || !complete {
				return nil, false, err
			}
			for _, r := range results {
				if r.ID > 0 && (naming.Same(name, r.DisplayTitle()) || naming.Same(name, r.Original())) {
					same[r.ID] = true
				}
			}
		}
	}
	return same, true, nil
}
