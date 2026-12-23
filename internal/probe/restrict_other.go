//go:build !linux

package probe

import "os/exec"

func restrict(*exec.Cmd) {}
