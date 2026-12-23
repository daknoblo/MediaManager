//go:build unix

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestPrepareCreatesAndSecuresDataDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "appdata")
	if err := prepare(dir, os.Geteuid(), os.Getegid()); err != nil {
		t.Fatal(err)
	}
	nested, file := filepath.Join(dir, "backup"), filepath.Join(dir, "backup", "old.db")
	if err := os.Mkdir(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("unchanged"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, os.ModeSetuid|0o777); err != nil {
		t.Fatal(err)
	}
	if err := prepare(dir, os.Geteuid(), os.Getegid()); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{dir: 0o700, nested: 0o700, file: 0o600} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode() & (os.ModePerm | os.ModeSetuid); got != want {
			t.Errorf("%s: mode %v, want %v", path, got, want)
		}
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != "unchanged" {
		t.Fatalf("contents changed: %q, %v", b, err)
	}
}

func TestPrepareRefusesToLeaveTheDataDirectory(t *testing.T) {
	for name, plant := range map[string]func(t *testing.T, dir, target string) error{
		"symlink to file": func(_ *testing.T, dir, target string) error { return os.Symlink(target, filepath.Join(dir, "x")) },
		"symlink to directory": func(_ *testing.T, dir, target string) error {
			return os.Symlink(filepath.Dir(target), filepath.Join(dir, "x"))
		},
		"hard link":  func(_ *testing.T, dir, target string) error { return os.Link(target, filepath.Join(dir, "x")) },
		"named pipe": func(_ *testing.T, dir, _ string) error { return syscall.Mkfifo(filepath.Join(dir, "x"), 0o600) },
		"directory is a symlink": func(_ *testing.T, dir, target string) error {
			if err := os.Remove(dir); err != nil {
				return err
			}
			return os.Symlink(filepath.Dir(target), dir)
		},
	} {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			dir, outside := filepath.Join(base, "appdata"), filepath.Join(base, "outside")
			target := filepath.Join(outside, "target")
			for _, d := range []string{dir, outside} {
				if err := os.Mkdir(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(target, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := plant(t, dir, target); err != nil {
				t.Fatal(err)
			}
			if err := prepare(dir, os.Geteuid(), os.Getegid()); err == nil {
				t.Fatal("accepted an unsafe data directory")
			}
			for path, want := range map[string]os.FileMode{outside: 0o755, target: 0o644} {
				if info, err := os.Stat(path); err != nil || info.Mode().Perm() != want {
					t.Errorf("%s changed: %v, %v", path, info, err)
				}
			}
		})
	}
	for _, dir := range []string{"/", "/appdata/..", "appdata"} {
		if err := prepare(dir, os.Geteuid(), os.Getegid()); err == nil {
			t.Errorf("accepted %q", dir)
		}
	}
}
