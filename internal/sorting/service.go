// Package sorting brings finished downloads into the library. It watches the download
// folders, waits until an entry is complete, finds out what is in it and where it
// belongs, and then either puts it before a person or, if that is switched on and
// everything is certain, has it sorted.
//
// It changes no file itself: every change is a plan of internal/fileops. Folders can be
// visible to administrators only, so every question names who asks.
package sorting

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/ai"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/disk"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/tasks"
	"github.com/daknoblo/MediaManager/internal/titles"
)

// Reasons a request is refused.
var (
	// ErrInvalid reports values that make no sense.
	ErrInvalid = errors.New("invalid value")
	// ErrBusy reports an entry that is being worked on or not complete yet.
	ErrBusy = errors.New("not possible at the moment")
	// ErrChanged reports files that are different from what was shown.
	ErrChanged = errors.New("the files have changed")
	// ErrLast reports that no version would be left.
	ErrLast = errors.New("one version has to stay")
	// ErrMisplaced reports a file in the directory of another title than the one a person
	// assigned it to. Nobody knows which of the two it is.
	ErrMisplaced = errors.New("a file lies in the directory of another title")
	// ErrForeign reports a file that is no database of AutoFileMover.
	ErrForeign = errors.New("this is no database of AutoFileMover")
	// ErrNoAI reports that no language model may be asked.
	ErrNoAI = errors.New("no language model is set up for this")
)

// Task types of this package.
const (
	TaskAsk    = "intake.ask"
	TaskRescan = "servers.rescan"
	TaskReread = "servers.reread"
)

// States of an entry.
const (
	StateWaiting = "waiting" // not complete yet, or nobody knows
	StateReview  = "review"  // a person has to decide
	StateCertain = "certain" // everything is clear, it can be sorted
	StateWorking = "working"
	StateDone    = "done"
	StateKept    = "kept" // a person wants it to stay
	StateGone    = "gone" // it is not there any more, another program took it
)

// Settings are the choices about sorting.
type Settings struct {
	// Auto sorts what is certain without asking.
	Auto bool `json:"auto"`
	// AutoDelete also removes what is certainly worth nothing next to it.
	AutoDelete bool `json:"autoDelete"`
	// Threshold is how certain MediaManager has to be about each single file, in percent.
	Threshold int      `json:"threshold"`
	Ignore    []string `json:"ignore"`
	// Context is what a language model should know about the files.
	Context string `json:"context"`
	UseAI   bool   `json:"useAi"`
	// AIService is the service that was chosen when UseAI was switched on. Another one
	// gets nothing until somebody agrees again.
	AIService string `json:"aiService,omitempty"`
	// Quiet is how long nothing may have changed in an entry, in minutes.
	Quiet int `json:"quiet"`
	// Rescan asks media servers to read their libraries after sorting.
	Rescan bool `json:"rescan"`
}

// Limits of the settings.
const (
	LeastThreshold = 50
	MostQuiet      = 24 * 60
	mostPatterns   = 200
	mostText       = 8000
)

const settingKey = "sorting"

// Defaults does nothing by itself.
func Defaults() Settings { return Settings{Threshold: 90, Quiet: 10, Rescan: true} }

// Valid reports whether the values can be used.
func (v Settings) Valid() bool {
	if v.Threshold < LeastThreshold || v.Threshold > 100 || v.Quiet < 1 || v.Quiet > MostQuiet || len(v.Ignore) > mostPatterns || len(v.Context) > mostText {
		return false
	}
	for _, p := range v.Ignore {
		if _, err := path.Match(strings.ToLower(p), "x"); err != nil || len(p) > 200 || strings.TrimSpace(p) == "" {
			return false
		}
	}
	return true
}

// Ignored reports whether a pattern leaves out an entry. Without a wildcard a part of the
// name is enough.
func (v Settings) Ignored(name string) bool {
	name = strings.ToLower(name)
	return slices.ContainsFunc(v.Ignore, func(p string) bool {
		p = strings.ToLower(p)
		if strings.ContainsAny(p, "*?[") {
			ok, err := path.Match(p, name)
			return ok && err == nil
		}
		return strings.Contains(name, p)
	})
}

// Downloads is what this package has to know about SABnzbd.
type Downloads interface {
	Arrivals(ctx context.Context) (acquisition.Arrivals, error)
	Concealment(ctx context.Context) (acquisition.Concealment, error)
}

