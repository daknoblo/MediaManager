package audit

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/store"
)

func TestRepeatedRejectionsAreCollapsed(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	l := New(st, nil)
	now := time.Now()
	l.now = func() time.Time { return now }
	service := domain.Actor{Type: domain.ActorService, Label: "client.access"}
	knock := Event{Action: "auth.service_token", Outcome: Rejected}
	count := func() int {
		t.Helper()
		entries, err := l.Entries(t.Context(), 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}

	for range 20 {
		l.Record(t.Context(), service, knock)
	}
	if n := count(); n != 1 {
		t.Fatalf("%d entries for one repeated rejection", n)
	}
	l.Record(t.Context(), domain.Actor{Type: domain.ActorService, Label: "other.access"}, knock)
	now = now.Add(repeatWindow)
	l.Record(t.Context(), service, knock)
	if n := count(); n != 3 {
		t.Fatalf("%d entries, want one per actor and window", n)
	}
	for range 2 {
		l.Record(t.Context(), domain.SystemActor(), Event{Action: "settings.save"})
	}
	if n := count(); n != 5 {
		t.Fatalf("%d entries; successful operations must always be recorded", n)
	}
}
