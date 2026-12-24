//go:build unix

package main

import (
	"errors"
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

func TestIdentify(t *testing.T) {
	const dataDir, mediaDir = "/appdata", "/data"
	for name, c := range map[string]struct {
		env         map[string]string
		media, data identity
		err         error
		want        identity
		refused     bool
	}{
		"nothing mounted":            {err: os.ErrNotExist, data: identity{1000, 1000}, want: identity{appID, appID}},
		"empty directory of root":    {media: identity{0, 0}, data: identity{appID, appID}, want: identity{appID, appID}},
		"owner of the media":         {media: identity{1000, 1001}, data: identity{appID, appID}, want: identity{1000, 1001}},
		"never the group of root":    {media: identity{1000, 0}, want: identity{1000, appID}},
		"chosen user":                {env: map[string]string{"MM_UID": "1200", "MM_GID": " 1300 "}, media: identity{1000, 1000}, want: identity{1200, 1300}},
		"chosen user, group follows": {env: map[string]string{"MM_UID": "1200"}, media: identity{1000, 1000}, want: identity{1200, 1000}},
		"hanging drive":              {err: os.ErrDeadlineExceeded, data: identity{1000, 1000}, want: identity{1000, 1000}},
		"hanging drive, first start": {err: os.ErrDeadlineExceeded, data: identity{0, 0}, want: identity{appID, appID}},
		"root by number":             {env: map[string]string{"MM_UID": "0"}, refused: true},
		"group of root by number":    {env: map[string]string{"MM_GID": "0"}, refused: true},
		"a name":                     {env: map[string]string{"MM_UID": "alice"}, refused: true},
		"negative":                   {env: map[string]string{"MM_GID": "-1"}, refused: true},
		"too large":                  {env: map[string]string{"MM_UID": "4294967296"}, refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			asked := false
			got, err := identify(func(key string) string { return c.env[key] }, func(dir string) (identity, error) {
				if dir == dataDir {
					return c.data, nil
				}
				asked = true
				return c.media, c.err
			}, dataDir, mediaDir)
			if (err != nil) != c.refused || got != c.want {
				t.Fatalf("%+v, %v", got, err)
			}
			if asked && c.env["MM_UID"] != "" && c.env["MM_GID"] != "" {
				t.Error("asked the drive although the user is chosen")
			}
		})
	}
}

func TestDataAndMediaStayApart(t *testing.T) {
	for _, c := range []struct {
		data, media string
		ok          bool
	}{{"/appdata", "/data", true}, {"/data-old", "/data", true}, {"/data", "/data", false}, {"/appdata", "/", false}, {"/data/app/", "/data", false}, {"/srv", "/srv/media/", false}, {"/srv/app/../media", "/srv/media", false}} {
		if err := apart(c.data, c.media); (err == nil) != c.ok {
			t.Errorf("%s and %s: %v", c.data, c.media, err)
		}
	}
}

func TestMountsInsideAreFound(t *testing.T) {
	const table = `22 1 0:21 / / rw - overlay overlay rw
30 22 8:1 /srv/app /appdata rw,relatime - ext4 /dev/sda1 rw
31 30 8:1 /srv/media /appdata/my\040media ro,relatime - ext4 /dev/sda1 rw
32 22 8:1 /x /appdata-other rw - ext4 /dev/sda1 rw
broken
`
	if got := mountsBelow("/appdata", table); len(got) != 1 || !got["my media"] {
		t.Errorf("%v", got)
	}
}

func TestALinkAboveTheDataDirectoryIsFollowed(t *testing.T) {
	root := t.TempDir()
	media := filepath.Join(root, "data")
	if err := os.MkdirAll(filepath.Join(media, "films"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(media, filepath.Join(root, "srv")); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"srv/films", "srv/new/appdata", "data/x"} {
		if err := apart(filepath.Join(root, dir), media); err == nil {
			t.Errorf("%s is part of the media", dir)
		}
	}
	if err := apart(filepath.Join(root, "appdata"), filepath.Join(root, "srv")); err != nil {
		t.Error(err)
	}
}

func TestOwnerFollowsNoLink(t *testing.T) {
	dir := t.TempDir()
	if got, err := owner(dir); err != nil || got.uid != os.Geteuid() {
		t.Fatalf("%+v, %v", got, err)
	}
	link := filepath.Join(t.TempDir(), "data")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if _, err := owner(link); err == nil {
		t.Error("followed a link")
	}
	if _, err := owner(filepath.Join(dir, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%v", err)
	}
}
