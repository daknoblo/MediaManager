package fileops

import (
	"os"
	"slices"

	"golang.org/x/sys/unix"
)

const readOnlyFlag = unix.ST_RDONLY

// The kinds of file systems that belong to network drives of Windows and Samba.
var overwriting = []uint32{0xFF534D42, 0xFE534D42, 0x517B}

// renameExclusive is atomic and fails if the target exists. On network drives of Windows
// and Samba it only looks as if: the system checks the name first and then asks the server
// to replace whatever is there, so a file that appears in between would be lost.
func renameExclusive(fromDir int, from string, toDir int, to string) error {
	var st unix.Statfs_t
	if err := unix.Fstatfs(toDir, &st); err != nil {
		return err
	}
	if slices.Contains(overwriting, uint32(st.Type)) { //nolint:gosec // the numbers have 32 bits
		return unix.ENOSYS
	}
	return unix.Renameat2(fromDir, from, toDir, to, unix.RENAME_NOREPLACE)
}

// forget makes the system read a file from the drive and not from its memory.
func forget(f *os.File) { _ = unix.Fadvise(int(f.Fd()), 0, 0, unix.FADV_DONTNEED) }
