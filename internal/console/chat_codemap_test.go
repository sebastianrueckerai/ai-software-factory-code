package console

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// codemapOnPath builds cmd/codemap into a temporary directory first on
// PATH for t. codemap links tree-sitter's C: without cgo t is skipped.
func codemapOnPath(t *testing.T) {
	t.Helper()
	if out, err := exec.Command("go", "env", "CGO_ENABLED").Output(); err != nil || strings.TrimSpace(string(out)) != "1" {
		t.Skipf("skipped: codemap links tree-sitter's C and go env CGO_ENABLED is %q (CGO_ENABLED=0 or no C compiler), err %v", bytes.TrimSpace(out), err)
	}
	dir := t.TempDir()
	build := exec.Command("go", "build", "-o", filepath.Join(dir, "codemap"), "./cmd/codemap")
	build.Dir = "../.."
	build.Env = append(os.Environ(), "CGO_ENABLED=1")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/codemap: %v\n%s", err, out)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// codemapFixture is internal/codemap's fixture module as Forgejo's
// archive holds it.
func codemapFixture(t *testing.T) []byte {
	t.Helper()
	const root = "../codemap/testdata/mod"
	var files [][2]string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		src, err := os.ReadFile(p)
		rel, _ := filepath.Rel(root, p)
		files = append(files, [2]string{filepath.ToSlash(rel), string(src)})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return tgz(t, files...)
}

// The outline and uses reads pipe the ref's tarball to codemap: the
// results are internal/codemap's with the chat's footers, a refusal of
// codemap's is the read's result and names file, from and to for the
// sandbox's offset and limit, a tarball codemap cannot read fails the
// call with codemap's error line, and a code outline ends with codemap's
// own line on its lines, no footer after it.
func TestChatOutlineAndUsesReads(t *testing.T) {
	codemapOnPath(t)
	r, g := newReadsRig(t)
	r.fg.archives = map[string][]byte{"main": codemapFixture(t), "junk": []byte("package x\n")}
	equal(t, "the code map reads", reads(t, r, g,
		"outline", `{"ref":"main","path":"a/a.go"}`,
		"uses", `{"ref":"main","symbol":"Store.Add"}`,
		"outline", `{"ref":"main","path":"go.mod"}`,
		"outline", `{"ref":"main","path":"-x.go"}`,
		"uses", `{"ref":"main","symbol":"main","depth":4}`,
		"outline", `{"ref":"junk","path":"a/a.go"}`,
		"outline", `{"ref":"main","path":"a/a.go:17","detail":"code"}`,
	), []string{
		`a/a.go: 27 lines, 5 declarations
  8-8  type Store struct  used 1
  10-13  const (Max, min)
  16-22  func (s *Store) Add(v string) error  used 0 ~1
  24-24  func (s *Store) check() error  used 1
  27-27  func New() *Store  used 1
A body: file with from and to at a range's first and last line. Callers and callees: uses "path:line".
`,
		`func (s *Store) Add(v string) error
a/a.go:16-22
used by 1, and 1 test:
  1 ~  cmd/main.go:10-19  func main  at 12
  2 ~  a/a_test.go:5-9  func TestAdd  at 6  (test)
uses 2:
  3  b/b.go:6-6  func Full  at 18
  4  a/a.go:24-24  func (s *Store) check  at 21
~ marks a match by name only.
A body: file with from and to at a range's first and last line.
`,
		"outline reads Go, TypeScript, JavaScript and Python. go.mod has 1 line: read it with file, from and to, or grep it.\n",
		"no -x.go in the tree. Near: go.mod.\n",
		"depth is 1, 2 or 3.\n",
		"Refused: The action failed: codemap: the tarball does not read: gzip: invalid header. Try the call again, or read the board to see the factory's state.",
		`a/a.go:16-22  func (s *Store) Add(v string) error  used 0 ~1
16	func (s *Store) Add(v string) error {
17-19		if len(s.items) >= Max { return b.Full(v) }
20		s.items = append(s.items, v)
21		return s.check()
22	}
Compact form: comments and blank lines are out, and a guard is on one line. Read the range before an edit.
`,
	})
}

// The refusals ahead of codemap name a missing argument, a ref with no
// archive and an archive over the read limit with the calling tool.
func TestChatOutlineAndUsesRefusals(t *testing.T) {
	r, _ := newReadsRig(t)
	r.fg.archives = map[string][]byte{"big": bytes.Repeat([]byte{0}, 100<<20+1)}
	var codes []int
	var sentences []string
	for _, c := range []struct {
		tool string
		in   toolInput
	}{
		{"outline", toolInput{}},
		{"uses", toolInput{Ref: "main"}},
		{"outline", toolInput{Ref: "nope"}},
		{"uses", toolInput{Ref: "big", Symbol: "main"}},
	} {
		code, sentence := refused(t, r, c.tool, c.in)
		codes = append(codes, code)
		sentences = append(sentences, sentence)
	}
	equal(t, "the refusal statuses", codes, []int{400, 400, 404, 413})
	equal(t, "the refusals", sentences, []string{
		"The outline read needs a ref.",
		"The uses read needs a symbol and a ref.",
		"There is no archive at nope.",
		"The archive of big is over the uses read's limit of 100.0 MiB.",
	})
}

// Without codemap on factoryd's PATH the read fails and names it.
func TestChatOutlineWithoutCodemap(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	r, g := newReadsRig(t)
	r.fg.archives = map[string][]byte{"main": tgz(t, [2]string{"a.go", "package a\n"})}
	equal(t, "the read", reads(t, r, g, "outline", `{"ref":"main","path":"a.go"}`), []string{
		`Refused: The action failed: codemap is not on factoryd's PATH: exec: "codemap": executable file not found in $PATH. Try the call again, or read the board to see the factory's state.`,
	})
}