// Service sorts downloads.
type Service struct {
	cfg       *config.Manager
	store     *store.Store
	disk      *disk.Disk
	files     *inventory.Service
	ops       *fileops.Files
	servers   *fileops.Service
	titles    *titles.Service
	downloads Downloads
	ai        *ai.Service
	queue     *tasks.Queue
	log       *slog.Logger
	now       func() time.Time
	reread    func(string) error

	wake chan struct{}
	// looking serializes everything that changes entries.
	looking sync.Mutex

	mu       sync.Mutex
	problems map[int64]string // why a download folder cannot be read
	lookedAt time.Time
	imports  map[string]takeover
	counted  map[bool]count // open decisions, by whether hidden ones count
	parsed   map[int64]parsed
}

type count struct {
	n  int
	at time.Time
}

// Parts are the services this one builds on.
type Parts struct {
	Config    *config.Manager
	Store     *store.Store
	Disk      *disk.Disk
	Files     *inventory.Service
	Changes   *fileops.Files
	Effects   *fileops.Service
	Titles    *titles.Service
	Downloads Downloads
	AI        *ai.Service
	Queue     *tasks.Queue
	Log       *slog.Logger
	Now       func() time.Time // time.Now if empty
	// Reread reads what a media server has once more, by the ID of its source. Can be nil.
	Reread func(source string) error
}

// New builds the service and registers what follows changes of files.
func New(p Parts) *Service {
	if p.Log == nil {
		p.Log = slog.Default()
	}
	if p.Now == nil {
		p.Now = time.Now
	}
	s := &Service{cfg: p.Config, store: p.Store, disk: p.Disk, files: p.Files, ops: p.Changes, servers: p.Effects, titles: p.Titles, downloads: p.Downloads, ai: p.AI, queue: p.Queue, log: p.Log,
		now: p.Now, reread: p.Reread, wake: make(chan struct{}, 1), problems: map[int64]string{}, imports: map[string]takeover{}}
	p.Changes.OnDone(func(ctx context.Context, _ domain.Plan, step domain.Step) {
		if err := p.Files.Changed(ctx, step); err != nil {
			s.log.Error("the inventory does not know about a change until the next scan", "change", step.ID, "err", err)
		}
	})
	p.Changes.OnEnd(s.ended)
	p.Queue.Handle(TaskAsk, tasks.Handler{Lane: "ai", MaxAttempts: 1, Private: true, Run: s.askTask})
	p.Queue.Handle(TaskRescan, tasks.Handler{Lane: "maintenance", MaxAttempts: 4, Run: s.rescanTask})
	p.Queue.Handle(TaskReread, tasks.Handler{Lane: "maintenance", MaxAttempts: 1, Run: s.rereadTask})
	return s
}

// Settings returns the choices about sorting. If they cannot be read, nothing happens by
// itself.
func (s *Service) Settings(ctx context.Context) (Settings, error) {
	v := Defaults()
	raw, err := s.store.InventorySetting(ctx, settingKey)
	if err != nil {
		return v, err
	}
	if raw == "" {
		return v, nil
	}
	if err := json.Unmarshal([]byte(raw), &v); err != nil || !v.Valid() {
		return Defaults(), nil //nolint:nilerr // as if nobody had chosen anything
	}
	return v, nil
}

// SetSettings changes the choices about sorting. Only administrators can have it done
// without asking.
func (s *Service) SetSettings(ctx context.Context, actor domain.Actor, v Settings) error {
	if actor.Type == domain.ActorAgent || !actor.Can(domain.Settings) {
		return domain.ErrForbidden
	}
	old, err := s.Settings(ctx)
	if err != nil {
		return err
	}
	if ((v.Auto && !old.Auto) || (v.AutoDelete && !old.AutoDelete) || v.Threshold < old.Threshold) && !actor.Administrator() {
		return domain.ErrForbidden
	}
	var kept []string
	for _, p := range v.Ignore {
		if p = strings.TrimSpace(p); p != "" && !slices.Contains(kept, p) {
			kept = append(kept, p)
		}
	}
	v.Ignore, v.Context = kept, strings.TrimSpace(v.Context)
	v.AIService = ""
	if v.UseAI && s.ai != nil {
		v.AIService = s.ai.DestinationID()
	}
	return s.save(ctx, v)
}

