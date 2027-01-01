package disk

import (
	"os"
	"syscall"
)

// kinds are the numbers of file systems, see statfs(2).
var kinds = map[uint32]Kind{
	0xEF53:     Local,  // ext2, ext3, ext4
	0x58465342: Local,  // XFS
	0x9123683E: Local,  // Btrfs
	0x2FC12FC1: Local,  // ZFS
	0xCA451A4E: Local,  // bcachefs
	0xF2F52010: Local,  // F2FS
	0x3153464A: Local,  // JFS
	0x52654973: Local,  // ReiserFS
	0x5346544E: Local,  // NTFS
	0x7366746E: Local,  // NTFS3
	0x2011BAB0: Local,  // exFAT
	0x4D44:     Local,  // FAT
	0x6969:     Shared, // NFS
	0xFF534D42: Shared, // CIFS
	0xFE534D42: Shared, // SMB2
	0x517B:     Shared, // SMB
	0x65735546: Shared, // FUSE, such as mergerfs, shfs or rclone
	0x00C36400: Shared, // Ceph
	0x01021997: Shared, // 9P
	0x6A656A63: Shared, // virtiofs of some desktops
}

// pooled are those of which several can have the same free space, as datasets, subvolumes or exports.
var pooled = map[uint32]bool{0x9123683E: true, 0x2FC12FC1: true, 0xCA451A4E: true}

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
		size := uint64(max(fs.Frsize, 0)) //nolint:gosec // not negative
		if size == 0 {
			size = uint64(max(fs.Bsize, 0)) //nolint:gosec // not negative
		}
		number := uint32(fs.Type) //nolint:gosec,unconvert // the numbers have 32 bits
		kind := kinds[number]
		out = Space{Device: st.Dev, Kind: kind, Pooled: kind == Shared || pooled[number], Capacity: bytesOf(fs.Blocks, size), Free: bytesOf(fs.Bavail, size)}
		out.Used = out.Capacity - bytesOf(fs.Bfree, size)
		return nil
	})
	return out, err
}
