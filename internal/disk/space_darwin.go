package disk

import (
	"os"
	"syscall"
)

var kinds = map[string]Kind{"apfs": Local, "hfs": Local, "exfat": Local, "msdos": Local, "smbfs": Shared, "nfs": Shared, "macfuse": Shared}

func spaceOf(f *os.File) (Space, error) {
	var out Space
	err := control(f, func(fd int) error {
		var fs syscall.Statfs_t
		if err := syscall.Fstatfs(fd, &fs); err != nil {
			return err
		}
		var st syscall.Stat_t
		if err := syscall.Fstat(fd, &st); err != nil {
			return err
		}
		name := ""
		for _, c := range fs.Fstypename {
			if c == 0 {
				break
			}
			name += string(rune(c))
		}
		size := uint64(fs.Bsize)
		out = Space{Device: uint64(uint32(st.Dev)), Kind: kinds[name], Pooled: name == "apfs" || kinds[name] == Shared, Capacity: bytesOf(fs.Blocks, size), Free: bytesOf(fs.Bavail, size)} //nolint:gosec // only compared
		out.Used = out.Capacity - bytesOf(fs.Bfree, size)
		return nil
	})
	return out, err
}