// save stores settings without agreeing to anything.
func (s *Service) save(ctx context.Context, v Settings) error {
	if !v.Valid() {
		return ErrInvalid
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := s.store.SetInventorySetting(ctx, settingKey, string(raw)); err != nil {
		return err
	}
	s.Wake()
	return nil
}

// Wake has the download folders looked at now.
func (s *Service) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

const (
	lookEvery   = time.Minute
	lookSettled = 10 * time.Minute
	goneFor     = 90 * 24 * time.Hour
)

// Run watches the download folders until ctx is cancelled. Network drives do not tell
// when something changes, so it looks regularly.
func (s *Service) Run(ctx context.Context) {
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-s.wake:
		}
		if release, err := s.cfg.Gate().Enter(); err == nil {
			if err := guard(func() error { return s.Look(ctx) }); err != nil && ctx.Err() == nil {
				s.log.Error("download folders could not be looked at", "err", err)
			}
			release()
		}
		timer.Stop()
		timer.Reset(lookEvery)
	}
}

// Listed is a file of an entry.
type Listed struct {
	Path    string `json:"path"` // inside the entry, empty if the entry is the file
	Size    int64  `json:"size"`
	ModTime int64  `json:"mtime"`
}

func signature(files []Listed) string {
	h := sha256.New()
	for _, f := range files {
		_, _ = fmt.Fprintf(h, "%q %d %d\n", f.Path, f.Size, f.ModTime)
	}
	return hex.EncodeToString(h.Sum(nil)[:12])
}

// errPart reports that an entry could not be read to the end.
var errPart = errors.New("not everything could be read")

const mostFiles = 5000

// contents lists the files of an entry.
func (s *Service) contents(ctx context.Context, at string) ([]Listed, error) {
	var out []Listed
	err := s.disk.Walk(ctx, at, nil, func(l disk.Listing) error {
		if l.Err != nil || len(l.Doubtful) > 0 {
			return errPart
		}
		below := strings.TrimPrefix(strings.TrimPrefix(l.Path, at), "/")
		for _, f := range l.Files {
			if fileops.Own(f.Name) {
				continue
			}
			if len(out) >= mostFiles {
				return errPart
			}
			out = append(out, Listed{Path: path.Join(below, f.Name), Size: f.Size, ModTime: f.ModTime.UnixNano()})
		}
		return nil
	})
	slices.SortFunc(out, func(a, b Listed) int { return strings.Compare(a.Path, b.Path) })
	return out, err
}

// Preview reports whether changes are only shown at the moment, and why.
func (s *Service) Preview(ctx context.Context) string {
	reason, err := s.ops.Decide(ctx, domain.SystemActor(), fileops.MoveFile)
	if err != nil {
		return fileops.WhatIf
	}
	return reason
}

// Trial reports whether the comparison with the preview mode is of any use: while the mode is
// on, and later as long as there are decisions to look at.
func (s *Service) Trial(ctx context.Context, actor domain.Actor) bool {
	if s.cfg.Get().Safety.WhatIf {
		return true
	}
	any, err := s.store.HasDecisions(ctx, actor.Administrator())
	if any && err == nil && !actor.Administrator() {
		any, err = s.decisionFor(ctx)
	}
	if err != nil && ctx.Err() == nil {
		s.log.Error("decisions of the preview mode are unavailable", "err", err)
	}
	return any
}

// decisionFor reports whether there is a decision everybody may know about. Mostly that is
// one of the newest.
func (s *Service) decisionFor(ctx context.Context) (bool, error) {
	hidden, err := s.sight(ctx)
	if err != nil {
		return false, err
	}
	for _, limit := range []int{50, mostDecisions} {
		list, err := s.store.Decisions(ctx, false, false, limit)
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(list, hidden.decision) {
			return true, nil
		}
		if len(list) < limit {
			break
		}
	}
	return false, nil
}

// Look goes through all download folders once.
func (s *Service) Look(ctx context.Context) error {
	s.looking.Lock()
	defer s.looking.Unlock()
	settings, err := s.Settings(ctx)
	if err != nil {
		return err
	}
	folders, err := s.store.Folders(ctx)
	if err != nil {
		return err
	}
	arrivals, err := s.downloads.Arrivals(ctx)
	if err != nil {
		return err
	}
	for _, folder := range folders {
		if folder.Role != domain.RoleDownload {
			continue
		}
		problem := ""
		if err := s.lookInto(ctx, folder, settings, arrivals); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			var stored *diskError
			if !errors.As(err, &stored) {
				return err
			}
			problem = stored.code
		}
		s.mu.Lock()
		s.problems[folder.ID] = problem
		s.mu.Unlock()
	}
	s.mu.Lock()
	s.lookedAt = s.now()
	s.mu.Unlock()
	if err := s.settle(ctx); err != nil && ctx.Err() == nil {
		return err
	}
	return s.store.PurgeIntake(ctx, s.now().Add(-goneFor))
}

