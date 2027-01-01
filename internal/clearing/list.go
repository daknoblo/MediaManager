package clearing

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
)

// Reasons why a title is suggested.
const (
	ReasonSeen      = "seen"      // the person has watched all of it, some time ago
	ReasonNever     = "never"     // the person has never watched it, and it is there for long
	ReasonAbandoned = "abandoned" // the person has begun and not gone on for long
	ReasonBad       = "bad"       // few people or not the person itself like it
	ReasonLarge     = "large"
)

// Reasons lists them in display order.
var Reasons = []string{ReasonSeen, ReasonNever, ReasonAbandoned, ReasonBad, ReasonLarge}

// What counts as a reason.
const (
	seenAfter      = 180 * 24 * time.Hour
	neverAfter     = 365 * 24 * time.Hour
	abandonedAfter = 180 * 24 * time.Hour
	badBelow       = 5.5
	badVotes       = 50
	largeMovie     = 30_000_000_000
	largeSeries    = 150_000_000_000
	// A file that was there when its folder was added says by itself how old it is.
	settling = 7 * 24 * time.Hour
)

// Orders of the list.
const (
	SortSize   = "size"
	SortSeen   = "seen"   // what was watched longest ago first
	SortAdded  = "added"  // what is there for longest first
	SortRating = "rating" // the worst first
	SortName   = "name"
)

// Query selects suggestions.
type Query struct {
	Kind   string // empty for both
	Reason string // one of Reasons, empty for all
	Least  int64  // bytes
	Sort   string
	Kept   bool // what somebody wants to keep instead of suggestions
	Page   int
}

const perPage = 50

// Suggestion is a title that might go, for one person.
type Suggestion struct {
	Target
	Name    string
	Year    int
	Poster  string
	Hidden  bool // only administrators see it
	Files   int
	Bytes   int64
	Since   time.Time // when the newest file came
	Reasons []string
	Seen    string // day the person has last watched it, ISO 8601
	Units   int    // how much of it the person has watched
	Of      int    // of how many episodes, 0 if unknown
	Rating  float64
	Dislike bool // the person has said so
}

// List is one page of suggestions.
type List struct {
	Query Query
	Rows  []Suggestion
	Total int
	Bytes int64 // of all that fit
	Pages int
	// Blind is set if it is not known what the person has watched lately, so that nothing follows
	// from it. Unread is the same for somebody else.
	Blind  bool
	Unread bool
	Spared bool // at least one library is left out
}

// blind says for which titles nothing follows from what the person has not watched: a media
// server the person is linked with has to have them, and it has to have answered lately.
func (s *Service) blind(ctx context.Context, userID int64) (func(key string) bool, bool, error) {
	all := func(string) bool { return true }
	if off, err := s.Store.UserSetting(ctx, userID, store.SettingJellyfin); err != nil {
		return nil, false, err
	} else if off == store.Off {
		return all, true, nil
	}
	links, err := s.Store.ServerLinks(ctx, userID)
	if err != nil {
		return nil, false, err
	}
	fresh := map[string]bool{}
	for _, l := range links {
		for _, src := range s.Config.Get().Sources {
			if src.ID == l.SourceID && src.Enabled && s.Now().Sub(l.SyncedAt) < freshFor {
				fresh[l.SourceID] = true
			}
		}
	}
	if len(fresh) == 0 {
		return all, true, nil
	}
	catalog, err := s.Library.Catalog(ctx)
	if err != nil {
		return nil, false, err
	}
	known := map[string]bool{}
	for _, item := range catalog.Items {
		for _, ref := range item.References {
			if fresh[ref.ID] && !ref.Stale {
				known[item.Key()] = true
			}
		}
	}
	return func(key string) bool { return !known[key] }, false, nil
}

