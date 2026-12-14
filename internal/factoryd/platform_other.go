//go:build !unix

package factoryd

import (
	"os"
)

// openNoFollow opens path plainly, following a symlink; the caller's
// regular-file check still refuses fifos and devices.
func openNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY, 0) // #nosec G304 -- only hashed, never returned; non-regular files are refused by the caller
}
