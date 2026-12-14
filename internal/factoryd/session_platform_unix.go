//go:build unix

package factoryd

import (
	"os"
	"syscall"
)

// openNoFollow opens path for reading, refusing a symlink in its place:
// a fifo or device would block the open, a symlink pass a read through it.
func openNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) // #nosec G304 -- only hashed, never returned; non-regular files are refused by the caller
}