// List suggests titles to a person, each with its reasons. What somebody else still wants is left
// out without a word: that it is missing says no more than that.
func (s *Service) List(ctx context.Context, actor domain.Actor, q Query) (List, error) {
	out := List{Query: q}
	if actor.Type != domain.ActorUser || !actor.Can(domain.LibraryView) {
		return out, domain.ErrForbidden
	}
	now := s.Now()
	files, err := s.Files.Known(ctx, actor)
	if err != nil {
		return out, err
	}
	folders, err := s.Store.Folders(ctx)
	if err != nil {
		return out, err
	}
	spared, err := s.Store.SparedFolders(ctx)
	if err != nil {
		return out, err
	}
	kept, err := s.Store.KeptTitles(ctx)
	if err != nil {
		return out, err
	}
	wanted, err := s.Store.StillWanted(ctx, actor.UserID, now.Add(-lastNight).Format(time.DateOnly))
	if err != nil {
		return out, err
	}
	views, err := s.Store.Viewings(ctx, actor.UserID)
	if err != nil {
		return out, err
	}
	mine, err := s.Store.UserStatuses(ctx, actor.UserID)
	if err != nil {
		return out, err
	}
	ratings, err := s.Store.Ratings(ctx, actor.UserID)
	if err != nil {
		return out, err
	}
	scores, err := s.Store.TitleScores(ctx)
	if err != nil {
		return out, err
	}
	unread, err := s.Store.Unread(ctx, actor.UserID, now.Add(-freshFor))
	if err != nil {
		return out, err
	}
	blind, all, err := s.blind(ctx, actor.UserID)
	if err != nil {
		return out, err
	}
	out.Blind, out.Unread = all, unread > 0
	began := map[int64]time.Time{}
	for _, f := range folders {
		began[f.ID] = f.CreatedAt
		out.Spared = out.Spared || (spared[f.ID] && (!f.AdminOnly || actor.Administrator()))
	}

	index := map[string]int{}
	var rows []Suggestion
	left := map[string]bool{} // has a file in a library that is left out
	for _, f := range files {
		if !f.Match.Assigned() || f.TMDBID == 0 || !f.Role.Library() {
			continue
		}
		key := media.Key(f.TitleKind, f.TMDBID)
		left[key] = left[key] || spared[f.FolderID]
		i, ok := index[key]
		if !ok {
			i = len(rows)
			index[key] = i
			rows = append(rows, Suggestion{Target: Target{f.TitleKind, f.TMDBID, media.AllOf}, Name: f.TitleName, Year: f.TitleYear, Poster: f.Poster, Hidden: true})
		}
		v := &rows[i]
		v.Files++
		v.Bytes += f.Size
		v.Hidden = v.Hidden && f.AdminOnly
		if at := since(f, began[f.FolderID]); at.After(v.Since) {
			v.Since = at
		}
	}
	rows = slices.DeleteFunc(rows, func(v Suggestion) bool {
		key := v.Key()
		if kept[key] != q.Kept || (q.Kind != "" && v.Kind != q.Kind) || v.Bytes < q.Least {
			return true
		}
		status := mine[key]
		return !q.Kept && (left[key] || wanted[key] || status == domain.StatusPlanned || status == domain.StatusWatching || ratings[key] > 0 || scores[key].Monitored)
	})
	for i := range rows {
		v := &rows[i]
		key := v.Key()
		v.Rating, v.Dislike = scores[key].Rating, ratings[key] < 0
		if scores[key].Votes < badVotes {
			v.Rating = 0 // says nothing
		}
		view := views[key]
		v.Seen, v.Units, v.Of = view.Last, view.Units, view.Released
		v.Reasons = reasons(*v, view, mine[key], blind(key), now)
	}
	if !q.Kept {
		rows = slices.DeleteFunc(rows, func(v Suggestion) bool {
			return len(v.Reasons) == 0 || (q.Reason != "" && !slices.Contains(v.Reasons, q.Reason))
		})
	}
	order(rows, &q)
	for _, v := range rows {
		out.Bytes += v.Bytes
	}
	out.Total, out.Pages = len(rows), max(1, (len(rows)+perPage-1)/perPage)
	q.Page = max(1, min(q.Page, out.Pages))
	out.Query = q
	from := (q.Page - 1) * perPage
	out.Rows = rows[from:min(len(rows), from+perPage)]
	return out, nil
}

