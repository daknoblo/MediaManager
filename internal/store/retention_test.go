package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/media"
)

func TestPruneRunsPreservesRefreshGrowthAcrossRecomputations(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	publish := func(mode string, count int) {
		t.Helper()
		id, err := st.StartScanRun(ctx)
		if err != nil {
			t.Fatal(err)
		}
		stats := make([]media.MediaStat, count)
		if err := st.PublishScan(ctx, id, nil, nil, stats, nil, media.RunMetadata{Basis: "owned-v1", Mode: mode}); err != nil {
			t.Fatal(err)
		}
		if err := st.PruneRuns(ctx, 20); err != nil {
			t.Fatal(err)
		}
	}
	// Each publication lands on its own day unless it is moved back onto one.
	backdate := func(day int) {
		t.Helper()
		stamp := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC).AddDate(0, 0, day).Format(timeLayout)
		if _, err := st.db.ExecContext(ctx, `UPDATE scan_runs SET finished_at=? WHERE id=(SELECT MAX(id) FROM scan_runs)`, stamp); err != nil {
			t.Fatal(err)
		}
	}
	publish("refresh", 1)
	backdate(1)
	publish("refresh", 2)
	backdate(2)
	before, err := st.SuccessfulRunTotals(ctx, 20)
	if err != nil || len(before) != 2 {
		t.Fatalf("refresh history missing: %+v %v", before, err)
	}
	for i := 0; i < 25; i++ {
		publish("recompute", 2)
	}
	history, err := st.SuccessfulRunTotals(ctx, 20)
	if err != nil || len(history) != 2 || history[0] != before[0] || history[1] != before[1] {
		t.Fatalf("virtual edits erased real growth history: %+v, %v", history, err)
	}
	runs, err := st.RecentRuns(ctx, 100)
	if err != nil || len(runs) != 22 {
		t.Fatalf("retention is not independently bounded: %d runs, %v", len(runs), err)
	}
	// Many scans on one day are one point and keep every earlier day.
	for i := 0; i < 25; i++ {
		publish("refresh", 3)
		backdate(3)
	}
	history, err = st.SuccessfulRunTotals(ctx, 100)
	if err != nil || len(history) != 3 || history[2].ItemsScanned != 3 {
		t.Fatalf("scans of one day are not one point: %+v, %v", history, err)
	}
	for i := 4; i < 30; i++ {
		publish("refresh", 4)
		backdate(i)
	}
	history, err = st.SuccessfulRunTotals(ctx, 100)
	if err != nil || len(history) != 20 {
		t.Fatalf("real refresh history is not bounded: %d, %v", len(history), err)
	}
}
