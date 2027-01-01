// Package disk is the only way to the media files. It reads directories and opens
// files for reading, nothing else: there is no function that changes anything.
//
// The files can be on a network drive far away. Every access therefore has a time
// limit, transient failures are tried again, and directories are listed with as
// few requests as possible. Inode numbers are not used, network drives make them
// up.
package disk

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Reasons an access fails. None of them names a file or directory.
var (
	// ErrRoot reports that the root is not mounted.
	ErrRoot = errors.New("the media directory is not mounted")
	// ErrMissing reports a file or directory that does not exist.
	ErrMissing = errors.New("not found")
	// ErrDenied reports missing permission.
	ErrDenied = errors.New("permission denied")
	// ErrLink reports a symbolic link, which is never followed.
	ErrLink = errors.New("symbolic links are not followed")
	// ErrTimeout reports a file system that does not answer.
	ErrTimeout = errors.New("the file system does not answer")
	// ErrPath reports a path that is no usable place below the root.
	ErrPath = errors.New("invalid path")
	// ErrIO reports everything else.
	ErrIO = errors.New("the file system reports an error")
)

const (
	// Accesses that do not come back keep their slot, so a dead drive cannot pile
	// up blocked threads without end.
	slots    = 16
	batch    = 128
	maxDepth = 24
)

// Disk reads below one root.
type Disk struct {
	root  string
	slots chan struct{}

	// Limit bounds one access, Retries are the pauses before the next try.
	Limit   time.Duration
	Retries []time.Duration
	// Fault is asked before every access and can delay or fail it. Tests use it to
	// behave like a bad connection.
	Fault func(op, path string) error
}

// New returns a reader for everything below root.
func New(root string) *Disk {
	return &Disk{root: root, slots: make(chan struct{}, slots), Limit: 45 * time.Second, Retries: []time.Duration{time.Second, 5 * time.Second}}
}

// Root returns the directory everything is relative to.
func (d *Disk) Root() string { return d.root }

func classify(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	case errors.Is(err, ErrRoot), errors.Is(err, ErrMissing), errors.Is(err, ErrDenied), errors.Is(err, ErrLink), errors.Is(err, ErrTimeout), errors.Is(err, ErrPath), errors.Is(err, ErrIO):
		return err
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		return ErrMissing
	case errors.Is(err, fs.ErrPermission):
		return ErrDenied
	case errors.Is(err, os.ErrDeadlineExceeded), errors.Is(err, syscall.ETIMEDOUT):
		return ErrTimeout
	default:
		return ErrIO // the original error would name the path
	}
}

// do runs one access within the time limit. What an abandoned access returns late
// is closed.
func do[T any](ctx context.Context, d *Disk, op, path string, fn func() (T, error), discard func(T)) (T, error) {
	var none T
	timer := time.NewTimer(d.Limit)
	defer timer.Stop()
	select {
	case d.slots <- struct{}{}:
	case <-ctx.Done():
		return none, ctx.Err()
	case <-timer.C:
		return none, ErrTimeout
	}
	type outcome struct {
		value T
		err   error
	}
	done := make(chan outcome, 1)
	fault := d.Fault // an abandoned access must not see a later change
	go func() {
		defer func() { <-d.slots }()
		if fault != nil {
			if err := fault(op, path); err != nil {
				done <- outcome{none, err}
				return
			}
		}
		v, err := fn()
		done <- outcome{v, err}
	}()
	abandon := func() {
		if discard != nil {
			go func() {
				if late := <-done; late.err == nil {
					discard(late.value)
				}
			}()
		}
	}
	select {
	case r := <-done:
		return r.value, classify(r.err)
	case <-ctx.Done():
		abandon()
		return none, ctx.Err()
	case <-timer.C:
		abandon()
		return none, ErrTimeout
	}
}

// retry repeats an access that failed for a reason that can pass.
func retry[T any](ctx context.Context, d *Disk, op, path string, fn func() (T, error), discard func(T)) (T, error) {
	for attempt := 0; ; attempt++ {
		v, err := do(ctx, d, op, path, fn, discard)
		if err == nil || attempt >= len(d.Retries) || !Transient(err) {
			return v, err
		}
		select {
		case <-ctx.Done():
			return v, ctx.Err()
		case <-time.After(d.Retries[attempt]):
		}
	}
}

// Transient reports whether an error says more about the connection than about
// the file.
func Transient(err error) bool { return errors.Is(err, ErrIO) || errors.Is(err, ErrTimeout) }

// Closing can block as well if the drive is gone, so nobody waits for it.
func closeRoot(r *os.Root) { go func() { _ = r.Close() }() }
func closeFile(f *os.File) { go func() { _ = f.Close() }() }

// Close closes a file without waiting for the drive.
func Close(f *os.File) { closeFile(f) }

// Mounted checks whether the root is there.
func (d *Disk) Mounted(ctx context.Context) error {
	root, err := d.open(ctx)
	if err == nil {
		closeRoot(root)
	}
	return err
}