// diskError is a download folder that cannot be read. Nothing is concluded from that.
type diskError struct{ code string }

func (e *diskError) Error() string { return "download folder: " + e.code }

// broken reports whether the connection is the problem and not one place.
func (e *diskError) broken() bool {
	return e.code == domain.ProblemTimeout || e.code == domain.ProblemIO || e.code == domain.ProblemRoot
}

func codeOf(err error) string {
	switch {
	case errors.Is(err, disk.ErrRoot):
		return domain.ProblemRoot
	case errors.Is(err, disk.ErrMissing):
		return domain.ProblemMissing
	case errors.Is(err, disk.ErrDenied):
		return domain.ProblemDenied
	case errors.Is(err, disk.ErrLink):
		return domain.ProblemLink
	case errors.Is(err, disk.ErrTimeout):
		return domain.ProblemTimeout
	default:
		return domain.ProblemIO
	}
}

var errPanic = errors.New("a mistake in the program")

// guard keeps a mistake from ending the whole application. Names come from strangers.
func guard(run func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: %v\n%s", errPanic, r, debug.Stack())
		}
	}()
	return run()
}

func (s *Service) lookInto(ctx context.Context, folder domain.Folder, settings Settings, arrivals acquisition.Arrivals) error {
	list, err := s.disk.List(ctx, folder.Path)
	if err != nil {
		return &diskError{codeOf(err)}
	}
	known, err := s.store.IntakeItems(ctx, folder.ID)
	if err != nil {
		return err
	}
	byName := map[string]*store.IntakeItem{}
	for i := range known {
		byName[known[i].Name] = &known[i]
	}
	there := map[string]bool{}
	for _, name := range list.Doubtful {
		there[name] = true // nothing is known about it, so nothing changes
	}
	visit := func(name string, single *Listed) error {
		there[name] = true
		if disk.Hidden(name) || fileops.Own(name) || naming.Unfinished(name) || settings.Ignored(name) {
			if item := byName[name]; item != nil && item.State != StateWorking {
				leave(item)
				return s.store.SaveIntake(ctx, item)
			}
			return nil
		}
		item := byName[name]
		if item == nil {
			item = &store.IntakeItem{FolderID: folder.ID, Folder: folder.Path, AdminOnly: folder.AdminOnly, Name: name, State: StateWaiting, StableSince: s.now()}
		}
		return s.visit(ctx, folder, item, single, settings, arrivals)
	}
	// One entry that makes trouble does not stop the others, but if the drive is gone there
	// is no use in asking for each.
	trouble := 0
	try := func(name string, single *Listed) error {
		err := guard(func() error { return visit(name, single) })
		var failed *diskError
		switch {
		case errors.Is(err, errPanic):
			s.log.Error("an entry of a download folder is left out", "folder", folder.ID, "err", err)
			return nil
		case !errors.As(err, &failed):
			return err
		case failed.broken():
			trouble++
		}
		if ctx.Err() != nil || trouble >= 3 {
			return err
		}
		return nil
	}
	for _, name := range list.Folders {
		if err := try(name, nil); err != nil {
			return err
		}
	}
	for _, f := range list.Files {
		if err := try(f.Name, &Listed{Size: f.Size, ModTime: f.ModTime.UnixNano()}); err != nil {
			return err
		}
	}
	for i := range known {
		item := &known[i]
		if there[item.Name] || item.State == StateGone || item.State == StateWorking {
			continue
		}
		if item.State != StateDone {
			s.logFor(item).Info("an entry of a download folder is gone", "entry", item.ID)
		}
		leave(item)
		if err := s.store.SaveIntake(ctx, item); err != nil {
			return err
		}
	}
	if list.Empty {
		return nil // a drive that is not mounted looks like that
	}
	return s.store.EntriesLeft(ctx, folder.Path, there)
}

// leave notes that an entry is not in its folder any more, and whether MediaManager itself
// has sorted it.
func leave(item *store.IntakeItem) {
	switch item.State {
	case StateGone:
	case StateDone:
		item.State, item.Reason = StateGone, leftSorted
	case StateKept:
		item.State, item.Reason = StateGone, leftKept
	default:
		item.State, item.Reason = StateGone, ""
	}
}

// Marks of entries that left: because they were sorted, or although a person wanted them to stay.
const (
	leftSorted = "sorted"
	leftKept   = "kept"
)

