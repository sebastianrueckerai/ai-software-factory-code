package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const fixture = "../../internal/codemap/testdata/mod"

const aGo = `a/a.go: 27 lines, 5 declarations
  8-8  type Store struct  used 1
  10-13  const (Max, min)
  16-22  func (s *Store) Add(v string) error  used 0 ~1
  24-24  func (s *Store) check() error  used 1
  27-27  func New() *Store  used 1
`

const outlineEnd = `A body: read the file with offset at a range's first line. Callers and callees: uses "path:line".` + "\n"

// tgz is the fixture as Forgejo's archive holds it: every path under one
// top directory, after git archive's global header.
func tgz(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeXGlobalHeader, PAXRecords: map[string]string{"comment": "abc"}}); err != nil {
		t.Fatal(err)
	}
	err := filepath.WalkDir(fixture, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(fixture, p)
		if err := tw.WriteHeader(&tar.Header{Name: "repo-abc/" + filepath.ToSlash(rel), Mode: 0o644, Size: int64(len(src))}); err != nil {
			return err
		}
		_, err = tw.Write(src)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestRun(t *testing.T) {
	for _, c := range []struct {
		name   string
		args   []string
		stdin  []byte
		code   int
		stdout string
	}{
		{"file", []string{"outline", "a/a.go"}, nil, 0, aGo + outlineEnd},
		{"directory", []string{"outline", "-detail", "names", "-from", "2", "."}, nil, 0, `.: 6 files (3 Go, 2 TypeScript, 1 Python), 79 lines, 16 declarations (tests left out)
dirs: a/ 1 file, b/ 1 file, cmd/ 1 file, tools/ 1 file, web/ 2 files
links:
  cmd/ -> a/, b/
  a/ -> b/
most used, 2-15 of 15:
  2  used 1  a/a.go:24-24  method Store.check
  3  used 1  a/a.go:27-27  func New
  4  used 1  b/b.go:6-6  func Full
  5  used 1  b/b.go:8-8  type Closer
  6  used 1  tools/x.py:1-3  func load
  7  used 1  web/app.ts:4-11  type App
  8  used 1  web/app.ts:10-10  method App.clean
  9  used 1  web/util.ts:1-3  func fmtName
  10  used 0 ~1  a/a.go:16-22  method Store.Add
  11  used 0 ~1  b/b.go:10-10  method Closer.Close
  12  used 0 ~1  web/app.ts:6-9  method App.title
  13  used 0  cmd/main.go:10-19  func main
  14  used 0  tools/x.py:6-7  func run
  15  used 0  web/app.ts:13-13  func start
` + outlineEnd},
		{"uses", []string{"uses", "-depth", "2", "main"}, nil, 0, `func main()
cmd/main.go:10-19
used by 0:
uses 4, depth 2:
  1  a/a.go:27-27  func New  at 11
    2  a/a.go:8-8  type Store  at 27
  3 ~  a/a.go:16-22  func (s *Store) Add  at 12
  4  b/b.go:8-8  type Closer  at 15
  5 ~  b/b.go:10-10  func (Closer) Close  at 16
~ marks a match by name only.
A body: read the file with offset at a range's first line.
`},
		{"code", []string{"outline", "-detail", "code", "a/a.go:17"}, nil, 0, `a/a.go:16-22  func (s *Store) Add(v string) error  used 0 ~1
16	func (s *Store) Add(v string) error {
17-19		if len(s.items) >= Max { return b.Full(v) }
20		s.items = append(s.items, v)
21		return s.check()
22	}
Compact form: comments and blank lines are out, and a guard is on one line. Read the range before an edit.
`},
		{"footer", []string{"-footer", "A body: file with from.", "outline", "a/a.go"}, nil, 0, aGo + "A body: file with from.\n"},
		{"refusal", []string{"outline", "nope.go"}, nil, 1, "no \"nope.go\" in the tree. Near: go.mod.\n"},
		{"dash path", []string{"outline", "--", "-x"}, nil, 1, "no \"-x\" in the tree. Near: go.mod.\n"},
		{"read", []string{"-read", "file, from and to", "outline", "go.mod"}, nil, 1,
			"outline reads Go, TypeScript, JavaScript and Python. go.mod has 1 line: read it with file, from and to, or grep it.\n"},
		{"terminator", []string{"outline", "--", "a/a.go"}, nil, 0, aGo + outlineEnd},
		{"package refusal", []string{"uses", "-depth", "4", "main"}, nil, 1, "depth is 1, 2 or 3.\n"},
		{"tar", []string{"-tar", "outline", "a/a.go"}, tgz(t), 0, aGo + outlineEnd},
		{"bad tar", []string{"-tar", "outline", "a/a.go"}, []byte("package x\n"), 2, ""},
		{"no command", nil, nil, 2, ""},
		{"unknown command", []string{"bogus"}, nil, 2, ""},
		{"no path", []string{"outline"}, nil, 2, ""},
		{"two symbols", []string{"uses", "main", "New"}, nil, 2, ""},
		{"bad flag", []string{"uses", "-from", "x", "main"}, nil, 2, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(c.args, bytes.NewReader(c.stdin), &stdout, &stderr, fixture)
			if code != c.code || stdout.String() != c.stdout {
				t.Errorf("codemap %s: exit %d, want %d\n%s\nwant:\n%s\nerror output: %s", strings.Join(c.args, " "), code, c.code, stdout.String(), c.stdout, stderr.String())
			}
			if wantErr := c.code == 2; (stderr.Len() > 0) != wantErr {
				t.Errorf("codemap %s: error output %q", strings.Join(c.args, " "), stderr.String())
			}
		})
	}
}

// A tree over the index's 32 MiB of code is a refusal, exit 1.
func TestOverTheBudget(t *testing.T) {
	dir := t.TempDir()
	for i := range 33 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%d.go", i)), bytes.Repeat([]byte("\n"), 1<<20), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var stdout, stderr bytes.Buffer
	want := "the tree holds over 32 MiB of code: outline and uses index up to 32 MiB of code. grep it, and read ranges with offset and limit.\n"
	if code := run([]string{"outline", "f1.go"}, nil, &stdout, &stderr, dir); code != 1 || stdout.String() != want {
		t.Errorf("codemap outline over the budget: exit %d\n%s\nwant exit 1:\n%s\nerror output: %s", code, stdout.String(), want, stderr.String())
	}
}

// A run past runLimit, counted from its start, is a refusal, exit 1.
func TestRunLimit(t *testing.T) {
	defer func(d time.Duration) { runLimit = d }(runLimit)
	runLimit = time.Nanosecond
	var stdout, stderr bytes.Buffer
	want := "indexing the tree took over 1ns: outline and uses stop there. grep it, and read ranges with file, from and to.\n"
	if code := run([]string{"-read", "file, from and to", "uses", "main"}, nil, &stdout, &stderr, fixture); code != 1 || stdout.String() != want {
		t.Errorf("codemap uses past runLimit: exit %d\n%s\nwant exit 1:\n%s\nerror output: %s", code, stdout.String(), want, stderr.String())
	}
}

func TestUsageNamesBothCommands(t *testing.T) {
	var stderr bytes.Buffer
	if run([]string{"bogus"}, nil, io.Discard, &stderr, fixture) != 2 {
		t.Fatal("bogus: want exit 2")
	}
	for _, want := range []string{"outline [-detail names|signatures|docs|code] [-from N] PATH", "uses [-depth N] [-from N] SYMBOL"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("usage %q lacks %q", stderr.String(), want)
		}
	}
}
