// Package inventory knows the media folders and the files in them: which there
// are, what they contain, which titles they belong to and which of them exist in
// several versions. It only reads the files.
//
// Folders can be visible to administrators only. Every question therefore names
// who asks, and answers are derived from the files that person may see. There is
// no way to ask for everything.
package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/daknoblo/MediaManager/internal/ai"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/connectors/tmdb"
	"github.com/daknoblo/MediaManager/internal/disk"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/quality"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/tasks"
	"github.com/daknoblo/MediaManager/internal/titles"
)

// Reasons a request is refused.
var (
	// ErrInvalid reports values that make no sense.
	ErrInvalid = errors.New("invalid value")
	// ErrOverlap reports a folder inside another one, or around it.
	ErrOverlap = errors.New("the folder overlaps with another one")
	// ErrBusy reports work that is already going on.
	ErrBusy = errors.New("already in progress")
	// ErrNotConfigured reports a missing TMDB key.
	ErrNotConfigured = titles.ErrNotConfigured
)

// Task types of this package. Tasks for folders only administrators may see have a
// type of their own that neither lists nor logs mention.
const (
	TaskScan       = "files.scan"
	TaskScanHidden = "files.scan.hidden"
	TaskCleanup    = "files.cleanup"
	TaskAdvice     = "files.advice"
)

const (
	filesLane = "files"
	aiLane    = "ai"
	goneKept  = 30 * 24 * time.Hour
	maxFolder = 100
)

// Keys of settings.
const (
	settingProfile  = "profile"
	settingInterval = "interval"
)

// Intervals are the hours between two scans that can be chosen. 0 is only by hand.
var Intervals = []int{0, 6, 12, 24, 168}

const defaultInterval = 24

// Prober reads the technical data of an open file.
type Prober interface {
	Available() bool
	Probe(ctx context.Context, f *os.File) (domain.Technical, error)
}

// finder searches titles on TMDB in one language.
type finder interface {
	SearchTitles(ctx context.Context, kind, query string) ([]tmdb.MediaResult, error)
	SearchAll(ctx context.Context, kind, query string, year int) (results []tmdb.MediaResult, complete bool, err error)
}

// Service manages media folders and their files.
type Service struct {
	cfg     *config.Manager
	store   *store.Store
	disk    *disk.Disk
	probe   Prober
	titles  *titles.Service
	library *library.Service
	ai      *ai.Service
	queue   *tasks.Queue
	log     *slog.Logger
	// changed is called when the titles in the media folders are different.
	changed func()
	finders func(config.Settings) []finder
	now     func() time.Time
	// concealed is known by whoever loads files, see Conceal.
	concealed func(ctx context.Context) (of func(at string, since time.Time) bool, mark string, err error)
	// alternatives is known by whoever asks indexers, see WithAlternatives.
	alternatives func(ctx context.Context, actor domain.Actor) (map[int64]bool, error)
	read         func(ctx context.Context, folder int64)

	publishing sync.Mutex // one snapshot after the other, so that the newest stays
	naming     sync.Mutex // so that the same title is not stored twice

	mu        sync.Mutex
	progress  *Progress
	views     map[bool]*view         // by whether hidden folders are part of it
	conflicts map[bool]conflictCount // the same
	uniques   map[string]unique      // names only one title has, see Certain
}

// Conceal has files of download folders left out for others if they belong to something only
// administrators may know about. of tells that for a place below the root, and mark is
// different whenever the answer can be.
func (s *Service) Conceal(known func(ctx context.Context) (of func(at string, since time.Time) bool, mark string, err error)) {
	s.concealed = known
}