type logger interface{ Info(msg string, args ...any) }

type silent struct{}

func (silent) Info(string, ...any) {}

func (s *Service) logFor(item *store.IntakeItem) logger {
	if item.AdminOnly {
		return silent{}
	}
	return s.log
}

// Reasons why an entry waits.
const (
	WaitBusy   = "busy"    // SABnzbd still works on it
	WaitQuiet  = "quiet"   // it changed a moment ago
	WaitRead   = "read"    // it could not be read completely
	WaitGrow   = "growing" // a file says that it is not complete
	WaitEmpty  = "empty"   // there is nothing in it
	WaitLookup = "lookup"  // TMDB does not answer
)

// visit looks at one entry and moves it on as far as possible.
func (s *Service) visit(ctx context.Context, folder domain.Folder, item *store.IntakeItem, single *Listed, settings Settings, arrivals acquisition.Arrivals) error {
	now := s.now()
	if item.State == StateWorking {
		return nil
	}
	settled := item.State == StateReview || item.State == StateKept || item.State == StateDone || item.State == StateCertain
	// What an older version made of the names has to be looked at again. What a person has
	// decided is kept by the study.
	outdated := (item.State == StateReview || item.State == StateCertain) && proposalOf(item).Parser != naming.Version
	if settled && !outdated && single == nil && now.Sub(item.UpdatedAt) < lookSettled && !settings.Auto {
		return nil
	}
	item.Directory = single == nil
	files := []Listed{}
	if single != nil {
		files = append(files, *single)
	} else {
		var err error
		if files, err = s.contents(ctx, folder.Path+"/"+item.Name); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, disk.ErrMissing) {
				return nil // gone since the listing, the next look knows more
			}
			if settled {
				return nil
			}
			item.Reason = WaitRead
			return s.store.SaveIntake(ctx, item)
		}
	}
	mark := signature(files)
	arrival := arrivals.Of(folder.Path + "/" + item.Name)
	if item.State == StateGone && item.Signature == mark {
		// It was not really gone, such as when the drive was away for a moment. What a person has
		// said about it still holds, also about what stayed when the rest was sorted.
		switch item.Reason {
		case leftKept:
			item.State, item.Reason, settled = StateKept, "", true
		case leftSorted:
			item.State, item.Reason, settled = StateDone, "", true
		default:
			item.State, item.Reason, item.StableSince, item.Proposal = StateWaiting, "", now, nil
		}
	}
	fresh := item.ID == 0 || item.Signature != mark || item.State == StateGone
	if fresh {
		raw, err := json.Marshal(files)
		if err != nil {
			return err
		}
		item.Listing, item.Signature, item.StableSince, item.State = raw, mark, now, StateWaiting
		item.Proposal, item.Choice = nil, nil
	}
	if arrival.Download != nil {
		item.DownloadID = arrival.Download.ID
	}
	if !fresh && settled && !outdated && (item.State != StateCertain || !settings.Auto || s.Preview(ctx) != "") {
		return s.store.SaveIntake(ctx, item) // nothing new, a person decides
	}
	why := s.unfinished(files, arrival, settings, now, item.StableSince)
	if why != "" && !fresh && item.Reason == why && item.State == StateWaiting {
		return s.store.SaveIntake(ctx, item)
	}
	return s.advance(ctx, folder, item, files, arrival, settings, why)
}

// unfinished returns why an entry may not be complete yet, or an empty string.
func (s *Service) unfinished(files []Listed, arrival acquisition.Arrival, settings Settings, now, since time.Time) string {
	if len(files) == 0 {
		return WaitEmpty
	}
	if arrival.State == acquisition.ArrivalBusy {
		return WaitBusy
	}
	newest := int64(0)
	for _, f := range files {
		if naming.Growing(path.Base(f.Path)) || slices.ContainsFunc(strings.Split(f.Path, "/"), naming.Unfinished) {
			return WaitGrow
		}
		if f.ModTime <= now.UnixNano() { // clocks can differ
			newest = max(newest, f.ModTime)
		}
	}
	if arrival.State == acquisition.ArrivalDone {
		return "" // whoever wrote it says that it is complete
	}
	quiet := time.Duration(settings.Quiet) * time.Minute
	if now.Sub(since) < quiet || now.Sub(time.Unix(0, newest)) < quiet {
		return WaitQuiet
	}
	return ""
}

