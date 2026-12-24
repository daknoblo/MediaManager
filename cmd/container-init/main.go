//go:build unix

// Command container-init is the entry point of the container image. It chooses
// the user that can read the media, prepares the data directory for it as root,
// gives up root for good and then becomes the application, so a fresh ./appdata
// needs no manual chown. The media directory is looked at once and never changed.
package main

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	appID  = 65532 // when nothing asks for another user
	binary = "/app/mediamanager"
	// A network drive that hangs must not keep the server from starting.
	mediaTimeout = 10 * time.Second
)

// identity is the user and group the application runs as.
type identity struct{ uid, gid int }

// identify follows MM_UID and MM_GID, then the owner of the media directory,
// then the default. If the media directory does not answer, the owner of the
// data directory stays, which is the user of the previous start.
func identify(getenv func(string) string, owner func(dir string) (identity, error), dataDir, mediaDir string) (identity, error) {
	uid, err := id(getenv, "MM_UID")
	if err != nil {
		return identity{}, err
	}
	gid, err := id(getenv, "MM_GID")
	if err != nil {
		return identity{}, err
	}
	found := identity{appID, appID}
	if uid == 0 || gid == 0 {
		media, err := owner(mediaDir)
		if errors.Is(err, os.ErrDeadlineExceeded) {
			log.Printf("%s does not answer; keeping the user of the last start", mediaDir)
			media, err = owner(dataDir)
		}
		// Root owns a directory nobody mounted anything on.
		if err == nil && media.uid != 0 {
			found.uid = media.uid
			if media.gid != 0 {
				found.gid = media.gid
			}
		}
	}
	if uid != 0 {
		found.uid = uid
	}
	if gid != 0 {
		found.gid = gid
	}
	return found, nil
}

// id reads a user or group number; 0 means that the variable is not set.
func id(getenv func(string) string, key string) (int, error) {
	value := strings.TrimSpace(getenv(key))
	if value == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(value, 10, 32)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s must be a number, not %q", key, value)
	}
	if n == 0 {
		return 0, fmt.Errorf("%s must not be 0: MediaManager does not run as root", key)
	}
	return int(n), nil
}

// owner asks who owns dir and gives up after a while.
func owner(dir string) (identity, error) {
	type answer struct {
		identity
		err error
	}
	answers := make(chan answer, 1)
	go func() {
		info, err := os.Lstat(dir)
		if err != nil {
			answers <- answer{err: err}
			return
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !info.IsDir() {
			answers <- answer{err: fmt.Errorf("%s: no directory with an owner", dir)}
			return
		}
		answers <- answer{identity: identity{int(stat.Uid), int(stat.Gid)}}
	}()
	select {
	case a := <-answers:
		return a.identity, a.err
	case <-time.After(mediaTimeout):
		return identity{}, os.ErrDeadlineExceeded
	}
}

// within gives up on a question a network drive may never answer.
func within(limit time.Duration, ask func() string) (string, bool) {
	answer := make(chan string, 1)
	go func() { answer <- ask() }()
	select {
	case v := <-answer:
		return v, true
	case <-time.After(limit):
		return "", false
	}
}

func directory(key, fallback string) string {
	if dir := strings.TrimSpace(os.Getenv(key)); dir != "" {
		return dir
	}
	return fallback
}

// mountsBelow returns what is mounted inside dir, as paths below it. table is what the kernel
// says in /proc/self/mountinfo.
func mountsBelow(dir, table string) map[string]bool {
	out := map[string]bool{}
	dir = strings.TrimSuffix(real(dir), "/") + "/"
	for line := range strings.Lines(table) {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		at := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(fields[4])
		if below, ok := strings.CutPrefix(at, dir); ok && below != "" {
			out[below] = true
		}
	}
	return out
}

// prepare hands dir and everything in it to uid:gid with private permissions.
// Anything that could lead outside the directory is an error. What is mounted inside of it
// stays as it is: it can be media.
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
	table, _ := os.ReadFile("/proc/self/mountinfo") // only Linux has it
	mounts := mountsBelow(dir, string(table))
	device, first := uint64(0), true
	return fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) (result error) {
		if mounts[path] {
			log.Printf("%s/%s is mounted there and stays as it is", dir, path)
			if entry != nil && entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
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
		if first {
			device, first = uint64(stat.Dev), false //nolint:gosec,unconvert // the type depends on the system
		} else if uint64(stat.Dev) != device { //nolint:gosec,unconvert // the type depends on the system
			log.Printf("%s/%s is on another drive and stays as it is", dir, path)
			if info.IsDir() {
				return fs.SkipDir
			}
			return nil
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

// real follows the links above a directory, as far as it is there already.
func real(dir string) string {
	dir = filepath.Clean(dir)
	for at, rest := dir, ""; ; at, rest = filepath.Dir(at), filepath.Join(filepath.Base(at), rest) {
		if found, err := filepath.EvalSymlinks(at); err == nil {
			return filepath.Join(found, rest)
		}
		if at == filepath.Dir(at) {
			return dir
		}
	}
}

// apart makes sure that preparing the data directory cannot touch any media.
func apart(dataDir, mediaDir string) error {
	data, media := strings.TrimSuffix(real(dataDir), "/")+"/", strings.TrimSuffix(filepath.Clean(mediaDir), "/")+"/"
	if resolved, ok := within(mediaTimeout, func() string { return real(mediaDir) }); ok {
		media = strings.TrimSuffix(resolved, "/") + "/"
	}
	if strings.HasPrefix(data, media) || strings.HasPrefix(media, data) {
		return fmt.Errorf("MM_DATA_DIR (%s) and MM_MEDIA_DIR (%s) must not contain each other", dataDir, mediaDir)
	}
	return nil
}

func main() {
	log.SetFlags(0)
	log.SetPrefix("container-init: ")
	if os.Geteuid() == 0 {
		// Health checks must neither walk the data directory of the live server nor
		// wait for a network drive.
		probe := len(os.Args) == 2 && strings.TrimLeft(os.Args[1], "-") == "healthcheck"
		run := identity{appID, appID}
		if !probe {
			dir, media := directory("MM_DATA_DIR", "/appdata"), directory("MM_MEDIA_DIR", "/data")
			if err := apart(dir, media); err != nil {
				log.Fatal(err)
			}
			var err error
			if run, err = identify(os.Getenv, owner, dir, media); err != nil {
				log.Fatal(err)
			}
			if err := prepare(dir, run.uid, run.gid); err != nil {
				log.Fatal("prepare data directory: ", err)
			}
		}
		if err := syscall.Setgroups(nil); err != nil {
			log.Fatal("drop supplementary groups: ", err)
		}
		if err := syscall.Setgid(run.gid); err != nil {
			log.Fatal("drop group: ", err)
		}
		if err := syscall.Setuid(run.uid); err != nil {
			log.Fatal("drop root: ", err)
		}
	}
	syscall.Umask(0o077)
	log.Fatal(syscall.Exec(binary, append([]string{binary}, os.Args[1:]...), os.Environ()))
}
