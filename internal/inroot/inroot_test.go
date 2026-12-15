package inroot_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/inroot"
)

func TestFSStaysInRoot(t *testing.T) {
	tmp := t.TempDir()
	root, outside := filepath.Join(tmp, "root"), filepath.Join(tmp, "outside")
	for _, d := range []string{filepath.Join(root, "sub"), outside} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{filepath.Join(root, "sub", "f"): "in", filepath.Join(outside, "secret"): "SECRET"} {
		if err := os.WriteFile(name, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{"in": "sub", "out": outside, "pw": filepath.Join(outside, "secret")} {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, c := range []struct{ name, want string }{
		{"sub/f", "in"},
		{"in/f", "in"},
		{"out/secret", ""},
		{"pw", ""},
	} {
		b, err := fs.ReadFile(inroot.FS(r), c.name)
		if string(b) != c.want || (err == nil) != (c.want != "") {
			t.Errorf("%s: read %q, err %v, want %q", c.name, b, err, c.want)
		}
	}
}
