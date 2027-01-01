// Package clearing deletes whole titles and says which ones might go. It decides what belongs to
// a title and what has to stay, and has internal/fileops show, confirm and carry out the plan.
// It deletes nothing itself, and nothing ever begins without a person who has seen the plan.
//
// What somebody has watched is private. Others only learn that somebody still wants a title,
// never who, why or how many.
package clearing

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/disk"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/sorting"
	"github.com/daknoblo/MediaManager/internal/store"
)

// Reasons a request is refused.
var (
	ErrInvalid = errors.New("invalid value")
	// ErrNothing reports a title without a file that certainly belongs to it.
	ErrNothing = errors.New("no file certainly belongs to the title")
	// ErrTooMany reports more titles or files than one plan can have.
	ErrTooMany = errors.New("too much for one plan")
	// ErrSlow reports that TMDB did not say, or not in time, whether the names are unique. What it
	// has answered is known the next time.
	ErrSlow = errors.New("TMDB does not answer")
	// ErrUnread reports a library that was not read completely the last time.
	ErrUnread = errors.New("the library was not read completely")
	// ErrPhrase reports that something else was typed than what was asked for.
	ErrPhrase = errors.New("the typed text is different")
	// ErrChanged reports files that are different from what was shown.
	ErrChanged = errors.New("the files have changed")
	// ErrBusy reports a download, a scan or another change that concerns the title.
	ErrBusy = fileops.ErrBusy
)

// MostTitles is how many titles one plan can have.
const MostTitles = 20

const (
	mostSteps = 1500
	// From then on a season or a movie has to be confirmed by typing as well.
	typedFiles = 10
	typedBytes = 100_000_000_000
	mostLeft   = 200 // are named
)

// Target is a title or one of its seasons.
type Target struct {
	Kind   string `json:"kind"`
	TMDBID int64  `json:"tmdbId"` // negative for titles TMDB does not know
	Season int    `json:"season"` // media.AllOf for everything
}

// String is the form used in pages, see ParseTarget.
func (t Target) String() string {
	out := t.Kind + ":" + strconv.FormatInt(t.TMDBID, 10)
	if t.Season != media.AllOf {
		out += ":" + strconv.Itoa(t.Season)
	}
	return out
}

// ParseTarget reads what String has written.
func ParseTarget(text string) (Target, error) {
	parts := strings.Split(text, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return Target{}, ErrInvalid
	}
	t := Target{Kind: parts[0], Season: media.AllOf}
	var err error
	if t.TMDBID, err = strconv.ParseInt(parts[1], 10, 64); err != nil {
		return Target{}, ErrInvalid
	}
	if len(parts) == 3 {
		if t.Season, err = strconv.Atoi(parts[2]); err != nil || t.Season < 0 || t.Season > 9999 {
			return Target{}, ErrInvalid
		}
	}
	return t, t.check()
}

func (t Target) check() error {
	if (t.Kind != media.MediaMovie && t.Kind != media.MediaSeries) || t.TMDBID == 0 || (t.Kind == media.MediaMovie && t.Season != media.AllOf) || t.Season < media.AllOf {
		return ErrInvalid
	}
	return nil
}

// Key is that of the title.
func (t Target) Key() string { return media.Key(t.Kind, t.TMDBID) }

// Title is a title of a plan.
type Title struct {
	Target
	Name   string `json:"name"`
	Year   int    `json:"year,omitempty"`
	Videos int    `json:"videos"`
	Files  int    `json:"files"` // with what belongs to them
	Bytes  int64  `json:"bytes"`
	// Warnings are reasons to think twice, see the constants.
	Warnings []string `json:"warnings,omitempty"`
	// Hidable is set if it can be hidden among the gaps, and Hid if this plan has done that.
	Hidable bool `json:"hidable,omitempty"`
	Hid     bool `json:"hid,omitempty"`
}

// Warnings about a title.
const (
	WarnWanted   = "wanted"   // somebody else still wants it
	WarnMine     = "mine"     // it is on the own list
	WarnOpen     = "open"     // there is a wish nobody has decided about
	WarnApproved = "approved" // an approved wish gets it searched for again
	WarnTracked  = "tracked"  // it is on the shared list of wanted titles
	WarnKept     = "kept"     // somebody said that it stays
)

// Reasons why something stays although it has to do with the title.
const (
	LeftUnsure      = "unsure"      // it is not certain that it is this title
	LeftUnconfirmed = "unconfirmed" // the last scan could not tell whether it is there
	LeftShared      = "shared"      // it has episodes of another season as well
	LeftDownload    = "download"    // it is not sorted yet
	LeftTwice       = "twice"       // another file has nearly the same name
	LeftOther       = "other"       // it belongs to something else
	LeftUnknown     = "unknown"     // nobody knows what it belongs to
	LeftUnread      = "unread"      // the directory could not be read
)

