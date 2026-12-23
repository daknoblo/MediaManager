//go:build unix

// Command container-init is the entry point of the container image. It prepares
// the data directory as root, gives up root for good and then becomes the
// application, so a fresh ./appdata needs no manual chown.
package main

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const (
	appID  = 65532
	binary = "/app/mediamanager"
)

// prepare hands dir and everything in it to uid:gid with private permissions.
// Anything that could lead outside the directory is an error.
func prepare(dir string, uid, gid int) (result error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) == "/" {
		return fmt.Errorf("MM_DATA_DIR must be an absolute path below /")
	}
	info, err := os.Lstat(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil && info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("%s: the data directory must not be a symbolic link", dir)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, root.Close()) }()
	return fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) (result error) {
		if err != nil {
			return err
		}
		if !entry.IsDir() && !entry.Type().IsRegular() {
			return fmt.Errorf("%s/%s: only regular files and directories are allowed", dir, path)
		}
		f, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, f.Close()) }()
		info, err := f.Stat()
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return fmt.Errorf("%s/%s: cannot read the owner", dir, path)
		}
		mode := fs.FileMode(0o700)
		if !info.IsDir() {
			if !info.Mode().IsRegular() || stat.Nlink != 1 {
				return fmt.Errorf("%s/%s: special and hard-linked files are not allowed", dir, path)
			}
			mode = 0o600
		}
		if int(stat.Uid) != uid || int(stat.Gid) != gid {
			if err := f.Chown(uid, gid); err != nil {
				return err
			}
		}
		if info.Mode()&(fs.ModePerm|fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != mode {
			return f.Chmod(mode)
		}
		return nil
	})
}

func main() {
	log.SetFlags(0)
	log.SetPrefix("container-init: ")
	if os.Geteuid() == 0 {
		// Health checks must not walk the data directory of the live server.
		probe := len(os.Args) == 2 && strings.TrimLeft(os.Args[1], "-") == "healthcheck"
		if !probe {
			dir := strings.TrimSpace(os.Getenv("MM_DATA_DIR"))
			if dir == "" {
				dir = "/appdata"
			}
			if err := prepare(dir, appID, appID); err != nil {
				log.Fatal("prepare data directory: ", err)
			}
		}
		if err := syscall.Setgroups(nil); err != nil {
			log.Fatal("drop supplementary groups: ", err)
		}
		if err := syscall.Setgid(appID); err != nil {
			log.Fatal("drop group: ", err)
		}
		if err := syscall.Setuid(appID); err != nil {
			log.Fatal("drop root: ", err)
		}
	}
	syscall.Umask(0o077)
	log.Fatal(syscall.Exec(binary, append([]string{binary}, os.Args[1:]...), os.Environ()))
}
