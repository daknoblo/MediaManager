package scheduler

import (
	"context"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/store/storetest"
)

func TestMissingTMDBWaitsForSetupWithoutRecordingFailure(t *testing.T) {
	dir := storetest.Dir(t)
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storetest.At(t, dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	s := New(cfg, st, nil)
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	schedule := scanSchedule{}
	ctx := context.Background()
	for _, refresh := range []bool{true, false} {
		s.syncSchedule(timer, &schedule, time.Now(), nil)
		s.runScan(ctx, refresh)
		status := s.Status()
		if status.LastError != "" || status.NextRun != nil || status.State != StateIdle || s.Running() {
			t.Fatalf("missing setup treated as a scan failure: %+v", status)
		}
	}
	if run, err := st.LatestRun(ctx); err != nil || run != nil {
		t.Fatalf("setup attempt created scan history: %+v %v", run, err)
	}
	s.setStatus(func(status *Status) { status.LastError = "real persistence failure" })
	s.runScan(ctx, true)
	if s.Status().LastError != "real persistence failure" {
		t.Fatal("waiting for setup must not erase a real previous failure")
	}

	settings := cfg.Get()
	settings.TMDB.APIKey = "fixture"
	settings.Sources = append(settings.Sources, config.Source{ID: "real", Name: "Real", Type: media.Jellyfin, Enabled: true})
	if err := cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	s.syncSchedule(timer, &schedule, time.Now(), nil)
	if s.Status().NextRun == nil {
		t.Fatal("configured scheduler did not resume scheduling")
	}
}
