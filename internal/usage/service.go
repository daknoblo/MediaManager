package usage

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/daknoblo/MediaManager/internal/disk"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/tasks"
)

// TaskMeasure measures the libraries. Neither lists nor logs mention it: nobody waits for it.
const TaskMeasure = "usage.measure"

const (
	measureEvery = 6 * time.Hour // so that every day has a measurement, whenever the container starts
	// A reading counts as long as the next one is not overdue.
	readingLate  = 12 * time.Hour
	readingLeast = 24 * time.Hour
	titlesShown  = 10
)

// Service measures the libraries and answers questions about their size.
type Service struct {
	store   *store.Store
	files   *inventory.Service
	changes *fileops.Files
	disk    *disk.Disk
	log     *slog.Logger
	now     func() time.Time
	zone    func() *time.Location

	measuring sync.Mutex
	mu        sync.Mutex
	imports   map[string]*pending
}

// New builds the service and registers its task.
func New(st *store.Store, files *inventory.Service, changes *fileops.Files, d *disk.Disk, queue *tasks.Queue, log *slog.Logger) *Service {
	s := &Service{store: st, files: files, changes: changes, disk: d, log: log, now: time.Now, zone: func() *time.Location { return time.Local }, imports: map[string]*pending{}}
	queue.Handle(TaskMeasure, tasks.Handler{Lane: "maintenance", MaxAttempts: 2, Private: true, Run: func(ctx context.Context, _ domain.Task) error { return s.Measure(ctx) }})
	queue.Plan(TaskMeasure, tasks.Timetable{Type: TaskMeasure, Every: func() time.Duration { return measureEvery }})
	files.OnRead(func(ctx context.Context, folder int64) {
		if err := s.measure(ctx, folder); err != nil && ctx.Err() == nil {
			s.log.Error("size of a media folder could not be measured", "folder", folder, "err", err)
		}
	})
	return s
}

func (s *Service) today() Day { return DayOf(s.now(), s.zone()) }

// Measure stores how large each library is today. What could not be read completely the last
// time, or was not read for long, is left out: a gap is right, a wrong number is not.
func (s *Service) Measure(ctx context.Context) error { return s.measure(ctx, 0) }

// measure does the same for a folder that was read just now, or for all.
func (s *Service) measure(ctx context.Context, only int64) error {
	s.measuring.Lock()
	defer s.measuring.Unlock()
	folders, err := s.store.Folders(ctx)
	if err != nil {
		return err
	}
	every, err := s.files.Every(ctx)
	if err != nil {
		return err
	}
	reading := s.files.Reading()
	drives := s.drives(ctx, folders)
	var points []store.SizePoint
	for _, f := range folders {
		switch {
		case !f.Role.Library() || f.Problem != "" || f.ScannedAt.IsZero():
			continue
		case only != 0 && f.ID != only, only == 0 && f.ID == reading:
			continue // half of it may be new already
		case s.now().Sub(f.ScannedAt) > max(every, readingLeast)+readingLate:
			continue
		}
		size, err := s.store.FolderSize(ctx, f.ID)
		if err != nil {
			return err
		}
		if !size.Sure {
			continue
		}
		p := store.SizePoint{Place: f.Path, Day: s.today().Format(time.DateOnly), Bytes: size.Bytes, Files: size.Files}
		if d := drives[f.ID]; d != nil {
			p.Drive = d.key
			p.Free, p.Capacity = sql.NullInt64{Int64: d.Free, Valid: true}, sql.NullInt64{Int64: d.Capacity, Valid: true}
		}
		points = append(points, p)
	}
	if err := s.store.SaveSizes(ctx, points); err != nil {
		return err
	}
	return s.thin(ctx)
}

// thin keeps the history small.
func (s *Service) thin(ctx context.Context) error {
	all, err := s.store.SizePoints(ctx)
	if err != nil {
		return err
	}
	for place, stored := range all {
		points := pointsOf(stored)
		var drop []string
		kept := Thin(points, s.today())
		for i, p := range points {
			if len(kept) > 0 && kept[0] == p {
				kept = kept[1:]
				continue
			}
			drop = append(drop, stored[i].Day)
		}
		if len(drop) > 0 {
			if err := s.store.DropSizes(ctx, place, drop); err != nil {
				return err
			}
		}
	}
	return nil
}