// New builds the service and registers its tasks.
func New(cfg *config.Manager, st *store.Store, d *disk.Disk, p Prober, model *titles.Service, lib *library.Service, language *ai.Service, queue *tasks.Queue, log *slog.Logger, changed func()) *Service {
	if log == nil {
		log = slog.Default()
	}
	s := &Service{cfg: cfg, store: st, disk: d, probe: p, titles: model, library: lib, ai: language, queue: queue, log: log, changed: changed, now: time.Now, views: map[bool]*view{}}
	s.finders = searchLanguages
	scan := func(ctx context.Context, t domain.Task) error {
		var p scanPayload
		if err := json.Unmarshal(t.Payload, &p); err != nil {
			return tasks.Permanent(err)
		}
		return s.scan(ctx, p)
	}
	// What a scan has read is stored at once, so a repeated one goes on where the
	// interrupted one ended.
	queue.Handle(TaskScan, tasks.Handler{Lane: filesLane, MaxAttempts: 3, Run: scan})
	queue.Handle(TaskScanHidden, tasks.Handler{Lane: filesLane, MaxAttempts: 3, Private: true, Run: scan})
	queue.Handle(TaskCleanup, tasks.Handler{Lane: "maintenance", MaxAttempts: 2, Run: func(ctx context.Context, _ domain.Task) error {
		return st.PurgeGone(ctx, s.now().Add(-goneKept))
	}})
	queue.Handle(TaskAdvice, tasks.Handler{Lane: aiLane, MaxAttempts: 1, Private: true, Run: s.advise})
	queue.Plan(TaskScan, tasks.Timetable{Type: TaskScan, Every: func() time.Duration {
		hours, err := s.interval(context.Background())
		if err != nil {
			s.log.Error("interval for media folders unavailable", "err", err)
		}
		return time.Duration(hours) * time.Hour
	}})
	queue.Plan(TaskCleanup, tasks.Timetable{Type: TaskCleanup, Every: func() time.Duration { return 24 * time.Hour }})
	return s
}

func (s *Service) interval(ctx context.Context) (int, error) {
	value, err := s.store.InventorySetting(ctx, settingInterval)
	if hours, convErr := strconv.Atoi(value); err == nil && convErr == nil && slices.Contains(Intervals, hours) {
		return hours, nil
	}
	return defaultInterval, err
}

// Root returns the directory all media folders are in.
func (s *Service) Root() string { return s.disk.Root() }

// FolderState is a folder with numbers for display.
type FolderState struct {
	domain.Folder
	Files       int
	Size        int64
	Unconfirmed int
	Waiting     bool // a scan is planned or running
	Spared      bool // nothing in it is suggested for deletion
}

// FolderList is what administrators see about the media folders.
type FolderList struct {
	Root     string
	Mounted  bool
	Problem  string // why the root cannot be read
	Folders  []FolderState
	Interval int // hours between two scans
	Tool     bool
}

// Folders lists the media folders for administrators.
func (s *Service) Folders(ctx context.Context, actor domain.Actor) (FolderList, error) {
	if !actor.Administrator() {
		return FolderList{}, domain.ErrForbidden
	}
	out := FolderList{Root: s.disk.Root(), Tool: s.probe.Available()}
	var err error
	if out.Interval, err = s.interval(ctx); err != nil {
		return out, err
	}
	quick, cancel := context.WithTimeout(ctx, browseLimit)
	defer cancel()
	if err := s.disk.Mounted(quick); err != nil {
		out.Problem = problem(err)
	}
	out.Mounted = out.Problem == ""
	out.Folders, err = s.folderStates(ctx, actor)
	return out, err
}

// folderStates returns the folders somebody may see.
func (s *Service) folderStates(ctx context.Context, actor domain.Actor) ([]FolderState, error) {
	folders, err := s.store.Folders(ctx)
	if err != nil {
		return nil, err
	}
	v, err := s.view(ctx, actor)
	if err != nil {
		return nil, err
	}
	spared, err := s.store.SparedFolders(ctx)
	if err != nil {
		return nil, err
	}
	busy := map[string]bool{}
	for _, typ := range []string{TaskScan, TaskScanHidden} {
		open, err := s.store.OpenTasks(ctx, typ)
		if err != nil {
			return nil, err
		}
		for _, t := range open {
			busy[t.Key] = true
		}
	}
	var out []FolderState
	for _, f := range folders {
		if f.AdminOnly && !actor.Administrator() {
			continue
		}
		state := FolderState{Folder: f, Waiting: busy[scanKey(f.ID)], Spared: spared[f.ID]}
		if n := v.folders[f.ID]; n != nil {
			state.Files, state.Size, state.Unconfirmed = n.files, n.size, n.unconfirmed
		}
		out = append(out, state)
	}
	return out, nil
}

