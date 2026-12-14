//go:build unix

// Package procgroup starts a command in a process group of its own and
// kills that group whole, so a timeout reaches every process the command
// grew.
package procgroup

import (
	"os/exec"
	"syscall"
)

// Own puts cmd in a process group of its own.
func Own(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// Kill kills the process group Own gave the process of cmd.
func Kill(cmd *exec.Cmd) error {
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