func pointsOf(stored []store.SizePoint) []Point {
	out := make([]Point, 0, len(stored))
	for _, p := range stored {
		day, err := time.Parse(time.DateOnly, p.Day)
		if err != nil {
			continue
		}
		out = append(out, Point{Day: day, Bytes: p.Bytes, Files: p.Files, Imported: p.Imported})
	}
	return out
}

// drive is a file system several folders can be on.
type drive struct {
	disk.Space
	key   string
	known int64 // size of the files that are there for certain
}

// drives asks the file systems of the folders for their free space. What cannot be right is left
// out: some network drives and unions of drives say the same whatever is on them.
func (s *Service) drives(ctx context.Context, folders []domain.Folder) map[int64]*drive {
	var list []*drive
	out := map[int64]*drive{}
	for _, f := range folders {
		if f.Problem != "" || f.ScannedAt.IsZero() {
			continue
		}
		space, err := s.disk.Space(ctx, f.Path)
		if err != nil {
			if errors.Is(err, disk.ErrTimeout) || ctx.Err() != nil {
				break // the others would take as long
			}
			continue
		}
		size, err := s.store.FolderSize(ctx, f.ID)
		if err != nil {
			continue
		}
		i := slices.IndexFunc(list, func(d *drive) bool {
			// Parts of one pool have numbers of their own, but share what is free.
			return d.Device == space.Device || (d.Kind == space.Kind && d.Free == space.Free && space.Free > 0)
		})
		if i < 0 {
			i = len(list)
			list = append(list, &drive{Space: space, key: fmt.Sprintf("%d:%x", space.Kind, space.Device)})
		}
		list[i].known += size.Bytes
		out[f.ID] = list[i]
	}
	for id, d := range out {
		if !d.plausible() {
			delete(out, id)
		}
	}
	return out
}

// plausible reports whether the numbers of a file system can be true.
func (d *drive) plausible() bool {
	return d.Kind != disk.Unknown && d.Capacity > 0 && d.Free >= 0 && d.Used >= 0 && d.Free <= d.Capacity-d.Used &&
		float64(d.Used) >= 0.9*float64(d.known) // compressed, or shared between copies, but not less
}

// shared reports whether a drive passes on what something else says.
func sharedDrive(key string) bool { return strings.HasPrefix(key, fmt.Sprintf("%d:", disk.Shared)) }

// Periods of the chart.
const (
	PeriodQuarter = "90"
	PeriodYear    = "365"
	PeriodAll     = "all"
)

// Query is what somebody wants to see.
type Query struct {
	Folder int64 // 0 for all libraries
	Period string
}

// Library is a media folder with what is known about its size.
type Library struct {
	inventory.FolderState
	Measured Day // the last time, zero if never
	Month    int64
	Changed  bool // Month is known
}

// Drive is where libraries are. Only administrators see it.
type Drive struct {
	Names    []string // of the libraries on it
	Free     int64
	Capacity int64
	Shared   bool // a network drive or a union says so
	Day      Day
	Outlook  Outlook
}

// Report is everything about the space the libraries take, as far as somebody may know.
type Report struct {
	inventory.Breakdown
	Query     Query
	Libraries []Library
	Chart     []Sample
	Months    []Month // the oldest first
	Gained    fileops.Balance
	Drives    []Drive
	Starts    []Start
	Step      Step
	Imported  bool // somebody has taken over the history of enhancer
	Today     Day
}

// Start says why the sum changes at once: a library is measured from then on, or by this
// application instead of enhancer.
type Start struct {
	Day   Day
	Names []string
	Other bool // it was measured by enhancer before
}

