package audit

import (
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/store/storetest"
)

func TestRepeatedRejectionsAreCollapsed(t *testing.T) {
	st, err := store.Open(storetest.At(t, t.TempDir(), "test.db"))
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

// Every action of a program is recorded, but a loop of the same thing is not, and reading
// does not use up the room for refusals.
func TestProgramsCannotFloodTheLog(t *testing.T) {
	st, err := store.Open(storetest.At(t, t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	l := New(st, nil)
	program := domain.AgentActor(domain.User{ID: 1, Email: "a@example.com"}, domain.Token{ID: 1, Name: "program"})
	count := func(action, outcome string) (n int) {
		t.Helper()
		entries, err := l.Entries(t.Context(), 0, 10_000)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.Action == action && e.Outcome == outcome {
				n++
			}
		}
		return n
	}
	for range 3 * rejectionsEach {
		l.Record(t.Context(), program, Event{Action: "agent.read", Routine: true})
		l.Record(t.Context(), program, Event{Action: "agent.scan", Each: true})
	}
	for i := range 10 {
		l.Record(t.Context(), program, Event{Action: "agent.delete", ObjectID: string(rune('a' + i)), Outcome: Rejected, Each: true})
		for _, detail := range []string{"pause", "resume"} {
			l.Record(t.Context(), program, Event{Action: "agent.control", Detail: detail, Each: true})
		}
	}
	for what, c := range map[string][2]int{
		"reading": {count("agent.read", OK), 1}, "a loop": {count("agent.scan", OK), repeatsEach + 1}, "refusals": {count("agent.delete", Rejected), 10}, "changes in turn": {count("agent.control", OK), 20},
	} {
		if c[0] != c[1] {
			t.Errorf("%s: %d entries, want %d", what, c[0], c[1])
		}
	}
}
