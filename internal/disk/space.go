package disk

import (
	"context"
	"os"
)

// Space is what the file system of a folder says about its size.
type Space struct {
	Device   uint64
	Kind     Kind
	Capacity int64
	Used     int64
	Free     int64 // for everybody, without what is reserved for root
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

// Space asks the file system a folder is on. Nothing is read from the folder itself.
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
		return spaceOf(f)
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
