package sorting

import (
	"context"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/quality"
	"github.com/daknoblo/MediaManager/internal/store"
)

// Track is how far an entry of a download folder is on its way into the library.
type Track struct {
	Item       int64
	Name       string
	At         string // below the root
	State      string
	Reason     string
	DownloadID int64
	// Title is empty as long as nobody knows it.
	Title    media.Title
	Season   int
	Episodes []int // of one season; empty if there are several
	// Verdict says how the new file compares with what the library has already.
	Verdict string
	// Sorted is set if MediaManager has brought it into the library.
	Sorted bool
	Plan   string // the newest one for the entry
	Stop   string // why that one waits, or what did not work
	// Decided is set if a person has said in preview mode what should happen.
	Decided bool
	Outcome string // where it ended up if something else took it, see compare.go
	Changed time.Time
}

// Known reports whether the title of the entry is known.
func (t Track) Known() bool { return t.Title.TMDBID > 0 }

// Arrived reports whether what was in the entry is in the library now.
func (t Track) Arrived() bool {
	return t.State == StateDone || t.Sorted || (t.State == StateGone && slices.Contains([]string{OutcomeSame, OutcomeName, OutcomeTitle, OutcomeOther, OutcomeFolder, OutcomeKept}, t.Outcome))
}

// Scope is the part of the title the entry has.
func (t Track) Scope() domain.Scope {
	switch {
	case t.Title.Kind != media.MediaSeries || len(t.Episodes) == 0:
		return domain.Scope{}
	case len(t.Episodes) == 1:
		return domain.Scope{Season: t.Season, Episode: t.Episodes[0]}
	default:
		return domain.Scope{Season: t.Season}
	}
}

// Tracks are the entries of the download folders somebody may know about.
type Tracks struct {
	List    []Track
	Preview string // why files are only shown where they would go
	Auto    bool   // what is certain is sorted without asking
	Folders []string
	Problem string // why one of these folders cannot be read
	// ReadAt is since when all folders of the library have been read, zero if one never was.
	ReadAt time.Time
}

// Watched reports whether a place below the root is looked at.
func (t Tracks) Watched(at string) bool {
	return slices.ContainsFunc(t.Folders, func(f string) bool { return strings.HasPrefix(strings.ToLower(at), strings.ToLower(f)+"/") })
}

// TrackedFor is how long entries that are over are still told about.
const TrackedFor = 30 * 24 * time.Hour

// parsed keeps the reading of a proposal, which is large and hardly ever changes.
type parsed struct {
	at time.Time
	p  Proposal
}

func (s *Service) proposal(item *store.IntakeItem) Proposal {
	s.mu.Lock()
	defer s.mu.Unlock()
	if known, ok := s.parsed[item.ID]; ok && known.at.Equal(item.UpdatedAt) {
		return known.p
	}
	if s.parsed == nil || len(s.parsed) > 5000 {
		s.parsed = map[int64]parsed{}
	}
	p := proposalOf(item)
	s.parsed[item.ID] = parsed{item.UpdatedAt, p}
	return p
}