// since is when a file came. What was there before its folder was added is as old as it says
// itself.
func since(f *domain.File, folder time.Time) time.Time {
	if f.FirstSeen.Before(folder.Add(settling)) && f.ModTime.Before(f.FirstSeen) {
		return f.ModTime
	}
	return f.FirstSeen
}

// reasons says why a title might go. Without what the person has watched only the title itself
// counts.
func reasons(v Suggestion, view store.Viewing, status domain.WatchStatus, blind bool, now time.Time) []string {
	var out []string
	ago := func(d time.Duration) bool { return view.Last != "" && view.Last < now.Add(-d).Format(time.DateOnly) }
	whole := view.Units > 0 && (v.Kind == media.MediaMovie || status == domain.StatusWatched || (view.Released > 0 && view.Units >= view.Released))
	switch {
	case whole && ago(seenAfter):
		out = append(out, ReasonSeen)
	case view.Units == 0 && status == "" && !blind && !v.Since.IsZero() && now.Sub(v.Since) > neverAfter:
		out = append(out, ReasonNever)
	}
	if status == domain.StatusDropped || (view.Units > 0 && !whole && view.Released > 0 && !blind && ago(abandonedAfter)) {
		out = append(out, ReasonAbandoned)
	}
	if v.Dislike || (v.Rating > 0 && v.Rating < badBelow) {
		out = append(out, ReasonBad)
	}
	if (v.Kind == media.MediaMovie && v.Bytes >= largeMovie) || (v.Kind == media.MediaSeries && v.Bytes >= largeSeries) {
		out = append(out, ReasonLarge)
	}
	return out
}

func order(rows []Suggestion, q *Query) {
	last := func(text string) string { return cmp.Or(text, "9999") } // what is not known comes last
	by := func(a, b Suggestion) int { return cmp.Compare(b.Bytes, a.Bytes) }
	switch q.Sort {
	case SortSeen:
		by = func(a, b Suggestion) int { return strings.Compare(last(a.Seen), last(b.Seen)) }
	case SortAdded:
		by = func(a, b Suggestion) int { return a.Since.Compare(b.Since) }
	case SortRating:
		by = func(a, b Suggestion) int {
			return cmp.Or(cmp.Compare(cmp.Or(a.Rating, 99), cmp.Or(b.Rating, 99)))
		}
	case SortName:
		by = func(a, b Suggestion) int { return 0 }
	default:
		q.Sort = SortSize
	}
	slices.SortStableFunc(rows, func(a, b Suggestion) int {
		return cmp.Or(by(a, b), strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(a.TMDBID, b.TMDBID))
	})
}

// Keep has titles never suggested again, to nobody, or takes that back.
func (s *Service) Keep(ctx context.Context, actor domain.Actor, targets []Target, keep bool) error {
	if actor.Type != domain.ActorUser || !actor.Can(domain.Delete) || !actor.Can(domain.LibraryView) {
		return domain.ErrForbidden
	}
	if len(targets) == 0 || len(targets) > perPage {
		return ErrInvalid
	}
	files, err := s.Files.Known(ctx, actor)
	if err != nil {
		return err
	}
	for _, t := range targets {
		if err := t.check(); err != nil || t.Season != media.AllOf {
			return ErrInvalid
		}
		if !slices.ContainsFunc(files, func(f *domain.File) bool { return f.TitleKind == t.Kind && f.TMDBID == t.TMDBID && f.Match.Assigned() }) {
			return domain.ErrNotFound
		}
	}
	for _, t := range targets {
		if err := s.Store.KeepTitle(ctx, actor.UserID, t.Kind, t.TMDBID, keep); err != nil {
			return err
		}
	}
	return nil
}

// Kept reports whether a title is never suggested.
func (s *Service) Kept(ctx context.Context, kind string, id int64) (bool, error) {
	kept, err := s.Store.KeptTitles(ctx)
	return kept[media.Key(kind, id)], err
}

// Spare has nothing in a library suggested, or takes that back.
func (s *Service) Spare(ctx context.Context, actor domain.Actor, folder int64, spare bool) error {
	if !actor.Administrator() || actor.Type == domain.ActorAgent {
		return domain.ErrForbidden
	}
	return s.Store.SpareFolder(ctx, folder, spare)
}
