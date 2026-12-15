// Package inroot opens files under an os.Root so that a symlink cannot
// lead out of it on any kernel the code runs on.
package inroot

import (
	"errors"
	"io/fs"
	"os"
	"strconv"
	"strings"
)

// errOutside is the refusal of a file whose descriptor lies outside the root.
var errOutside = errors.New("path escapes from the root")

// Open opens name in root as root.OpenFile does, and refuses the file
// unless its descriptor lies inside root's directory.
func Open(root *os.Root, name string, flag int, perm os.FileMode) (*os.File, error) {
	f, err := root.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err
	}
	// os.Root relies on openat(O_NOFOLLOW|O_DIRECTORY) refusing a symlink;
	// gVisor follows one to a directory, so the descriptor is checked.
	if err := inside(root, f); err != nil {
		return nil, errors.Join(&fs.PathError{Op: "open", Path: name, Err: err}, f.Close())
	}
	return f, nil
}

// FS is root's file system as root.FS gives it, every open through Open.
func FS(root *os.Root) fs.FS { return rootFS{root} }

type rootFS struct{ root *os.Root }

func (r rootFS) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	f, err := Open(r.root, name, os.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	return f, nil
}

func inside(root *os.Root, f *os.File) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close() // #nosec G307 -- a read-only directory's close failure changes no answer
	base, err := fdPath(dir)
	if err != nil {
		return err
	}
	at, err := fdPath(f)
	if err != nil {
		return err
	}
	if at != base && !strings.HasPrefix(at, strings.TrimSuffix(base, "/")+"/") {
		return errOutside
	}
	return nil
}

// fdPath reads where f's descriptor points without Fd, which would make a
// non-blocking file blocking.
func fdPath(f *os.File) (path string, err error) {
	c, err := f.SyscallConn()
	if err != nil {
		return "", err
	}
	if cerr := c.Control(func(fd uintptr) {
		path, err = os.Readlink("/proc/self/fd/" + strconv.FormatUint(uint64(fd), 10))
	}); cerr != nil {
		return "", cerr
	}
	return path, err
}
