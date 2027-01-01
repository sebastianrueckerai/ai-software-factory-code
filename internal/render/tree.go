// Package render builds the cluster's objects from the files of the repository
// that describes it, as Flux and Helm do, and names what a change of these
// files does to the objects (Sort). It never reaches the cluster.
//
// It does not see a value that comes from a Secret, a value that Flux fills in
// after the build (postBuild), or an object that a chart reads from the
// cluster. A change of such a reference is a fact of its own.
package render

import (
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"sigs.k8s.io/kustomize/kyaml/filesys"
)

// maxTree bounds the files that a tree may hold, in bytes.
const maxTree = 64 << 20

// tree is a repository's files in memory, so that a build reaches no file
// outside them. read holds the files that a build read.
type tree struct {
	filesys.FileSystem
	files map[string][]byte
	read  map[string]bool
}

// loadTree reads the regular files below dir. A link is left out: a build that
// needs one fails.
func loadTree(dir string) (*tree, error) {
	t := &tree{FileSystem: filesys.MakeFsInMemory(), files: map[string][]byte{}, read: map[string]bool{}}
	size := 0
	err := filepath.WalkDir(dir, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() == ".git" && name != dir {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		b, err := os.ReadFile(name) // #nosec G304 G122 -- a file of the tree that the caller names
		if err != nil {
			return err
		}
		if size += len(b); size > maxTree {
			return fmt.Errorf("the tree holds more than %d MiB", maxTree>>20)
		}
		rel, err := filepath.Rel(dir, name)
		if err != nil {
			return err
		}
		t.files[filepath.ToSlash(rel)] = b
		return t.WriteFile("/"+filepath.ToSlash(rel), b)
	})
	return t, err
}

// ReadFile notes the file that a build reads.
func (t *tree) ReadFile(name string) ([]byte, error) {
	t.read[strings.TrimPrefix(path.Clean("/"+name), "/")] = true
	return t.FileSystem.ReadFile(name)
}

// Confine keeps this process to the files of the tree and to the factory's
// store: Kustomize fetches a remote file with Go's default client and a remote
// directory with the program git, and both are gone afterwards. Only a process
// that does nothing else may call it.
func Confine() error {
	http.DefaultTransport = noNetwork{}
	return os.Setenv("PATH", "")
}

type noNetwork struct{}

func (noNetwork) RoundTrip(req *http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("%s is no file of this repository: copy it in", req.URL.Redacted())
}