// Report answers what the page shows.
func (s *Service) Report(ctx context.Context, actor domain.Actor, q Query) (Report, error) {
	out := Report{Query: q, Today: s.today()}
	var err error
	if out.Breakdown, err = s.files.Breakdown(ctx, actor, titlesShown); err != nil {
		return out, err
	}
	all, err := s.store.SizePoints(ctx)
	if err != nil {
		return out, err
	}
	var list, chosen []Series
	known := false
	for _, f := range out.Folders {
		series := Series{Folder: f.ID, Name: f.Path, Points: pointsOf(all[f.Path])}
		lib := Library{FolderState: f}
		if n := len(series.Points); n > 0 {
			lib.Measured = series.Points[n-1].Day
			for _, m := range Months([]Series{series}, out.Today) {
				if m.Month.Equal(monthOf(out.Today)) {
					lib.Month, lib.Changed = m.Bytes, m.Known
				}
			}
			out.Imported = out.Imported || series.Points[0].Imported
			list = append(list, series)
			if f.ID == q.Folder {
				chosen = []Series{series}
			}
		}
		known = known || f.ID == q.Folder
		out.Libraries = append(out.Libraries, lib)
	}
	slices.SortStableFunc(out.Libraries, func(a, b Library) int { return cmp.Compare(b.Size, a.Size) })
	if !known {
		out.Query.Folder = 0 // it does not exist for this person
		chosen = list
	}
	out.chart(chosen)
	out.Months = Months(chosen, out.Today)
	if out.Gained, err = s.changes.Balance(ctx, actor); err != nil {
		return out, err
	}
	if actor.Administrator() {
		out.Drives = drivesOf(list, all, out.Today)
	}
	return out, nil
}

func (r *Report) chart(list []Series) {
	var first Day
	for _, v := range list {
		if first.IsZero() || v.first().Before(first) {
			first = v.first()
		}
	}
	if first.IsZero() {
		return
	}
	from := first
	switch r.Query.Period {
	case PeriodQuarter:
		from = r.Today.AddDate(0, 0, -90)
	case PeriodAll:
	default:
		r.Query.Period = PeriodYear
		from = r.Today.AddDate(-1, 0, 0)
	}
	if from.Before(first) {
		from = first
	}
	switch span := days(from, r.Today); {
	case span > 3*365:
		r.Step = Monthly
	case span > 100:
		r.Step = Weekly
	}
	r.Chart = Timeline(list, from, r.Today, r.Step)
	for _, v := range list {
		if len(list) > 1 && v.first().After(first) && !v.first().Before(from) {
			r.start(v.first(), v.Name, false)
		}
		for i, p := range v.Points {
			if i > 0 && v.Points[i-1].Imported && !p.Imported && !p.Day.Before(from) {
				r.start(p.Day, v.Name, true)
			}
		}
	}
	slices.SortStableFunc(r.Starts, func(a, b Start) int { return a.Day.Compare(b.Day) })
}

func (r *Report) start(day Day, name string, other bool) {
	for i, s := range r.Starts {
		if s.Day.Equal(day) && s.Other == other {
			r.Starts[i].Names = append(s.Names, name)
			return
		}
	}
	r.Starts = append(r.Starts, Start{Day: day, Names: []string{name}, Other: other})
}

// drivesOf groups the libraries by where they are and says how long the space may last.
func drivesOf(list []Series, all map[string][]store.SizePoint, today Day) []Drive {
	type group struct {
		Drive
		series []Series
	}
	var keys []string
	groups := map[string]*group{}
	for _, v := range list {
		stored := all[v.Name]
		last := stored[len(stored)-1]
		day := v.Points[len(v.Points)-1].Day
		if !last.Free.Valid || !last.Capacity.Valid || days(day, today) > outlookFresh {
			continue
		}
		g := groups[last.Drive]
		if g == nil {
			g = &group{Drive: Drive{Shared: sharedDrive(last.Drive)}}
			groups[last.Drive] = g
			keys = append(keys, last.Drive)
		}
		g.Names = append(g.Names, v.Name)
		g.series = append(g.series, v)
		if !day.Before(g.Day) {
			g.Day, g.Free, g.Capacity = day, last.Free.Int64, last.Capacity.Int64
		}
	}
	var out []Drive
	for _, key := range keys {
		g := groups[key]
		g.Outlook = Estimate(g.series, g.Free, today)
		out = append(out, g.Drive)
	}
	return out
}
