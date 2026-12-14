//go:build !unix

package procgroup

import "os/exec"

// Own is a no-op: this platform has no process groups.
func Own(*exec.Cmd) {}

// Kill kills nothing and answers nil: without process groups the command's
// context ends its own process alone.
func Kill(*exec.Cmd) error { return nil }
