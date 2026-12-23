//go:build linux

package probe

import (
	"os/exec"
	"syscall"
)

// restrict makes ffprobe end together with the application.
func restrict(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}
