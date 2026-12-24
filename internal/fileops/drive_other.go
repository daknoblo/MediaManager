//go:build unix && !linux && !darwin

package fileops

import (
	"os"

	"golang.org/x/sys/unix"
)

const readOnlyFlag = 1

// Without a way to rename that never overwrites, files get a second name instead.
func renameExclusive(int, string, int, string) error { return unix.ENOSYS }

func forget(*os.File) {}
