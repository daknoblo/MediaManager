package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
)

// However much a program does, what people did stays in the audit log.
func TestProgramsPushOnlyTheirOwnEntriesOut(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	add := func(actor string) {
		t.Helper()
		if err := s.AppendAudit(t.Context(), domain.AuditEntry{At: time.Now(), ActorType: actor, Action: "x", Outcome: "ok"}); err != nil {
			t.Fatal(err)
		}
	}
	add(domain.ActorUser)
	if _, err := s.db.ExecContext(t.Context(), `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
        INSERT INTO audit_log(at, actor_type, actor_id, action, outcome) SELECT '2026-01-01T00:00:00Z', 'agent', 'a', 'y', 'ok' FROM n`, auditKept+100); err != nil {
		t.Fatal(err)
	}
	add(domain.ActorAgent)
	add(domain.ActorUser)
	var people, programs int
	if err := s.db.QueryRowContext(t.Context(), `SELECT SUM(actor_type = 'user'), SUM(actor_type = 'agent') FROM audit_log`).Scan(&people, &programs); err != nil || people != 2 || programs != auditKept {
		t.Fatalf("%d entries of people, %d of programs, %v", people, programs, err)
	}
}
