package server

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/acquisition/fakes"
	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/history"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/sorting"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/web"
)

// The ring is on every page. It tells everybody only about work they may know of.
func TestRingKeepsSecrets(t *testing.T) {
	f := newDownloadsFixture(t)
	f.put(t, "movies/.keep", 0)
	f.put(t, "private/.keep", 0)
	f.folder(t, "movies", "movies", false)
	f.folder(t, "private", "movies", true)
	ctx, st := t.Context(), testStore(f.Server)
	start := func(typ string, payload any) int64 {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		id, err := st.StartTask(ctx, domain.Task{Type: typ, Lane: "test", Payload: raw})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	plan := func(id, folder string) {
		t.Helper()
		step := domain.Step{Kind: domain.StepMove, Source: folder + "/a.mkv", Target: folder + "/b.mkv", Needs: -1}
		if err := st.AddPlan(ctx, domain.Plan{ID: id, Kind: domain.PlanSort, ActorType: "user", Actor: testAdmin, CreatedAt: time.Now(), Steps: []domain.Step{step}}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.ConfirmPlan(ctx, id, domain.Task{Type: "test", Lane: "test", Key: id}); err != nil {
			t.Fatal(err)
		}
	}
	plan("open", "movies")
	plan("secret", "private")
	search := func(origin string) int64 {
		t.Helper()
		v := store.Search{Title: media.Title{Kind: media.MediaMovie, TMDBID: 7, Name: "Glasshouse"}, Purpose: domain.PurposeMissing, Origin: origin}
		id, _, err := st.AddSearch(ctx, v, nil, func(int64) (domain.Task, error) { return domain.Task{Type: "test", Lane: "test"}, nil })
		if err != nil {
			t.Fatal(err)
		}
		return id
	}

	viewer := domain.UserActor(domain.User{ID: 50, Role: &domain.Role{Permissions: []domain.Permission{domain.LibraryView}}})
	loader := domain.UserActor(domain.User{ID: 51, Role: &domain.Role{Permissions: []domain.Permission{domain.LibraryView, domain.Download}}})
	for name, tc := range map[string]struct {
		typ     string
		payload any
		kind    string
		seen    []string
	}{
		"open plan":       {fileops.TaskFiles, map[string]string{"plan": "open"}, web.WorkSort, []string{"viewer", "loader", "admin"}},
		"hidden plan":     {fileops.TaskFiles, map[string]string{"plan": "secret"}, web.WorkSort, []string{"admin"}},
		"search":          {acquisition.TaskSearch, map[string]int64{"id": search(domain.OriginWish)}, web.WorkSearch, []string{"loader", "admin"}},
		"history of one":  {history.TaskMatch, map[string]int64{"user": viewer.UserID}, web.WorkMine, []string{"viewer"}},
		"servers told":    {sorting.TaskRescan, map[string]int64{}, web.WorkServers, []string{"admin"}},
		"unknown to ring": {"something.new", map[string]int64{}, "", nil},
	} {
		id := start(tc.typ, tc.payload)
		for who, actor := range map[string]domain.Actor{"viewer": viewer, "loader": loader, "admin": f.admin} {
			works := f.ring(auth.WithActor(ctx, actor)).Works
			got := slices.ContainsFunc(works, func(w web.Work) bool { return w.Kind == tc.kind })
			if got != slices.Contains(tc.seen, who) || tc.kind == "" && len(works) > 0 {
				t.Errorf("%s: %s sees %+v", name, who, works)
			}
		}
		if err := st.FinishTask(ctx, id, domain.TaskDone, ""); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRingShowsDownloads(t *testing.T) {
	f := newDownloadsFixture(t)
	f.sab.Set(func() {
		f.sab.Queue = []*fakes.Job{
			{ID: "one", Name: "One", Category: "mediamanager", Status: "Downloading", Priority: "Normal", MB: 300, Left: 100},
			{ID: "two", Name: "Two", Category: "mediamanager", Status: "Paused", Priority: "Normal", MB: 900, Left: 900},
		}
	})
	ctx := auth.WithActor(t.Context(), f.admin)
	var got []web.Work
	for range 200 {
		f.page(t, "/downloads", testAdmin)
		if got = f.ring(ctx).Works; len(got) > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !slices.Contains(got, web.Work{Kind: web.WorkDownloads, Percent: 66}) {
		t.Errorf("works %+v", got)
	}
}