func (d *Disk) open(ctx context.Context) (*os.Root, error) {
	root, err := retry(ctx, d, "open", ".", func() (*os.Root, error) { return os.OpenRoot(d.root) }, closeRoot)
	if errors.Is(err, ErrMissing) {
		return nil, ErrRoot
	}
	return root, err
}

// Valid reports whether a path is a clean place below the root and not the root
// itself.
func Valid(path string) bool {
	return path != "." && fs.ValidPath(path) && !strings.ContainsAny(path, "\\\x00") && strings.Count(path, "/") < maxDepth
}

// enter opens a directory below the root, one level after the other, and refuses
// symbolic links on the way.
func (d *Disk) enter(ctx context.Context, path string) (*os.Root, error) {
	dir, err := d.open(ctx)
	if err != nil || path == "." {
		return dir, err
	}
	if !Valid(path) {
		closeRoot(dir)
		return nil, ErrPath
	}
	at := ""
	for part := range strings.SplitSeq(path, "/") {
		at = strings.TrimPrefix(at+"/"+part, "/")
		next, err := d.step(ctx, dir, part, at)
		closeRoot(dir)
		if err != nil {
			return nil, err
		}
		dir = next
	}
	return dir, nil
}

// step opens a directory directly inside another one. The parent confines the
// access, so even a link that appears right now leads nowhere else.
func (d *Disk) step(ctx context.Context, parent *os.Root, name, path string) (*os.Root, error) {
	return retry(ctx, d, "enter", path, func() (*os.Root, error) {
		info, err := parent.Lstat(name)
		if err != nil {
			return nil, err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return nil, ErrLink
		}
		if !info.IsDir() {
			return nil, ErrMissing
		}
		return parent.OpenRoot(name)
	}, closeRoot)
}

// Check reports whether a directory below the root can be used.
func (d *Disk) Check(ctx context.Context, path string) error {
	if !Valid(path) {
		return ErrPath
	}
	dir, err := d.enter(ctx, path)
	if err == nil {
		closeRoot(dir)
	}
	return err
}

// Folders returns the names of the directories in a directory, at most limit.
// path "." is the root.
func (d *Disk) Folders(ctx context.Context, path string, limit int) (names []string, more bool, err error) {
	dir, err := d.enter(ctx, path)
	if err != nil {
		return nil, false, err
	}
	defer closeRoot(dir)
	list, err := d.list(ctx, dir, path, false)
	if err != nil {
		return nil, false, err
	}
	for _, name := range list.Folders {
		if Hidden(name) {
			continue
		}
		if len(names) == limit {
			return names, true, nil
		}
		names = append(names, name)
	}
	return names, false, nil
}

// Hidden reports whether a directory is bookkeeping of a system and not media.
func Hidden(name string) bool {
	switch strings.ToLower(name) {
	case "lost+found", "system volume information", "@eadir", "#recycle", "$recycle.bin", "@recycle":
		return true
	}
	return strings.HasPrefix(name, ".")
}

// Entry is a regular file.
type Entry struct {
	Name    string
	Size    int64
	ModTime time.Time
}

// Listing is the content of one directory.
type Listing struct {
	Path     string // below the root
	Folders  []string
	Files    []Entry
	Doubtful []string // names of files that could not be examined
	Others   []string // names of links, devices and the like, which are never followed or opened
	// Empty is set if there is nothing at all, not even something that is left out.
	// A drive that is not mounted looks like this.
	Empty bool
	// Err says that the directory could not be read, or not to the end.
	Err error
}

// List reads one directory, without those below it.
func (d *Disk) List(ctx context.Context, path string) (Listing, error) {
	dir, err := d.enter(ctx, path)
	if err != nil {
		return Listing{Path: path, Err: err}, err
	}
	defer closeRoot(dir)
	return d.list(ctx, dir, path, true)
}

// list reads one directory. Sizes are requested right after the names, while the
// system still remembers them from the listing.
func (d *Disk) list(ctx context.Context, dir *os.Root, path string, files bool) (Listing, error) {
	var out Listing
	for attempt := 0; ; attempt++ {
		var err error
		out, err = d.listOnce(ctx, dir, path, files)
		if err == nil || attempt >= len(d.Retries) || !Transient(err) {
			return out, err
		}
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		case <-time.After(d.Retries[attempt]):
		}
	}
}

