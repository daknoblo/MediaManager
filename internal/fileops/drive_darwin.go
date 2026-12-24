package fileops

import (
	"os"

	"golang.org/x/sys/unix"
)

const readOnlyFlag = unix.MNT_RDONLY

func renameExclusive(fromDir int, from string, toDir int, to string) error {
	return unix.RenameatxNp(fromDir, from, toDir, to, unix.RENAME_EXCL)
}

func forget(*os.File) {}
