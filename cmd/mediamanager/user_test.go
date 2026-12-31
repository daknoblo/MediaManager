package main

import (
	"bytes"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/daknoblo/MediaManager/internal/audit"
	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/store"
)

func TestUserCommandRestoresAccess(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) (string, error) {
		t.Helper()
		var out bytes.Buffer
		err := userCommand(t.Context(), dir, args, &out)
		return out.String(), err
	}
	if _, err := run("list"); err == nil || !strings.Contains(err.Error(), "no database") {
		t.Fatalf("without a database: %v", err)
	}
	path := filepath.Join(dir, config.DatabaseFileName)
	running, err := store.Open(path) // the server keeps the database open
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = running.Close() })

	for _, args := range [][]string{nil, {"lst"}, {"set-role", "admin@example.com"}, {"list", "extra"}} {
		if _, err := run(args...); err != errUserUsage {
			t.Errorf("%v: %v", args, err)
		}
	}
	if _, err := run("login-link", "admin@example.com"); err == nil || !strings.Contains(err.Error(), "set-role") {
		t.Fatalf("link for an unknown account: %v", err)
	}
	if _, err := run("set-role", "admin@example.com", "Owner"); err == nil {
		t.Fatal("accepted an unknown role")
	}
	for _, args := range [][]string{{"user", "wish,users"}, {"admin", "wish"}} {
		if _, err := run(append([]string{"set-role", "user@example.com"}, args...)...); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
	if _, err := run("set-role", "user@example.com", "user", "sort,wish"); err != nil {
		t.Fatal(err)
	}
	if out, err := run("list"); err != nil || !regexp.MustCompile(`user@example\.com\s+user\s+library\.view,sort,wish\s+active`).MatchString(out) {
		t.Fatalf("list: %q, %v", out, err)
	}
	if _, err := run("set-role", "Admin@example.com", "admin"); err != nil {
		t.Fatal(err)
	}
	if out, err := run("list"); err != nil || !regexp.MustCompile(`admin@example\.com\s+admin\s+all\s+active\s+never`).MatchString(out) {
		t.Fatalf("list: %q, %v", out, err)
	}
	out, err := run("login-link", "admin@example.com")
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`/auth/link\?token=(\S+)`).FindStringSubmatch(out)
	if match == nil {
		t.Fatalf("no link in %q", out)
	}
	trail := audit.New(running, nil)
	if _, err := auth.NewAccounts(running, trail).RedeemLoginLink(t.Context(), match[1], "192.0.2.1"); err != nil {
		t.Fatalf("the running server refused the link: %v", err)
	}
	entries, err := trail.Entries(t.Context(), 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Detail+e.ObjectID, match[1]) {
			t.Error("the audit log contains the link")
		}
	}
	if last := entries[len(entries)-1]; last.ActorType != domain.ActorCLI || last.Action != "user.create" {
		t.Errorf("unexpected first audit entry %+v", last)
	}
}