// Left is something that stays.
type Left struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
	File   int64  `json:"file,omitempty"` // in the inventory
}

// Removal is what a plan is about besides its steps.
type Removal struct {
	Titles []Title `json:"titles"`
	Left   []Left  `json:"left,omitempty"`
	More   int     `json:"more,omitempty"` // left files that are not named
	// Phrase has to be typed to confirm the plan. It is empty if a click is enough.
	Phrase string `json:"phrase,omitempty"`
	// Unread is set if nobody knows for some accounts what they have watched lately.
	Unread bool `json:"unread,omitempty"`
}

func (r *Removal) leave(path, reason string, file int64) {
	if slices.ContainsFunc(r.Left, func(l Left) bool { return l.Path == path }) {
		return
	}
	if len(r.Left) >= mostLeft {
		r.More++
		return
	}
	r.Left = append(r.Left, Left{Path: path, Reason: reason, File: file})
}

// Parts are the services this one builds on.
type Parts struct {
	Config      *config.Manager
	Store       *store.Store
	Disk        *disk.Disk
	Files       *inventory.Service
	Library     *library.Service
	Changes     *fileops.Files
	Acquisition interface {
		Trail(ctx context.Context, actor domain.Actor, kind string, id int64) (acquisition.Trail, error)
	}
	Sorting interface {
		Tracks(ctx context.Context, actor domain.Actor) (sorting.Tracks, error)
	}
	Log *slog.Logger
	Now func() time.Time // time.Now if empty
}

// Service deletes titles and suggests some.
type Service struct {
	Parts
	confirming sync.Mutex // so that only one of two clicks hides the titles
}

// New builds the service and has it asked before anything of a title goes.
func New(p Parts) *Service {
	if p.Log == nil {
		p.Log = slog.Default()
	}
	if p.Now == nil {
		p.Now = time.Now
	}
	s := &Service{Parts: p}
	p.Changes.GuardTitles(s.guard)
	p.Changes.OnEnd(s.ended)
	return s
}

// Shown returns what a plan for whole titles is about, for somebody who may see the plan. What
// stays is only named to those who were shown it or may see everything.
func (s *Service) Shown(ctx context.Context, actor domain.Actor, p domain.Plan) (Removal, error) {
	out, err := s.Removal(ctx, p.ID)
	if err != nil || actor.Administrator() {
		return out, err
	}
	if p.ActorType != actor.Type || p.UserID != actor.UserID {
		out.Left, out.More = nil, 0
		return out, nil
	}
	folders, err := s.Store.Folders(ctx)
	if err != nil {
		return Removal{}, err
	}
	// The person can have been an administrator, or a folder can be hidden since.
	out.Left = slices.DeleteFunc(out.Left, func(l Left) bool {
		return !slices.ContainsFunc(folders, func(f domain.Folder) bool { return !f.AdminOnly && strings.HasPrefix(l.Path, f.Path+"/") }) || l.Reason == LeftDownload
	})
	return out, nil
}

// Removal returns what a plan for whole titles is about, with everything that was known.
func (s *Service) Removal(ctx context.Context, plan string) (Removal, error) {
	var out Removal
	raw, err := s.Store.TitleRemoval(ctx, plan)
	if err == nil {
		err = json.Unmarshal(raw, &out)
	}
	return out, err
}

func (s *Service) save(ctx context.Context, plan string, r Removal) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return s.Store.SaveTitleRemoval(ctx, plan, raw)
}

// Preview shows what deleting titles would do. Nothing is deleted before somebody confirms it.
func (s *Service) Preview(ctx context.Context, actor domain.Actor, targets []Target) (domain.Plan, string, error) {
	if _, err := s.Changes.Decide(ctx, actor, fileops.DeleteTitle); err != nil {
		return domain.Plan{}, "", err
	}
	targets, err := distinct(targets)
	if err != nil {
		return domain.Plan{}, "", err
	}
	// Somebody waits for the page, and TMDB is asked only so often.
	asking, stop := context.WithTimeout(ctx, 40*time.Second)
	defer stop()
	c, err := s.collect(asking, actor, targets)
	if asking.Err() != nil && ctx.Err() == nil {
		return domain.Plan{}, "", ErrSlow
	}
	if err != nil {
		return domain.Plan{}, "", err
	}
	steps := c.steps()
	if len(steps) > mostSteps {
		return domain.Plan{}, "", ErrTooMany
	}
	if err := s.busy(ctx, targets, steps, ""); err != nil {
		return domain.Plan{}, "", err
	}
	if err := s.warn(ctx, actor, &c.removal); err != nil {
		return domain.Plan{}, "", err
	}
	p, reason, err := s.Changes.Propose(ctx, actor, domain.PlanTitles, "", steps)
	if errors.Is(err, fileops.ErrStale) {
		return p, "", ErrChanged
	}
	if err != nil {
		return p, "", err
	}
	return p, reason, s.save(ctx, p.ID, c.removal)
}

