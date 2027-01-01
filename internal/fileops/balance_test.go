package fileops

import (
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/store"
)

func TestBalance(t *testing.T) {
	at := func(month time.Month, day int) time.Time { return time.Date(2026, month, day, 23, 30, 0, 0, time.UTC) }
	zone := time.FixedZone("east", 3600)
	b := balanceOf([]store.Freed{
		{Plan: "a", Kind: domain.PlanSort, Size: 10, At: at(3, 30), For: 0, Instead: 4},
		{Plan: "a", Kind: domain.PlanSort, Size: 7, At: at(3, 30), For: 0, Instead: 4}, // the same new file for two old ones
		{Plan: "a", Kind: domain.PlanSort, Size: 1, Rule: "junk", At: at(3, 30), For: 0, Instead: 4},
		{Plan: "b", Kind: domain.PlanSort, Size: 5, At: at(3, 31), For: 0, Instead: 25},  // better, but larger; April in the east
		{Plan: "c", Kind: domain.PlanVersions, Size: 30, At: at(5, 2), For: -1},          // nothing in April's neighbour
		{Plan: "d", Kind: domain.PlanDownload, Size: 3, At: at(5, 3), For: -1},           //
		{Plan: "e", Kind: domain.PlanSort, Size: 2, At: at(5, 3), For: -1, Instead: 100}, // a download that was discarded
		{Plan: "f", Kind: domain.PlanTitles, Size: 50, At: at(5, 4), For: -1},
	}, zone)
	if b.Replaced != (Gained{3, 10 - 4 + 7 + 5 - 25}) || b.Versions != (Gained{1, 30}) || b.Downloads != (Gained{3, 6}) || b.Titles != (Gained{1, 50}) || b.Total() != (Gained{8, 79}) {
		t.Errorf("%+v", b)
	}
	if len(b.Months) != 3 || b.Months[0].Bytes != 14 || b.Months[1].Bytes != -20 || b.Months[1].Month.Month() != time.April || b.Months[2].Gained != (Gained{4, 85}) {
		t.Errorf("%+v", b.Months)
	}
}