// advance finds out what an entry is. While it is not complete that is only a guess,
// made early so that the preview knows about entries another program takes away.
func (s *Service) advance(ctx context.Context, folder domain.Folder, item *store.IntakeItem, files []Listed, arrival acquisition.Arrival, settings Settings, why string) error {
	preview := s.Preview(ctx) != ""
	if why != "" && (!preview || why == WaitEmpty) {
		item.State, item.Reason = StateWaiting, why
		return s.store.SaveIntake(ctx, item)
	}
	p, err := s.study(ctx, folder, item, files, arrival, settings, why == "")
	if err != nil {
		return err
	}
	if item.Proposal, err = json.Marshal(p); err != nil {
		return err
	}
	switch {
	case why != "":
		item.State, item.Reason = StateWaiting, why
	case p.Lookup:
		item.State, item.Reason = StateWaiting, WaitLookup
	case p.Reason == "":
		item.State, item.Reason = StateCertain, ""
	default:
		item.State, item.Reason = StateReview, p.Reason
	}
	if err := s.store.SaveIntake(ctx, item); err != nil {
		return err
	}
	if preview {
		if err := s.remember(ctx, item, p, ""); err != nil {
			return err
		}
	}
	if item.State == StateReview && s.mayAsk(ctx, settings, item) && p.AI == nil && !p.known() {
		if err := s.enqueueAsk(ctx, item); err != nil {
			return err
		}
	}
	if item.State == StateCertain && settings.Auto && !preview {
		return s.sortCertain(ctx, item, p, settings)
	}
	return nil
}

// Refresh looks at one entry again because a person asked for it.
func (s *Service) Refresh(ctx context.Context, actor domain.Actor, id int64) error {
	if !actor.Can(domain.Sort) {
		return domain.ErrForbidden
	}
	s.looking.Lock()
	defer s.looking.Unlock()
	item, err := s.visible(ctx, actor, id)
	if err != nil {
		return err
	}
	if item.State == StateWorking {
		return ErrBusy
	}
	folder, err := s.store.Folder(ctx, item.FolderID)
	if err != nil || folder == nil {
		return errors.Join(err, domain.ErrNotFound)
	}
	settings, err := s.Settings(ctx)
	if err != nil {
		return err
	}
	settings.Auto = false // a look is no order
	arrivals, err := s.downloads.Arrivals(ctx)
	if err != nil {
		return err
	}
	return s.again(ctx, *folder, &item, settings, arrivals)
}

// again reads an entry anew, whatever was known about it.
func (s *Service) again(ctx context.Context, folder domain.Folder, item *store.IntakeItem, settings Settings, arrivals acquisition.Arrivals) error {
	at := folder.Path + "/" + item.Name
	var single *Listed
	if !item.Directory {
		stamp, exists, err := s.ops.Stamp(ctx, at)
		if err != nil {
			return &diskError{codeOf(err)}
		}
		if !exists {
			leave(item)
			return s.store.SaveIntake(ctx, item)
		}
		single = &Listed{Size: stamp.Size, ModTime: stamp.ModTime}
	} else if err := s.disk.Check(ctx, at); errors.Is(err, disk.ErrMissing) {
		leave(item)
		return s.store.SaveIntake(ctx, item)
	}
	item.State, item.UpdatedAt = StateWaiting, time.Time{}
	item.Reason = ""
	return s.visit(ctx, folder, item, single, settings, arrivals)
}

// AfterReset lets unfinished changes go on and looks at everything anew.
func (s *Service) AfterReset(ctx context.Context) {
	if err := s.ops.Resume(ctx); err != nil {
		s.log.Error("unfinished changes of files could not be resumed", "err", err)
	}
	s.Wake()
}

// Resume brings entries back whose plan ended while nobody was looking, and lets
// unfinished plans go on.
func (s *Service) Resume(ctx context.Context) error {
	items, err := s.store.IntakeItems(ctx, 0)
	if err != nil {
		return err
	}
	open, err := s.store.ConfirmedPlans(ctx)
	if err != nil {
		return err
	}
	busy := map[string]bool{}
	for _, id := range open {
		p, err := s.store.Plan(ctx, id)
		if err != nil {
			return err
		}
		if p.Kind == domain.PlanSort {
			busy[p.Ref] = true
		}
	}
	for i := range items {
		if items[i].State == StateWorking && !busy[fmt.Sprint(items[i].ID)] {
			items[i].State, items[i].Signature = StateWaiting, ""
			if err := s.store.SaveIntake(ctx, &items[i]); err != nil {
				return err
			}
		}
	}
	return s.ops.Resume(ctx)
}
