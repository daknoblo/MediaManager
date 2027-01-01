package fileops

import (
	"context"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/store"
)

// Gained is the space that is free because of deleted files. It is negative if what came
// instead is larger.
type Gained struct {
	Files int
	Bytes int64
}

func (g *Gained) add(bytes int64) {
	g.Files++
	g.Bytes += bytes
}

// Balance says what replacing and deleting has brought. It is read from the journal of all
// changes, so it is right without anybody keeping it, and previews never count.
type Balance struct {
	Replaced  Gained // less what the new files take
	Versions  Gained // further versions that went
	Titles    Gained // whole titles and seasons
	Downloads Gained // loaded files that were not wanted, and what came with others
	Earlier   Gained // with enhancer, taken over from there
	Months    []MonthBalance
}

// Total is the space gained altogether.
func (b Balance) Total() Gained {
	return Gained{b.Replaced.Files + b.Versions.Files + b.Titles.Files + b.Downloads.Files + b.Earlier.Files, b.Replaced.Bytes + b.Versions.Bytes + b.Titles.Bytes + b.Downloads.Bytes + b.Earlier.Bytes}
}

// MonthBalance is what happened in one month.
type MonthBalance struct {
	Month time.Time // its first day
	Gained
}

// balanceOf adds up deleted files, the oldest first.
func balanceOf(list []store.Freed, zone *time.Location) Balance {
	var out Balance
	type arrival struct {
		plan string
		step int
	}
	counted := map[arrival]bool{} // a new file can replace several
	for _, v := range list {
		bytes, to := v.Size, &out.Downloads
		switch {
		case v.Kind == store.FreedElsewhere:
			to = &out.Earlier
		case v.Kind == domain.PlanVersions:
			to = &out.Versions
		case v.Kind == domain.PlanTitles:
			to = &out.Titles
		case v.Kind == domain.PlanSort && v.Rule == "" && v.For >= 0:
			to = &out.Replaced
			if at := (arrival{v.Plan, v.For}); !counted[at] {
				counted[at] = true
				bytes -= v.Instead
			}
		}
		to.add(bytes)
		day := v.At.In(zone)
		month := time.Date(day.Year(), day.Month(), 1, 0, 0, 0, 0, zone)
		if n := len(out.Months); n == 0 || !out.Months[n-1].Month.Equal(month) {
			out.Months = append(out.Months, MonthBalance{Month: month})
		}
		out.Months[len(out.Months)-1].add(bytes)
	}
	return out
}

// Balance returns the space gained so far, for people who may know about the changes.
func (f *Files) Balance(ctx context.Context, actor domain.Actor) (Balance, error) {
	if !actor.Can(domain.LibraryView) {
		return Balance{}, domain.ErrForbidden
	}
	list, err := f.store.Freed(ctx, actor.Administrator())
	return balanceOf(list, time.Local), err
}
