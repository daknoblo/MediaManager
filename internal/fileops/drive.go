package fileops

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/daknoblo/MediaManager/internal/disk"
)

// Reasons why the drive does not do what it is asked for, besides those of package
// disk. None of them names a file.
var (
	errExists      = errors.New("something of this name is there already")
	errCross       = errors.New("the target is on another drive")
	errUnsupported = errors.New("the drive cannot do this")
	errReadOnly    = errors.New("the drive is mounted for reading only")
	errFull        = errors.New("no space left")
	errName        = errors.New("the drive does not accept the name")
	errInUse       = errors.New("another program uses the file")
	errNotEmpty    = errors.New("the directory is not empty")
)

// ErrReadOnly reports media that are mounted for reading only.
var ErrReadOnly = errReadOnly

// facts are what the drive says about one place.
type facts struct {
	exists  bool
	regular bool
	dir     bool
	size    int64
	modTime int64
	mode    uint32
	links   uint64
	inode   uint64
}

// same reports whether two names belong to one file. No is no proof of the opposite.
func (f facts) same(o facts) bool {
	return f.regular && o.regular && f.links > 1 && o.links > 1 && f.inode == o.inode && f.inode != 0 && f.size == o.size && f.modTime == o.modTime
}

// drive changes files below one root. Every place is reached one directory after the
// other without following symbolic links, so no name leads anywhere else. Nothing here
// overwrites anything but a file this package has made to keep a name free.
//
// An error of a change says nothing about whether it happened. A connection can break
// after the server has done it. Callers have to look.
type drive struct {
	root string
	// limit bounds reading. Changes have none: whoever stops waiting for one does not
	// know what is about to happen, so nothing else may start in the meantime.
	limit  time.Duration
	pauses []time.Duration
	// fault is asked before and after every access. Tests use it to behave like a bad
	// connection, a crash or another program.
	fault func(op, path string, after bool) error
	// changing holds the one change that is going on.
	changing chan struct{}
	patience time.Duration // how long a change may take after the end was announced
}

func newDrive(root string) *drive {
	return &drive{root: root, limit: time.Minute, pauses: []time.Duration{time.Second, 5 * time.Second}, changing: make(chan struct{}, 1), patience: 5 * time.Second}
}

func (d *drive) hook(op, at string, after bool) error {
	if d.fault == nil {
		return nil
	}
	return d.fault(op, at, after)
}

// read runs an access that changes nothing, within the time limit and again if the
// connection is the problem.
func read[T any](ctx context.Context, d *drive, op, at string, fn func() (T, error)) (T, error) {
	for attempt := 0; ; attempt++ {
		v, err := readOnce(ctx, d, op, at, fn)
		if err == nil || attempt >= len(d.pauses) || !disk.Transient(err) {
			return v, err
		}
		select {
		case <-ctx.Done():
			return v, ctx.Err()
		case <-time.After(d.pauses[attempt]):
		}
	}
}

func readOnce[T any](ctx context.Context, d *drive, op, at string, fn func() (T, error)) (T, error) {
	type outcome struct {
		v   T
		err error
	}
	var none T
	if err := ctx.Err(); err != nil {
		return none, err
	}
	if err := d.hook(op, at, false); err != nil {
		return none, classify(err)
	}
	done := make(chan outcome, 1)
	go func() {
		v, err := fn()
		done <- outcome{v, err}
	}()
	timer := time.NewTimer(d.limit)
	defer timer.Stop()
	select {
	case r := <-done:
		if r.err == nil {
			r.err = d.hook(op, at, true)
		}
		return r.v, classify(r.err)
	case <-ctx.Done():
		return none, ctx.Err()
	case <-timer.C:
		return none, disk.ErrTimeout
	}
}

// change runs an access that changes something. It waits until the system answers. When
// the application ends it stops waiting after a while, and the next start finds out what
// has become of it; until then nothing else is changed.
func (d *drive) change(ctx context.Context, op, at string, fn func() error) error {
	select {
	case d.changing <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		<-d.changing
		return err
	}
	if err := d.hook(op, at, false); err != nil {
		<-d.changing
		return classify(err)
	}
	done := make(chan error, 1)
	go func() {
		err := fn()
		<-d.changing
		done <- err
	}()
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		select {
		case err = <-done:
		case <-time.After(d.patience):
			return ctx.Err()
		}
	}
	if err == nil {
		err = d.hook(op, at, true)
	}
	return classify(err)
}

func split(at string) (dir, name string) {
	dir, name = path.Split(at)
	return strings.TrimSuffix(dir, "/"), name
}

// look says what is at a place. A directory above that does not exist means the same as
// a missing file.
func (d *drive) look(ctx context.Context, at string) (facts, error) {
	if !disk.Valid(at) {
		return facts{}, disk.ErrPath
	}
	f, err := read(ctx, d, "look", at, func() (facts, error) { return d.lstat(at) })
	if errors.Is(err, disk.ErrMissing) {
		return facts{}, d.mounted(ctx)
	}
	return f, err
}