// Troubled returns the folders somebody may see that could not be read completely the last
// time.
func (s *Service) Troubled(ctx context.Context, actor domain.Actor) ([]domain.Folder, error) {
	if !actor.Can(domain.LibraryView) {
		return nil, domain.ErrForbidden
	}
	folders, err := s.store.Folders(ctx)
	return slices.DeleteFunc(folders, func(f domain.Folder) bool { return f.Problem == "" || (f.AdminOnly && !actor.Administrator()) }), err
}

const (
	browseLimit = 20 * time.Second
	browseMax   = 500
)

// Place is a directory in the folder browser.
type Place struct {
	Name   string
	Path   string
	Folder *domain.Folder // the media folder it is
	Inside bool           // part of another media folder
	Around bool           // contains a media folder
}

// Browser shows the directories inside one directory.
type Browser struct {
	Path   string // empty for the root
	Parent string
	Places []Place
	More   bool   // there are too many to show all
	Error  string // why it cannot be read
}

// Browse lists directories for administrators, so that they can choose one.
func (s *Service) Browse(ctx context.Context, actor domain.Actor, path string) (Browser, error) {
	if !actor.Administrator() {
		return Browser{}, domain.ErrForbidden
	}
	path = strings.Trim(path, "/")
	out := Browser{Path: path}
	at := path
	if path == "" {
		at = "."
	} else {
		if !disk.Valid(path) {
			return Browser{}, ErrInvalid
		}
		if i := strings.LastIndexByte(path, '/'); i > 0 {
			out.Parent = path[:i]
		}
	}
	folders, err := s.store.Folders(ctx)
	if err != nil {
		return out, err
	}
	quick, cancel := context.WithTimeout(ctx, browseLimit)
	defer cancel()
	names, more, err := s.disk.Folders(quick, at, browseMax)
	if err != nil {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		out.Error = problem(err)
		return out, nil
	}
	out.More = more
	for _, name := range names {
		p := Place{Name: name, Path: strings.TrimPrefix(path+"/"+name, "/")}
		for i, f := range folders {
			switch {
			case strings.EqualFold(f.Path, p.Path):
				p.Folder = &folders[i]
			case inside(p.Path, f.Path):
				p.Inside = true
			case inside(f.Path, p.Path):
				p.Around = true
			}
		}
		out.Places = append(out.Places, p)
	}
	return out, nil
}

// inside reports whether a is below b. Many network drives do not tell upper from
// lower case.
func inside(a, b string) bool {
	return strings.HasPrefix(strings.ToLower(a), strings.ToLower(b)+"/")
}

