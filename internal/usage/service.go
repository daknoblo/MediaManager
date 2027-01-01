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
	drivesMost   = time.Minute // a server that does not answer must not stop everything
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
	files.OnRead(func(ctx context.Context, _ int64) {
		if err := s.Measure(ctx); err != nil && ctx.Err() == nil {
			s.log.Error("size of the media folders could not be measured", "err", err)
		}
	})
	return s
}

func (s *Service) today() Day { return DayOf(s.now(), s.zone()) }

// Measure stores how large each library is today. What could not be read completely the last
// time, or was not read for long, is left out: a gap is right, a wrong number is not.
// All of them are measured at once, also if only one was read just now: what they say about their
// drives belongs together.
func (s *Service) Measure(ctx context.Context) error {
	folders, err := s.store.Folders(ctx)
	if err != nil {
		return err
	}
	every, err := s.files.Every(ctx)
	if err != nil {
		return err
	}
	drives, doubtful, absent := s.drives(ctx, folders)
	var list []store.Measurement
	for _, f := range folders {
		switch {
		case !f.Role.Library() || f.Problem != "" || f.ScannedAt.IsZero() || absent[f.ID]:
			continue
		case s.now().Sub(f.ScannedAt) > max(every, readingLeast)+readingLate:
			continue
		}
		m := store.Measurement{Folder: f.ID, Place: f.Path, Day: s.today().Format(time.DateOnly)}
		if d := drives[f.ID]; d != nil {
			m.Drive = d.key
		}
		if d := drives[f.ID]; d != nil && !doubtful[f.ID] {
			m.Free, m.Capacity = sql.NullInt64{Int64: d.Free, Valid: true}, sql.NullInt64{Int64: d.Capacity, Valid: true}
		}
		list = append(list, m)
	}
	s.measuring.Lock()
	defer s.measuring.Unlock()
	if err := s.store.Measure(ctx, list); err != nil {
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
	known int64 // size of the files that are there for certain
}

// pool are file systems that share what is free, such as the datasets of ZFS. Most have one.
type pool struct {
	disk.Space
	key string
}

// drives asks the file systems of the folders for their free space. What cannot be right is
// doubtful: some network drives and unions of drives say the same whatever is on them. absent are
// folders that cannot be reached now, whatever the last reading said.
func (s *Service) drives(ctx context.Context, folders []domain.Folder) (out map[int64]*pool, doubtful, absent map[int64]bool) {
	ctx, stop := context.WithTimeout(ctx, drivesMost)
	defer stop()
	var list []*drive
	places := map[int64]*drive{}
	doubtful, absent = map[int64]bool{}, map[int64]bool{}
	for _, f := range folders {
		if f.Problem != "" || f.ScannedAt.IsZero() {
			continue
		}
		size, err := s.store.FolderSize(ctx, f.ID)
		if err != nil {
			continue
		}
		space, err := s.disk.Space(ctx, f.Path)
		if err != nil {
			absent[f.ID] = !errors.Is(err, errors.ErrUnsupported)
			if errors.Is(err, disk.ErrTimeout) || ctx.Err() != nil {
				break // the others may be on the same server, and would take as long
			}
			continue
		}
		if space.Empty && size.Files > 0 {
			absent[f.ID] = true
			continue
		}
		i := slices.IndexFunc(list, func(d *drive) bool { return d.same(space) })
		if i < 0 {
			i = len(list)
			list = append(list, &drive{Space: space})
		}
		list[i].known += size.Bytes
		places[f.ID] = list[i]
	}
	pools := poolsOf(list)
	out = map[int64]*pool{}
	for id, d := range places {
		out[id] = pools[d]
		doubtful[id] = !d.plausible()
	}
	return out, doubtful, absent
}

// poolsOf joins file systems with the same free space. Each says how much is in it alone.
func poolsOf(list []*drive) map[*drive]*pool {
	var pools []*pool
	out := map[*drive]*pool{}
	for _, d := range list {
		i := slices.IndexFunc(pools, func(p *pool) bool {
			return p.Pooled && d.Pooled && p.Kind == d.Kind && d.Free > 0 && near(p.Free, d.Free, d.Capacity)
		})
		if i < 0 {
			i = len(pools)
			pools = append(pools, &pool{Space: d.Space, key: fmt.Sprintf("%d:%x", d.Kind, d.Device)})
		} else {
			pools[i].Used += d.Used
			pools[i].Capacity = pools[i].Used + d.Free
		}
		out[d] = pools[i]
	}
	return out
}

// same reports whether two folders are on one file system. Some give every part a number of its
// own, but say the same about all of them.
func (d *drive) same(v disk.Space) bool {
	return d.Device == v.Device || (d.Pooled && v.Pooled && d.Kind == v.Kind && v.Used > 0 &&
		near(d.Free, v.Free, v.Capacity) && near(d.Used, v.Used, v.Capacity) && near(d.Capacity, v.Capacity, v.Capacity))
}

// near allows for what is written while one is asked after the other.
func near(a, b, capacity int64) bool { return max(a-b, b-a) <= capacity/1000 }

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
		out.Drives = drivesOf(out.Libraries, list, all, out.Today)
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
	case span > keptWeekly:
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

// drivesOf groups the libraries by where they are and says how long the space may last. There is
// only an estimate if every library is known: the one that is missing could be the one that grows.
func drivesOf(libraries []Library, list []Series, all map[string][]store.SizePoint, today Day) []Drive {
	type group struct {
		Drive
		series   []Series
		doubtful bool // a part of it does not say what is free
	}
	type member struct {
		Series
		last store.SizePoint
		day  Day
	}
	var members []member
	var newest Day
	complete := true
	for _, l := range libraries {
		i := slices.IndexFunc(list, func(v Series) bool { return v.Folder == l.ID })
		if i < 0 || list[i].Points[len(list[i].Points)-1].Imported {
			if l.Files > 0 || l.Problem != "" || l.ScannedAt.IsZero() {
				complete = false
			}
			continue
		}
		m := member{Series: list[i], last: all[list[i].Name][len(list[i].Points)-1], day: list[i].Points[len(list[i].Points)-1].Day}
		if days(m.day, today) > outlookFresh || m.last.Drive == "" {
			complete = false
			continue
		}
		members = append(members, m)
		if m.day.After(newest) {
			newest = m.day
		}
	}
	// The names of drives change when the system starts again, so older ones only count if they are
	// still in use.
	slices.SortStableFunc(members, func(a, b member) int { return b.day.Compare(a.day) })
	var keys []string
	groups := map[string]*group{}
	for _, m := range members {
		g := groups[m.last.Drive]
		if g == nil {
			if m.day.Before(newest) {
				complete = false
				continue
			}
			g = &group{Drive: Drive{Shared: sharedDrive(m.last.Drive)}}
			groups[m.last.Drive] = g
			keys = append(keys, m.last.Drive)
		}
		g.Names = append(g.Names, m.Name)
		g.series = append(g.series, m.Series)
		if !m.last.Free.Valid || !m.last.Capacity.Valid {
			g.doubtful = true
		} else if g.Day.IsZero() {
			g.Day, g.Free, g.Capacity = m.day, m.last.Free.Int64, m.last.Capacity.Int64
		}
	}
	var out []Drive
	for _, key := range keys {
		g := groups[key]
		if g.Day.IsZero() {
			continue
		}
		if complete && !g.doubtful {
			g.Outlook = Estimate(g.series, g.Free, today)
		}
		out = append(out, g.Drive)
	}
	return out
}
