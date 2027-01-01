package disk

import (
	"context"
	"errors"
	"io"
	"os"
)

// Space is what the file system of a folder says about its size.
type Space struct {
	Device   uint64
	Kind     Kind
	Pooled   bool // other file systems can share its free space
	Capacity int64
	Used     int64
	Free     int64 // for everybody, without what is reserved for root
	Empty    bool  // nothing is in the folder, as if its drive was not mounted
}

// Kind says how far the numbers of a file system can be trusted.
type Kind int

const (
	// Unknown file systems and those in memory say nothing useful.
	Unknown Kind = iota
	// Local drives know their free space.
	Local
	// Shared drives pass on what a server or a union of drives says. Some invent it.
	Shared
)

// Space asks the file system a folder is on. Of the folder itself only the
// first name is read.
func (d *Disk) Space(ctx context.Context, path string) (Space, error) {
	dir, err := d.enter(ctx, path)
	if err != nil {
		return Space{}, err
	}
	defer closeRoot(dir)
	return do(ctx, d, "space", path, func() (Space, error) {
		f, err := dir.Open(".")
		if err != nil {
			return Space{}, err
		}
		defer closeFile(f)
		space, err := spaceOf(f)
		if err != nil {
			return Space{}, err
		}
		if _, err := f.Readdirnames(1); errors.Is(err, io.EOF) {
			space.Empty = true
		} else if err != nil {
			return Space{}, err
		}
		return space, nil
	}, nil)
}

// control runs fn with the descriptor of an open file.
func control(f *os.File, fn func(fd int) error) error {
	raw, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var inner error
	if err := raw.Control(func(fd uintptr) { inner = fn(int(fd)) }); err != nil { //nolint:gosec // descriptors are small
		return err
	}
	return inner
}

// bytesOf multiplies without running over.
func bytesOf(blocks, size uint64) int64 {
	const most = 1 << 62
	if size == 0 || blocks > most/size {
		return -1
	}
	return int64(blocks * size) //nolint:gosec // checked above
}