// AddFolder makes a directory a media folder and reads it. Folders for other files
// start out visible to administrators only.
func (s *Service) AddFolder(ctx context.Context, actor domain.Actor, path string, role domain.FolderRole, adminOnly bool) (int64, error) {
	if !actor.Administrator() {
		return 0, domain.ErrForbidden
	}
	path = strings.Trim(path, "/")
	if !role.Valid() || !disk.Valid(path) {
		return 0, ErrInvalid
	}
	quick, cancel := context.WithTimeout(ctx, browseLimit)
	defer cancel()
	if err := s.disk.Check(quick, path); err != nil {
		if ctx.Err() == nil && quick.Err() != nil {
			err = disk.ErrTimeout
		}
		return 0, err
	}
	folder := domain.Folder{Path: path, Role: role, AdminOnly: adminOnly || role == domain.RoleOther}
	id, err := s.store.AddFolder(ctx, folder, func(known []domain.Folder) error {
		if len(known) >= maxFolder {
			return ErrInvalid
		}
		for _, k := range known {
			if strings.EqualFold(k.Path, path) || inside(k.Path, path) || inside(path, k.Path) {
				return ErrOverlap
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	s.forget()
	folder.ID = id
	return id, s.enqueue(ctx, folder, false)
}

// UpdateFolder changes what a folder is for and who may see it. Both apply at once.
func (s *Service) UpdateFolder(ctx context.Context, actor domain.Actor, id int64, role domain.FolderRole, adminOnly bool) error {
	if !actor.Administrator() {
		return domain.ErrForbidden
	}
	old, err := s.store.Folder(ctx, id)
	if err != nil {
		return err
	}
	if old == nil {
		return domain.ErrNotFound
	}
	if !role.Valid() {
		return ErrInvalid
	}
	if role == domain.RoleOther && old.Role != role {
		adminOnly = true
	}
	if role == old.Role && adminOnly == old.AdminOnly {
		return s.publish(ctx) // in case an earlier attempt ended before
	}
	if role != old.Role {
		if err := s.unused(ctx, *old); err != nil {
			return err
		}
	}
	// A running scan still works with the old values.
	if err := s.stop(ctx, id); err != nil {
		return err
	}
	if err := s.store.UpdateFolder(ctx, id, role, adminOnly); err != nil {
		return err
	}
	s.forget()
	if err := s.publish(ctx); err != nil {
		return err
	}
	old.Role, old.AdminOnly = role, adminOnly
	ctx, cancel := settled(ctx)
	defer cancel()
	return s.enqueue(ctx, *old, false)
}

// unused refuses while a file of the folder is on its way: it may have a name at the
// moment that only the journal knows.
func (s *Service) unused(ctx context.Context, folder domain.Folder) error {
	busy, err := s.store.FilesOnTheWay(ctx, folder.Path)
	if err == nil && busy {
		return ErrBusy
	}
	return err
}

// RemoveFolder forgets a folder. Its files stay where they are.
func (s *Service) RemoveFolder(ctx context.Context, actor domain.Actor, id int64) error {
	if !actor.Administrator() {
		return domain.ErrForbidden
	}
	if folder, err := s.store.Folder(ctx, id); err != nil {
		return err
	} else if folder != nil {
		if err := s.unused(ctx, *folder); err != nil {
			return err
		}
	}
	if err := s.stop(ctx, id); err != nil {
		return err
	}
	err := s.store.RemoveFolder(ctx, id)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return err
	}
	s.forget()
	if failed := s.publish(ctx); failed != nil {
		return failed
	}
	return err // or it was gone already
}

// AcceptMissing tells that files a scan could not find are really gone.
func (s *Service) AcceptMissing(ctx context.Context, actor domain.Actor, id int64) (int, error) {
	if !actor.Administrator() {
		return 0, domain.ErrForbidden
	}
	n, err := s.store.DropUnconfirmed(ctx, id)
	if err != nil {
		return n, err
	}
	s.forget()
	return n, s.publish(ctx)
}

// SetInterval chooses how often the folders are read.
func (s *Service) SetInterval(ctx context.Context, actor domain.Actor, hours int) error {
	if !actor.Administrator() {
		return domain.ErrForbidden
	}
	if !slices.Contains(Intervals, hours) {
		return ErrInvalid
	}
	if err := s.store.SetInventorySetting(ctx, settingInterval, strconv.Itoa(hours)); err != nil {
		return err
	}
	s.queue.Wake()
	return nil
}

func (s *Service) profile(ctx context.Context) (quality.Profile, error) {
	p := quality.Defaults()
	value, err := s.store.InventorySetting(ctx, settingProfile)
	if err != nil || value == "" {
		return p, err
	}
	if json.Unmarshal([]byte(value), &p) != nil || !p.Valid() {
		return quality.Defaults(), nil
	}
	return p, nil
}

// Profile returns what the owner prefers.
func (s *Service) Profile(ctx context.Context, actor domain.Actor) (quality.Profile, error) {
	if !actor.Can(domain.LibraryView) && !actor.Can(domain.Settings) {
		return quality.Profile{}, domain.ErrForbidden
	}
	return s.profile(ctx)
}

// SetProfile changes what the owner prefers.
func (s *Service) SetProfile(ctx context.Context, actor domain.Actor, p quality.Profile) error {
	if !actor.Can(domain.Settings) {
		return domain.ErrForbidden
	}
	if !p.Valid() {
		return ErrInvalid
	}
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if err := s.store.SetInventorySetting(ctx, settingProfile, string(data)); err != nil {
		return err
	}
	s.forget()
	return nil
}

type scanPayload struct {
	Folder int64 `json:"folder"` // 0 for all
	Manual bool  `json:"manual,omitempty"`
}

func scanKey(folder int64) string { return TaskScan + ":" + strconv.FormatInt(folder, 10) }

func (s *Service) enqueue(ctx context.Context, f domain.Folder, manual bool) error {
	typ := TaskScan
	if f.AdminOnly {
		typ = TaskScanHidden
	}
	_, err := s.queue.Enqueue(ctx, tasks.Request{Type: typ, Key: scanKey(f.ID), Payload: scanPayload{Folder: f.ID, Manual: manual}})
	return err
}

// Scan reads one folder, or all somebody may see if id is 0.
func (s *Service) Scan(ctx context.Context, actor domain.Actor, id int64) error {
	if !actor.Can(domain.Sort) {
		return domain.ErrForbidden
	}
	folders, err := s.folderStates(ctx, actor)
	if err != nil {
		return err
	}
	found := false
	for _, f := range folders {
		if id != 0 && f.ID != id {
			continue
		}
		found = true
		if f.Waiting {
			continue
		}
		if err := s.enqueue(ctx, f.Folder, true); err != nil {
			return err
		}
	}
	if !found && id != 0 {
		return domain.ErrNotFound
	}
	return nil
}

// Cancel stops reading one folder, or all somebody may see if id is 0. What was
// read so far stays.
func (s *Service) Cancel(ctx context.Context, actor domain.Actor, id int64) error {
	if !actor.Can(domain.Sort) {
		return domain.ErrForbidden
	}
	folders, err := s.folderStates(ctx, actor)
	if err != nil {
		return err
	}
	for _, f := range folders {
		if id != 0 && f.ID != id {
			continue
		}
		if _, err := s.queue.Cancel(ctx, scanKey(f.ID)); err != nil {
			return err
		}
	}
	return nil
}

// stop ends the scan of a folder and waits until it has let go of it.
func (s *Service) stop(ctx context.Context, id int64) error {
	for range 100 {
		if _, err := s.queue.Cancel(ctx, scanKey(id)); err != nil {
			return err
		}
		s.mu.Lock()
		running := s.progress != nil && s.progress.Folder.ID == id
		s.mu.Unlock()
		if !running {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return ErrBusy
}

// Phases of a scan.
const (
	PhaseList  = "list"  // reading directories
	PhaseMatch = "match" // looking up titles
	PhaseProbe = "probe" // examining files
)

// Progress is how far a scan is.
type Progress struct {
	Folder domain.Folder
	Phase  string
	Done   int
	Total  int // 0 if unknown
	Began  time.Time
	Phased time.Time // when the phase began
	Failed int
}

// Left estimates the rest of the phase from its pace so far, or returns 0.
func (p Progress) Left(now time.Time) time.Duration {
	if p.Done < 3 || p.Total <= p.Done {
		return 0
	}
	return time.Duration(float64(now.Sub(p.Phased)) / float64(p.Done) * float64(p.Total-p.Done))
}

// Progress returns the running scan if somebody may know about it.
func (s *Service) Progress(actor domain.Actor) *Progress {
	if !actor.Can(domain.LibraryView) && !actor.Administrator() {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.progress == nil || (s.progress.Folder.AdminOnly && !actor.Administrator()) {
		return nil
	}
	p := *s.progress
	return &p
}

func (s *Service) report(change func(*Progress)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.progress != nil {
		change(s.progress)
	}
}

func (s *Service) phase(name string, total int) {
	s.report(func(p *Progress) { p.Phase, p.Done, p.Total, p.Phased = name, 0, total, s.now() })
}

// problem turns an error of the drive into a code for display.
func problem(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, disk.ErrRoot):
		return domain.ProblemRoot
	case errors.Is(err, disk.ErrMissing):
		return domain.ProblemMissing
	case errors.Is(err, disk.ErrDenied):
		return domain.ProblemDenied
	case errors.Is(err, disk.ErrLink):
		return domain.ProblemLink
	case errors.Is(err, disk.ErrTimeout), errors.Is(err, context.DeadlineExceeded):
		return domain.ProblemTimeout
	default:
		return domain.ProblemIO
	}
}

// scanError describes a failed scan in the list of tasks, without naming the
// folder.
func scanError(f domain.Folder, code string) error {
	return fmt.Errorf("media folder %d: %s", f.ID, code)
}