// Tracks returns how far the entries of the download folders are.
func (s *Service) Tracks(ctx context.Context, actor domain.Actor) (Tracks, error) {
	if !actor.Can(domain.LibraryView) {
		return Tracks{}, domain.ErrForbidden
	}
	out := Tracks{Preview: s.Preview(ctx)}
	settings, err := s.Settings(ctx)
	if err != nil {
		return out, err
	}
	out.Auto = settings.Auto
	folders, err := s.store.Folders(ctx)
	if err != nil {
		return out, err
	}
	library := 0
	s.mu.Lock()
	for _, f := range folders {
		if f.AdminOnly && !actor.Administrator() {
			continue
		}
		switch {
		case f.Role == domain.RoleDownload:
			out.Folders = append(out.Folders, f.Path)
			if out.Problem == "" {
				out.Problem = s.problems[f.ID]
			}
		case f.Role.Library():
			if library++; library == 1 || f.ScannedAt.Before(out.ReadAt) {
				out.ReadAt = f.ScannedAt
			}
		}
	}
	s.mu.Unlock()
	items, err := s.store.RecentIntake(ctx, s.now().Add(-TrackedFor))
	if err != nil || len(items) == 0 {
		return out, err
	}
	hidden, err := s.sight(ctx)
	if err != nil {
		return out, err
	}
	plans, err := s.store.PlanEnds(ctx, domain.PlanSort)
	if err != nil {
		return out, err
	}
	var asked []string
	for i := range items {
		item := &items[i]
		p := s.proposal(item)
		if !hidden.sees(actor, item, p) {
			continue
		}
		t := Track{Item: item.ID, Name: item.Name, At: item.Folder + "/" + item.Name, State: item.State, Reason: item.Reason, DownloadID: item.DownloadID, Changed: item.UpdatedAt}
		t.describe(p)
		if t.Sorted = sorted(item); t.Sorted {
			t.Reason = ""
		}
		if plan, ok := plans[ref(item)]; ok {
			t.Plan, t.Stop = plan.ID, plan.Problem
			// What was sorted leaves nothing behind, so the entry is gone as well.
			t.Sorted = t.Sorted || plan.State == domain.PlanDone && (item.State == StateDone || (item.State == StateGone && !plan.At.Before(item.StableSince)))
		}
		if (item.State == StateGone && !t.Sorted) || (out.Preview != "" && (item.State == StateReview || item.State == StateCertain)) {
			asked = append(asked, t.At)
		}
		out.List = append(out.List, t)
	}
	if len(asked) == 0 {
		return out, nil
	}
	decisions, err := s.store.DecisionsAbout(ctx, asked)
	if err != nil {
		return out, err
	}
	paths := map[int64]string{}
	for _, f := range folders {
		paths[f.ID] = f.Path
	}
	of := map[string][]store.SortDecision{}
	for _, d := range decisions {
		if naming.Video(path.Base(d.Source)) && (actor.Administrator() || hidden.decision(d)) {
			at := paths[d.FolderID] + "/" + d.Item
			of[at] = append(of[at], d)
		}
	}
	for i := range out.List {
		t := &out.List[i]
		for _, d := range of[t.At] {
			t.Decided = t.Decided || d.By != ""
			// One file that is still being looked for keeps the whole entry open.
			if t.Outcome == "" || d.Outcome == OutcomeSearching {
				t.Outcome = d.Outcome
			}
		}
	}
	return out, nil
}

// Problems says why download folders somebody may see could not be looked at, by path.
func (s *Service) Problems(ctx context.Context, actor domain.Actor) (map[string]string, error) {
	if !actor.Can(domain.LibraryView) {
		return nil, domain.ErrForbidden
	}
	folders, err := s.store.Folders(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]string{}
	for _, f := range folders {
		if code := s.problems[f.ID]; code != "" && f.Role == domain.RoleDownload && (!f.AdminOnly || actor.Administrator()) {
			out[f.Path] = code
		}
	}
	return out, nil
}

// describe takes over what is known about the videos of an entry.
func (t *Track) describe(p Proposal) {
	var verdicts []string
	var known []*File
	for _, f := range p.videos() {
		if f.Verdict != "" {
			verdicts = append(verdicts, f.Verdict)
		}
		if !f.Known() {
			known = nil
			break
		}
		known = append(known, f)
	}
	t.Verdict = quality.Together(verdicts...)
	if len(known) == 0 {
		return
	}
	first, seasons := known[0], map[int]bool{}
	for _, f := range known {
		if f.TMDBID != first.TMDBID || f.TitleKind != first.TitleKind {
			t.Episodes = nil
			return // a person has to look at it anyway
		}
		seasons[f.Season] = true
		t.Episodes = append(t.Episodes, f.Episodes...)
	}
	t.Season = first.Season
	if len(seasons) > 1 {
		t.Season, t.Episodes = 0, nil
	}
	slices.Sort(t.Episodes)
	t.Episodes = slices.Compact(t.Episodes)
	t.Title = media.Title{Kind: first.TitleKind, TMDBID: first.TMDBID, Name: first.Title, OriginalName: first.Original, Year: first.Year, Poster: first.Poster, Runtime: first.Runtime}
}

// decision reports whether everybody who may view the library can know about a decision.
func (h sight) decision(d store.SortDecision) bool {
	return !d.Concealed && h.place(d.Source, d.DecidedAt, d.DecidedAt) && !h.folders.Inside(d.Target) && !h.folders.Inside(d.Found)
}
