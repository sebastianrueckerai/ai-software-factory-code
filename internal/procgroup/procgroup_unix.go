//go:build unix

// Package procgroup starts a command in a process group of its own and
// kills that group whole, so a timeout reaches every process the command
// grew.
package procgroup

import (
	"errors"
	"os/exec"
	"syscall"
	"time"
)

// Own puts cmd in a process group of its own.
func Own(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// Kill kills the process group Own gave the process of cmd.
func Kill(cmd *exec.Cmd) error {
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}

// End asks the process group Own gave the process of cmd to end, and kills
// it once grace has passed or now is closed.
func End(cmd *exec.Cmd, grace time.Duration, now <-chan struct{}) error {
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	over := time.After(grace)
	for {
		select {
		case <-now:
			return Kill(cmd)
		case <-over:
			return Kill(cmd)
		case <-time.After(50 * time.Millisecond):
			if errors.Is(syscall.Kill(-cmd.Process.Pid, 0), syscall.ESRCH) {
				return nil
			}
		}
	}
}
