//go:build unix

package fileops

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/daknoblo/MediaManager/internal/disk"
)

func classify(err error) error {
	if err == nil {
		return nil
	}
	for _, known := range []error{context.Canceled, context.DeadlineExceeded, disk.ErrRoot, disk.ErrMissing, disk.ErrDenied, disk.ErrLink, disk.ErrTimeout, disk.ErrPath, disk.ErrIO,
		errExists, errCross, errUnsupported, errReadOnly, errFull, errName, errInUse, errNotEmpty, errChangedMeanwhile} {
		if errors.Is(err, known) {
			return err
		}
	}
	for _, m := range []struct {
		to   error
		from []error
	}{
		{disk.ErrMissing, []error{fs.ErrNotExist, unix.ENOTDIR}},
		{errNotEmpty, []error{unix.ENOTEMPTY}}, // counts as "exists" for the library
		{errExists, []error{fs.ErrExist}},
		{errReadOnly, []error{unix.EROFS}},
		{disk.ErrLink, []error{unix.ELOOP}},
		{disk.ErrDenied, []error{fs.ErrPermission}},
		{errCross, []error{unix.EXDEV}},
		{errFull, []error{unix.ENOSPC, unix.EDQUOT, unix.EFBIG}},
		{errName, []error{unix.ENAMETOOLONG, unix.EILSEQ}},
		{errInUse, []error{unix.EBUSY, unix.ETXTBSY}},
		{errUnsupported, []error{unix.EINVAL, unix.ENOSYS, unix.EOPNOTSUPP, unix.ENOTSUP, unix.ENOTTY, unix.EMLINK}},
		{disk.ErrTimeout, []error{unix.ETIMEDOUT, os.ErrDeadlineExceeded}},
	} {
		for _, e := range m.from {
			if errors.Is(err, e) {
				return m.to
			}
		}
	}
	return disk.ErrIO
}

func again[T any](fn func() (T, error)) (T, error) {
	for {
		v, err := fn()
		if !errors.Is(err, unix.EINTR) {
			return v, err
		}
	}
}

const openDir = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC

// enter opens a directory below the root. An empty path is the root.
func (d *drive) enter(at string) (int, error) {
	// The root itself may be a link, it was chosen by whoever set the container up.
	fd, err := again(func() (int, error) { return unix.Open(d.root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0) })
	if err != nil {
		return -1, err
	}
	if at == "" || at == "." {
		return fd, nil
	}
	for part := range strings.SplitSeq(at, "/") {
		if part == "" || part == "." || part == ".." {
			_ = unix.Close(fd)
			return -1, disk.ErrPath
		}
		next, err := again(func() (int, error) { return unix.Openat(fd, part, openDir, 0) })
		if err != nil && (errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP)) {
			var st unix.Stat_t
			if unix.Fstatat(fd, part, &st, unix.AT_SYMLINK_NOFOLLOW) == nil && uint32(st.Mode)&unix.S_IFMT == unix.S_IFLNK {
				err = disk.ErrLink
			}
		}
		_ = unix.Close(fd)
		if err != nil {
			return -1, err
		}
		fd = next
	}
	return fd, nil
}

// inside runs fn with the directory of a path and the last part of it.
func (d *drive) inside(at string, fn func(dir int, name string) error) error {
	if !disk.Valid(at) {
		return disk.ErrPath
	}
	dir, name := split(at)
	fd, err := d.enter(dir)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	return fn(fd, name)
}

func factsOf(st *unix.Stat_t) facts {
	kind := uint32(st.Mode) & unix.S_IFMT
	return facts{exists: true, regular: kind == unix.S_IFREG, dir: kind == unix.S_IFDIR, size: st.Size, modTime: st.Mtim.Nano(),
		mode: uint32(st.Mode) & 0o777, links: uint64(st.Nlink), inode: st.Ino} //nolint:unconvert // differs between systems
}

func (d *drive) rootThere() error {
	fd, err := d.enter("")
	if err == nil {
		_ = unix.Close(fd)
	}
	return err
}

func (d *drive) lstat(at string) (out facts, err error) {
	err = d.inside(at, func(dir int, name string) error {
		var st unix.Stat_t
		if err := unix.Fstatat(dir, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return err
		}
		out = factsOf(&st)
		return nil
	})
	return out, err
}

func fstat(f *os.File) (facts, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return facts{}, err
	}
	return factsOf(&st), nil
}