// mounted makes sure that something is missing because it is missing, and not because
// the drive is.
func (d *drive) mounted(ctx context.Context) error {
	_, err := read(ctx, d, "root", ".", func() (struct{}, error) { return struct{}{}, d.rootThere() })
	if errors.Is(err, disk.ErrMissing) {
		return disk.ErrRoot
	}
	return err
}

const (
	printPart = 64 << 10
	copyPart  = 1 << 20
)

// printed is look for a file, with a hash of its beginning, middle and end. It opens the
// file, so the answer comes from the server and not from what the system remembers.
func (d *drive) printed(ctx context.Context, at string) (facts, string, error) {
	f, err := d.look(ctx, at)
	if err != nil || !f.exists || !f.regular {
		return f, "", err
	}
	type result struct {
		facts facts
		print string
	}
	r, err := read(ctx, d, "print", at, func() (result, error) {
		file, err := d.openFile(at)
		if err != nil {
			return result{}, err
		}
		defer func() { _ = file.Close() }()
		info, err := fstat(file)
		if err != nil {
			return result{}, err
		}
		h := sha256.New()
		_, _ = fmt.Fprintf(h, "%d\n", info.size)
		places := []int64{0}
		if info.size > printPart {
			places = append(places, max(printPart, info.size/2-printPart/2), max(printPart, info.size-printPart))
		}
		for _, from := range places {
			if _, err := io.Copy(h, io.NewSectionReader(file, from, printPart)); err != nil {
				return result{}, err
			}
		}
		return result{info, hex.EncodeToString(h.Sum(nil)[:16])}, nil
	})
	if errors.Is(err, disk.ErrMissing) {
		return facts{}, "", d.mounted(ctx)
	}
	return r.facts, r.print, err
}

// part reads the next piece of a file. Each attempt has memory of its own: one that took
// too long can still end while the next one is used.
func (d *drive) part(ctx context.Context, file *os.File, at string, offset int64) ([]byte, error) {
	return read(ctx, d, "read", at, func() ([]byte, error) {
		buf := make([]byte, copyPart)
		n, err := file.ReadAt(buf, offset)
		if errors.Is(err, io.EOF) {
			err = nil
		}
		return buf[:n], err
	})
}

// checksum reads a whole file.
func (d *drive) checksum(ctx context.Context, at string) (facts, string, error) {
	f, err := d.look(ctx, at)
	if err != nil || !f.exists || !f.regular {
		return f, "", err
	}
	file, err := read(ctx, d, "open", at, func() (*os.File, error) { return d.openFile(at) })
	if err != nil {
		if errors.Is(err, disk.ErrMissing) {
			return facts{}, "", d.mounted(ctx)
		}
		return facts{}, "", err
	}
	defer disk.Close(file)
	forget(file)
	h := sha256.New()
	for offset := int64(0); ; {
		buf, err := d.part(ctx, file, at, offset)
		if err != nil {
			return facts{}, "", err
		}
		if len(buf) == 0 {
			break
		}
		h.Write(buf)
		offset += int64(len(buf))
	}
	info, err := read(ctx, d, "stat", at, func() (facts, error) { return fstat(file) })
	return info, hex.EncodeToString(h.Sum(nil)), err
}

// list returns the names in a directory, of everything there is.
func (d *drive) list(ctx context.Context, at string) ([]string, error) {
	return read(ctx, d, "list", at, func() ([]string, error) { return d.readNames(at) })
}

// Alike reports whether a drive that does not tell upper from lower case, or composed
// from decomposed letters, would take two names for the same.
func Alike(a, b string) bool {
	return a == b || strings.EqualFold(norm.NFC.String(a), norm.NFC.String(b))
}

// find returns the name in a directory that is taken for the wanted one, or nothing. A
// directory that does not exist contains nothing.
func (d *drive) find(ctx context.Context, at, name string) (string, error) {
	names, err := d.list(ctx, at)
	if errors.Is(err, disk.ErrMissing) {
		return "", d.mounted(ctx)
	}
	if err != nil {
		return "", err
	}
	found := ""
	for _, n := range names {
		if n == name {
			return n, nil
		}
		if Alike(n, name) {
			found = n
		}
	}
	return found, nil
}

// provide makes sure that a directory exists and returns its path with the spelling the
// drive uses. The directories above it down to a folder have to exist.
func (d *drive) provide(ctx context.Context, folder, at string) (string, error) {
	if at == folder {
		return at, nil
	}
	rest, ok := strings.CutPrefix(at, folder+"/")
	if !ok {
		return "", disk.ErrPath
	}
	now := folder
	for part := range strings.SplitSeq(rest, "/") {
		there, err := d.find(ctx, now, part)
		if err != nil {
			return "", err
		}
		next := now + "/" + part
		if there != "" {
			next = now + "/" + there
			f, err := d.look(ctx, next)
			if err != nil {
				return "", err
			}
			if !f.dir {
				return "", errExists
			}
		} else if err := d.change(ctx, "mkdir", next, func() error { return d.mkdir(next) }); err != nil {
			// Whatever went wrong, what counts is whether it is there now.
			if f, lookErr := d.look(ctx, next); lookErr != nil || !f.dir {
				return "", errors.Join(err, lookErr)
			}
		}
		now = next
	}
	return now, nil
}

