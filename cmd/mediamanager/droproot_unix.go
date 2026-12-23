//go:build unix

package main

import (
	"fmt"
	"os"
	"syscall"
)

const appID = 65532 // as in container-init

// dropRoot continues as the owner of the data directory. Nothing changes for
// callers that are not root.
func dropRoot(dataDir string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	info, err := os.Stat(dataDir)
	if err != nil {
		return err
	}
	uid, gid := appID, appID
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Uid != 0 {
		uid, gid = int(st.Uid), int(st.Gid)
	}
	if err := syscall.Setgroups(nil); err != nil {
		return fmt.Errorf("drop supplementary groups: %w", err)
	}
	if err := syscall.Setgid(gid); err != nil {
		return fmt.Errorf("drop group: %w", err)
	}
	if err := syscall.Setuid(uid); err != nil {
		return fmt.Errorf("drop root: %w", err)
	}
	syscall.Umask(0o077)
	return nil
}