// openFile opens a regular file for reading.
func (d *drive) openFile(at string) (out *os.File, err error) {
	err = d.inside(at, func(dir int, name string) error {
		// Without O_NONBLOCK a named pipe would wait forever.
		fd, err := again(func() (int, error) {
			return unix.Openat(dir, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
		})
		if errors.Is(err, unix.EINVAL) {
			// A network drive says so for a moment about a file with two names.
			return errors.Join(disk.ErrIO, err)
		}
		if err != nil {
			return err
		}
		f := os.NewFile(uintptr(fd), "media")
		if info, err := fstat(f); err != nil || !info.regular {
			_ = f.Close()
			return errors.Join(err, disk.ErrMissing)
		}
		out = f
		return nil
	})
	return out, err
}

func (d *drive) readNames(at string) ([]string, error) {
	fd, err := d.enter(at)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), "directory")
	defer func() { _ = f.Close() }()
	return f.Readdirnames(-1)
}

func (d *drive) mkdir(at string) error {
	return d.inside(at, func(dir int, name string) error {
		if err := unix.Mkdirat(dir, name, 0o777); err != nil {
			return err
		}
		// Others who may write next to it should be able to write into it. Network drives
		// decide that themselves.
		var above unix.Stat_t
		if unix.Fstat(dir, &above) == nil {
			_ = unix.Fchmodat(dir, name, uint32(above.Mode)&0o777, 0)
		}
		return nil
	})
}

func (d *drive) create(at string, mode uint32) (out *os.File, err error) {
	err = d.inside(at, func(dir int, name string) error {
		fd, err := unix.Openat(dir, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, mode|0o600)
		if err != nil {
			return err
		}
		out = os.NewFile(uintptr(fd), "copy")
		return nil
	})
	return out, err
}

func (d *drive) both(from, to string, fn func(fromDir int, fromName string, toDir int, toName string) error) error {
	return d.inside(from, func(fromDir int, fromName string) error {
		return d.inside(to, func(toDir int, toName string) error { return fn(fromDir, fromName, toDir, toName) })
	})
}

func (d *drive) rename(from, to string) error { return d.both(from, to, renameExclusive) }

// renameRandom is only for targets with a random name, because it would overwrite.
func (d *drive) renameRandom(from, to string) error {
	if _, name := split(to); !strings.HasPrefix(name, ownPrefix) && !strings.Contains(name, restoredMark) {
		return disk.ErrPath
	}
	return d.both(from, to, unix.Renameat)
}

// occupy takes a name with a file that only holds the text. It fails if the name is taken.
// made says that the file is there, whatever happened afterwards.
func (d *drive) occupy(at, text string) (made bool, err error) {
	f, err := d.create(at, 0o666)
	if err != nil {
		return false, err
	}
	_, err = f.WriteString(text)
	return true, errors.Join(err, f.Close())
}

// peek returns the beginning of a file, from the drive and not from memory.
func (d *drive) peek(at string) (string, error) {
	f, err := d.openFile(at)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	forget(f)
	buf := make([]byte, 200)
	n, err := f.ReadAt(buf, 0)
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return string(buf[:n]), err
}

// renameOver renames a file to a name that was taken with occupy and still is.
func (d *drive) renameOver(from, to, text string) error {
	if now, err := d.peek(to); err != nil {
		return err
	} else if now != text {
		return errExists
	}
	return d.both(from, to, unix.Renameat)
}

func (d *drive) hardlink(from, to string) error {
	err := d.both(from, to, func(fromDir int, fromName string, toDir int, toName string) error {
		return unix.Linkat(fromDir, fromName, toDir, toName, 0)
	})
	if errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) {
		return errUnsupported // the usual answer of drives without links
	}
	return err
}

func (d *drive) unlink(at string) error {
	return d.inside(at, func(dir int, name string) error {
		var st unix.Stat_t
		if err := unix.Fstatat(dir, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return err
		}
		if uint32(st.Mode)&unix.S_IFMT != unix.S_IFREG {
			return disk.ErrPath
		}
		return unix.Unlinkat(dir, name, 0)
	})
}

func (d *drive) rmdir(at string) error {
	return d.inside(at, func(dir int, name string) error { return unix.Unlinkat(dir, name, unix.AT_REMOVEDIR) })
}

func (d *drive) syncDir(at string) error {
	fd, err := d.enter(at)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	return unix.Fsync(fd)
}

func setTime(f *os.File, ns int64) error {
	t := unix.NsecToTimeval(ns)
	return unix.Futimes(int(f.Fd()), []unix.Timeval{t, t})
}

// mountedReadOnly reports whether the media are mounted for reading only.
func (d *drive) mountedReadOnly() (bool, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(d.root, &st); err != nil {
		return false, err
	}
	return uint64(st.Flags)&readOnlyFlag != 0, nil //nolint:unconvert // differs between systems
}