// distinct checks what somebody has chosen. A season goes together with its series.
func distinct(targets []Target) ([]Target, error) {
	var out []Target
	for _, t := range targets {
		if err := t.check(); err != nil {
			return nil, err
		}
		whole := Target{t.Kind, t.TMDBID, media.AllOf}
		if slices.Contains(out, t) || (t != whole && slices.Contains(targets, whole)) {
			continue
		}
		out = append(out, t)
	}
	switch {
	case len(out) == 0:
		return nil, ErrInvalid
	case len(out) > MostTitles:
		return nil, ErrTooMany
	}
	return out, nil
}

// Confirm starts a plan somebody was shown, if they have typed what was asked for. hide says
// whether the titles are not to count as a gap afterwards, with a note why.
func (s *Service) Confirm(ctx context.Context, actor domain.Actor, id, typed, note string, hide bool) (reason string, err error) {
	s.confirming.Lock()
	defer s.confirming.Unlock()
	shown, err := s.Changes.Decide(ctx, actor, fileops.DeleteTitle)
	if err != nil {
		return "", err
	}
	p, err := s.Changes.Plan(ctx, actor, id) // only the one who has made it sees an open plan
	if err != nil {
		return "", err
	}
	if p.Kind != domain.PlanTitles {
		return "", domain.ErrNotFound
	}
	r, err := s.Removal(ctx, id)
	if err != nil {
		return "", err
	}
	if r.Phrase != "" && !samePhrase(r.Phrase, typed) {
		return "", ErrPhrase
	}
	if p.State != domain.PlanOpen {
		return "", ErrChanged
	}
	// Before the first file is gone, or it would be looked for in between.
	var hid []Title
	if hide && shown == "" {
		if hid, err = s.hide(ctx, actor.UserID, id, &r, note); err != nil {
			return "", err
		}
	}
	if _, reason, err = s.Changes.ConfirmTitles(ctx, actor, id); err != nil || reason != "" {
		if len(hid) > 0 {
			s.undo(context.WithoutCancel(ctx), id, r, hid)
		}
	}
	if errors.Is(err, fileops.ErrStale) {
		return "", ErrChanged
	}
	return reason, err
}

// samePhrase forgives spaces and capitals, but nothing else.
func samePhrase(want, typed string) bool {
	return fileops.Alike(strings.Join(strings.Fields(want), " "), strings.Join(strings.Fields(typed), " "))
}

// guard derives a plan anew, before it is confirmed and before it begins or goes on. Only what
// would be in it again may go.
func (s *Service) guard(ctx context.Context, actor domain.Actor, p domain.Plan) (string, error) {
	r, err := s.Removal(ctx, p.ID)
	if errors.Is(err, domain.ErrNotFound) {
		return domain.StopRule, nil
	}
	if err != nil {
		return "", err
	}
	var targets []Target
	for _, t := range r.Titles {
		targets = append(targets, t.Target)
	}
	switch err := s.busy(ctx, targets, p.Steps, p.ID); {
	case errors.Is(err, ErrBusy):
		return domain.StopBusy, nil
	case err != nil:
		return "", err
	}
	again := map[string]domain.Stamp{}
	c, err := s.collect(ctx, actor, targets)
	switch {
	case errors.Is(err, ErrNothing):
		// What is left has to belong to something of the plan that is gone already.
	case ctx.Err() != nil:
		return "", ctx.Err()
	case errors.Is(err, ErrChanged), errors.Is(err, ErrSlow):
		return domain.StopChanged, nil
	case errors.Is(err, ErrBusy):
		return domain.StopBusy, nil
	case errors.Is(err, ErrUnread), errors.Is(err, domain.ErrForbidden):
		return domain.StopPlace, nil
	case err != nil:
		return "", err
	default:
		for _, v := range c.steps() {
			if v.Kind == domain.StepDelete {
				again[v.Source] = v.Stamp
			}
		}
	}
	for _, v := range p.Steps {
		if v.Kind != domain.StepDelete || v.State != domain.StepPlanned {
			continue
		}
		stamp, there := again[v.Source]
		switch {
		case there && stamp.Size == v.Stamp.Size && stamp.ModTime == v.Stamp.ModTime:
		case !there && v.Needs >= 0 && v.Needs < len(p.Steps) && p.Steps[v.Needs].State == domain.StepDone:
			// Its video is gone since this plan has deleted it. fileops compares name and place.
		default:
			return domain.StopChanged, nil
		}
	}
	return "", nil
}