func (d *Disk) listOnce(ctx context.Context, dir *os.Root, path string, files bool) (Listing, error) {
	out := Listing{Path: path, Empty: true}
	f, err := do(ctx, d, "open", path, func() (*os.File, error) { return dir.Open(".") }, closeFile)
	if err != nil {
		return out, err
	}
	// A directory must not be closed while an abandoned access still reads it: package os
	// does not survive that.
	var reading sync.Mutex
	defer func() {
		go func() {
			reading.Lock()
			defer reading.Unlock()
			_ = f.Close()
		}()
	}()
	type part struct {
		folders  []string
		files    []Entry
		doubtful []string
		others   []string
		seen     int
		end      bool
	}
	for {
		p, err := do(ctx, d, "list", path, func() (part, error) {
			reading.Lock()
			defer reading.Unlock()
			var p part
			entries, err := f.ReadDir(batch)
			p.seen = len(entries)
			for _, e := range entries {
				switch {
				case e.IsDir():
					p.folders = append(p.folders, e.Name())
				case files && e.Type().IsRegular():
					info, err := dir.Lstat(e.Name())
					if err == nil && !info.Mode().IsRegular() {
						p.others = append(p.others, e.Name())
						continue
					}
					if err != nil {
						if !errors.Is(err, fs.ErrNotExist) {
							p.doubtful = append(p.doubtful, e.Name())
						}
						continue
					}
					p.files = append(p.files, Entry{Name: e.Name(), Size: info.Size(), ModTime: info.ModTime()})
				case files:
					p.others = append(p.others, e.Name())
				}
			}
			if errors.Is(err, io.EOF) {
				p.end, err = true, nil
			}
			return p, err
		}, nil)
		out.Folders, out.Files, out.Doubtful = append(out.Folders, p.folders...), append(out.Files, p.files...), append(out.Doubtful, p.doubtful...)
		out.Others = append(out.Others, p.others...)
		out.Empty = out.Empty && p.seen == 0
		if err != nil {
			return out, err
		}
		if p.end {
			slices.Sort(out.Folders)
			return out, nil
		}
	}
}

// Walk visits a directory and everything below it. A directory that cannot be read
// is reported in its listing and does not end the walk; only a broken connection
// does, because everything after it would look the same. skip leaves out
// directories by name.
func (d *Disk) Walk(ctx context.Context, path string, skip func(name string) bool, visit func(Listing) error) error {
	dir, err := d.enter(ctx, path)
	if err != nil {
		return err
	}
	defer closeRoot(dir)
	return d.walk(ctx, dir, path, 0, skip, visit)
}

func (d *Disk) walk(ctx context.Context, dir *os.Root, path string, depth int, skip func(string) bool, visit func(Listing) error) error {
	list, err := d.list(ctx, dir, path, true)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	list.Err = err
	if err := visit(list); err != nil {
		return err
	}
	if errors.Is(err, ErrTimeout) {
		return err
	}
	for _, name := range list.Folders {
		if Hidden(name) || (skip != nil && skip(name)) {
			continue
		}
		below := path + "/" + name
		if depth >= maxDepth {
			if err := visit(Listing{Path: below, Err: ErrPath}); err != nil {
				return err
			}
			continue
		}
		next, err := d.step(ctx, dir, name, below)
		switch {
		case err == nil:
			err = d.walk(ctx, next, below, depth+1, skip, visit)
			closeRoot(next)
			if err != nil {
				return err
			}
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, ErrMissing):
			// Removed since the listing.
		default:
			if visitErr := visit(Listing{Path: below, Err: err}); visitErr != nil {
				return visitErr
			}
			if errors.Is(err, ErrTimeout) {
				return err
			}
		}
	}
	return nil
}

// Open opens a regular file for reading.
func (d *Disk) Open(ctx context.Context, path string) (*os.File, fs.FileInfo, error) {
	if !Valid(path) {
		return nil, nil, ErrPath
	}
	folder, name := ".", path
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		folder, name = path[:i], path[i+1:]
	}
	dir, err := d.enter(ctx, folder)
	if err != nil {
		return nil, nil, err
	}
	defer closeRoot(dir)
	type opened struct {
		file *os.File
		info fs.FileInfo
	}
	o, err := do(ctx, d, "read", path, func() (opened, error) {
		// Opening a named pipe would wait forever.
		if info, err := dir.Lstat(name); err != nil {
			return opened{}, err
		} else if info.Mode()&fs.ModeSymlink != 0 {
			return opened{}, ErrLink
		} else if !info.Mode().IsRegular() {
			return opened{}, ErrMissing
		}
		f, err := dir.Open(name)
		if err != nil {
			return opened{}, err
		}
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() {
			_ = f.Close()
			return opened{}, errors.Join(err, ErrMissing)
		}
		return opened{f, info}, nil
	}, func(o opened) { closeFile(o.file) })
	return o.file, o.info, err
}

// Readable checks whether the content of a file can be read, with a few bytes from
// its start and its end.
func (d *Disk) Readable(ctx context.Context, path string) error {
	f, info, err := d.Open(ctx, path)
	if err != nil {
		return err
	}
	defer closeFile(f)
	for _, at := range []int64{0, max(0, info.Size()-512)} {
		if _, err := do(ctx, d, "read", path, func() (int, error) {
			n, err := f.ReadAt(make([]byte, 512), at)
			if errors.Is(err, io.EOF) {
				err = nil
			}
			return n, err
		}, nil); err != nil {
			return err
		}
	}
	return nil
}
