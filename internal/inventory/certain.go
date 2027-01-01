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
// names of the title.
func (s *Service) Certain(ctx context.Context, f *domain.File, names []string) bool {
	if !f.Match.Assigned() || naming.Misplaced(f) || Foreign(f) || f.Unsure {
		return false
	}
	if f.Match == domain.FileManual || (f.Name.TMDBID > 0 && f.Name.TMDBID == f.TMDBID) {
		return true
	}
	if f.Name.TMDBID > 0 {
		return false
	}
	names = append([]string{f.TitleName, f.TitleOriginal}, names...)
	called := ""
	for _, name := range []string{f.Name.Title, f.Name.AltTitle} {
		if name != "" && slices.ContainsFunc(names, func(n string) bool { return n != "" && naming.Same(n, name) }) {
			called = name
			break
		}
	}
	if called == "" {
		return false
	}
	if media.Own(f.TMDBID) {
		return true // nobody else knows this title
	}
	year := 0
	for _, y := range []int{f.Name.Year, f.Name.AltYear, f.Name.OwnYear, f.Name.AboveYear} {
		if y > 0 && f.TitleYear > 0 && y >= f.TitleYear-1 && y <= f.TitleYear+1 {
			year = y
			break
		}
	}
	if year == 0 && f.TitleKind == media.MediaMovie {
		return false // movies are made again under the same name
	}
	return s.only(ctx, f.TitleKind, f.TMDBID, called, year)
}

// only reports whether TMDB knows exactly one title of this name and year, and that it is this
// one. Without an answer nothing is certain.
func (s *Service) only(ctx context.Context, kind string, id int64, name string, year int) bool {
	key := kind + "\x00" + strconv.FormatInt(id, 10) + "\x00" + naming.Key(name) + "\x00" + strconv.Itoa(year)
	s.mu.Lock()
	known, there := s.uniques[key]
	s.mu.Unlock()
	if there && s.now().Sub(known.at) < uniqueFor {
		return known.ok
	}
	settings := s.cfg.Get()
	if settings.TMDB.APIKey == "" {
		return false
	}
	t, several, err := search(ctx, s.finders(settings), kind, name, year)
	if err != nil {
		return false
	}
	now := unique{ok: t != nil && !several && t.TMDBID == id, at: s.now()}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.uniques == nil || len(s.uniques) > 20_000 {
		s.uniques = map[string]unique{}
	}
	s.uniques[key] = now
	return now.ok
}