// copy writes a copy of a file to a new place and returns the hash of what it read. The
// copy is on the drive when it returns.
func (d *drive) copy(ctx context.Context, from, to string, want facts) (string, error) {
	in, err := read(ctx, d, "open", from, func() (*os.File, error) { return d.openFile(from) })
	if err != nil {
		return "", err
	}
	defer disk.Close(in)
	var out *os.File
	if err := d.change(ctx, "create", to, func() (err error) { out, err = d.create(to, want.mode); return err }); err != nil {
		if out != nil {
			disk.Close(out)
		}
		return "", err
	}
	closed := false
	defer func() {
		if !closed {
			disk.Close(out)
		}
	}()
	h := sha256.New()
	for offset := int64(0); ; {
		buf, err := d.part(ctx, in, from, offset)
		if err != nil {
			return "", err
		}
		if len(buf) == 0 {
			break
		}
		h.Write(buf)
		if err := d.change(ctx, "write", to, func() error { _, err := out.WriteAt(buf, offset); return err }); err != nil {
			return "", err
		}
		offset += int64(len(buf))
	}
	// The time belongs to the content. Not every drive lets it be set.
	_ = d.change(ctx, "times", to, func() error { return setTime(out, want.modTime) })
	if err := d.change(ctx, "sync", to, out.Sync); err != nil {
		return "", err
	}
	closed = true
	if err := d.change(ctx, "close", to, out.Close); err != nil {
		return "", err
	}
	after, err := read(ctx, d, "stat", from, func() (facts, error) { return fstat(in) })
	if err != nil {
		return "", err
	}
	if after.size != want.size || after.modTime != want.modTime {
		return "", errChangedMeanwhile
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// pathPair separates two paths for the test hook.
const pathPair = " -> "

var errChangedMeanwhile = errors.New("the file changed while it was read")

// move gives a file another name. It fails if the name is taken.
func (d *drive) move(ctx context.Context, from, to string) error {
	return d.change(ctx, "rename", from+pathPair+to, func() error { return d.rename(from, to) })
}

// link gives a file a second name. It fails if the name is taken.
func (d *drive) link(ctx context.Context, from, to string) error {
	return d.change(ctx, "link", from+pathPair+to, func() error { return d.hardlink(from, to) })
}

// reserve takes a name with a file that says so. It fails if the name is taken.
func (d *drive) reserve(ctx context.Context, at, text string) (made bool, err error) {
	err = d.change(ctx, "reserve", at, func() (err error) { made, err = d.occupy(at, text); return err })
	if ctx.Err() != nil {
		return false, ctx.Err() // it may still be going on
	}
	return made, err
}

// says reports whether a file only holds this text. Without the file it does not.
func (d *drive) says(ctx context.Context, at, text string) (bool, error) {
	now, err := read(ctx, d, "peek", at, func() (string, error) { return d.peek(at) })
	if errors.Is(err, disk.ErrMissing) {
		return false, d.mounted(ctx)
	}
	return err == nil && now == text, err
}

// fill gives a file a name that was reserved.
func (d *drive) fill(ctx context.Context, from, to, text string) error {
	return d.change(ctx, "replace", from+pathPair+to, func() error { return d.renameOver(from, to, text) })
}

// hide gives a file a name nobody else can have, because it is random. That works on
// drives as well that cannot rename without the risk of overwriting.
func (d *drive) hide(ctx context.Context, from, to string) error {
	err := d.move(ctx, from, to)
	if !errors.Is(err, errUnsupported) {
		return err
	}
	f, err := d.look(ctx, to)
	if err != nil {
		return err
	}
	if f.exists {
		return errExists
	}
	return d.change(ctx, "hide", from+pathPair+to, func() error { return d.renameRandom(from, to) })
}

// remove deletes one file for good.
func (d *drive) remove(ctx context.Context, at string) error {
	return d.change(ctx, "unlink", at, func() error { return d.unlink(at) })
}

// tidy removes a directory if it is empty. The drive itself refuses if it is not.
func (d *drive) tidy(ctx context.Context, at string) error {
	return d.change(ctx, "rmdir", at, func() error { return d.rmdir(at) })
}

// flush makes the names in a directory durable, where the drive can do that.
func (d *drive) flush(ctx context.Context, at string) {
	_ = d.change(ctx, "syncdir", at, func() error { return d.syncDir(at) })
}
