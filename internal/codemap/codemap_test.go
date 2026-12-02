package codemap

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func mem(files ...string) iter.Seq2[string, []byte] {
	return func(yield func(string, []byte) bool) {
		for i := 0; i < len(files); i += 2 {
			if !yield(files[i], []byte(files[i+1])) {
				return
			}
		}
	}
}

func outline(t *testing.T, x *Index, path string, d Detail, from int) string {
	t.Helper()
	got, err := x.Outline(path, d, from)
	if err != nil {
		t.Fatalf("Outline(%q, %q, %d): %v", path, d, from, err)
	}
	return got
}

func check(t *testing.T, x *Index, path string, d Detail, want string) {
	t.Helper()
	if got := outline(t, x, path, d, 0); got != want {
		t.Errorf("Outline(%q, %q):\n%s\nwant:\n%s", path, d, got, want)
	}
}

func TestOutlineFile(t *testing.T) {
	x := Build(t.Context(), Dir(t.Context(), "testdata/mod"))
	check(t, x, "a/a.go", "", `a/a.go: 27 lines, 5 declarations
  8-8  type Store struct  used 1
  10-13  const (Max, min)
  16-22  func (s *Store) Add(v string) error  used 0 ~1
  24-24  func (s *Store) check() error  used 1
  27-27  func New() *Store  used 1`)
	check(t, x, "web/app.ts", "", `web/app.ts: 13 lines, 4 declarations
  4-11  export class App  used 1
  6-9  title(): string  used 0 ~1
  10-10  clean(): string  used 1
  13-13  export const start = (a: App): string =>  used 0`)
	check(t, x, "tools/x.py", Signatures, `tools/x.py: 7 lines, 2 declarations
  1-3  def load(path):  used 1
  6-7  def run():  used 0`)
	check(t, x, "b/b.go", "", `b/b.go: 10 lines, 3 declarations
  6-6  func Full(v string) error  used 1
  8-8  type Closer struct  used 1
  10-10  func (Closer) Close() error  used 0 ~1`)
	check(t, x, "cmd/main.go", "", `cmd/main.go: 19 lines, 1 declaration
  10-19  func main()  used 0`)
	check(t, x, "web/util.ts", "", `web/util.ts: 3 lines, 1 declaration
  1-3  export function fmtName(n: string): string  used 1`)
	check(t, x, "a/a_test.go", "", `a/a_test.go: 9 lines, 1 declaration
  5-9  func TestAdd(t *testing.T)  used 0`)

	check(t, x, "a/a.go", Names, `a/a.go: 27 lines, 5 declarations
  8-8  type Store  used 1
  10-13  const (Max, min)
  16-22  method Store.Add  used 0 ~1
  24-24  method Store.check  used 1
  27-27  func New  used 1`)
	check(t, x, "web/app.ts", Names, `web/app.ts: 13 lines, 4 declarations
  4-11  type App  used 1
  6-9  method App.title  used 0 ~1
  10-10  method App.clean  used 1
  13-13  func start  used 0`)
	check(t, x, "tools/x.py", Names, `tools/x.py: 7 lines, 2 declarations
  1-3  func load  used 1
  6-7  func run  used 0`)

	check(t, x, "a/a.go", Docs, `a/a.go: 27 lines, 5 declarations
  8-8  type Store struct  used 1
      Store keeps items.
  10-13  const (Max, min)
  16-22  func (s *Store) Add(v string) error  used 0 ~1
      Add puts v in the store.
  24-24  func (s *Store) check() error  used 1
  27-27  func New() *Store  used 1
      New makes a store.`)
	check(t, x, "web/app.ts", Docs, `web/app.ts: 13 lines, 4 declarations
  4-11  export class App  used 1
      App holds the page state.
  6-9  title(): string  used 0 ~1
  10-10  clean(): string  used 1
  13-13  export const start = (a: App): string =>  used 0`)
	check(t, x, "tools/x.py", Docs, `tools/x.py: 7 lines, 2 declarations
  1-3  def load(path):  used 1
      Load reads a file.
  6-7  def run():  used 0`)

	for path, test := range map[string]bool{"a/a.go": false, "a/a_test.go": true, "tools/x.py": false} {
		for _, d := range x.files[path].decls {
			if d.Test != test {
				t.Errorf("%s %s: Test %v, want %v", path, d.Name, d.Test, test)
			}
		}
	}
}

func TestDeclText(t *testing.T) {
	x := Build(t.Context(), mem(
		"t.go", `package x

type I interface{ M() }

type (
	// A is a number.
	A int
	B = string
)

type F func(aaaaaaaaaa, bbbbbbbbbb, cccccccccc, dddddddddd, eeeeeeeeee int) error

var x, y = 1, 2

const Max = 3

func (g *G[T]) M() {}
`,
		"m.py", `@dec
class A(B):
    """Doc
    more"""

    @property
    def p(self) -> int:
        return 1
`,
		"z.js", `/**
 * Box holds a value.
 */
class Box {
  v = 1
  read = () => this.v
  set(v) { this.v = v }
}
let n = 1, m = 2
const k = function (a) { return a }
`,
		"s.ts", `export interface Shape { area(): number }
export type Id = string
export enum Color { Red }
export abstract class Base {
  abstract name(): string
  hello(): string { return "hi" }
}
`,
		"v.tsx", "export function View() { return <div /> }",
		"c.go", "package x\n\nvar n = 1 // one\nfunc F() {}\n",
		"d.go", `package x

//go:embed x.txt
var data string

//nolint:gocyclo
// Run runs.
func Run() {}

// Stop stops.
//
//go:noinline
func Stop() {}

//
// Go goes.
func Go() {}
`,
		"e.ts", "export const x = 1\nconst a = () => 1, b = 2\nexport let p = 1, q = function () {}\n",
		"v.py", "X = 1\n\n\ndef f():\n    pass\n",
	))
	check(t, x, "c.go", Docs, `c.go: 4 lines, 2 declarations
  3-3  var n = 1
  4-4  func F()  used 0`)
	check(t, x, "d.go", Docs, `d.go: 17 lines, 4 declarations
  4-4  var data string
  8-8  func Run()  used 0
      Run runs.
  13-13  func Stop()  used 0
      Stop stops.
  17-17  func Go()  used 0
      Go goes.`)
	check(t, x, "e.ts", "", `e.ts: 3 lines, 5 declarations
  1-1  export const x = 1
  2-2  const a = () =>  used 0
  2-2  const b = 2
  3-3  export let p = 1
  3-3  export let q = function ()  used 0`)
	check(t, x, "e.ts", Names, `e.ts: 3 lines, 5 declarations
  1-1  const x
  2-2  func a  used 0
  2-2  const b
  3-3  var p
  3-3  func q  used 0`)
	check(t, x, "v.py", "", `v.py: 5 lines, 2 declarations
  1-1  X = 1
  4-5  def f():  used 0`)
	check(t, x, "v.py", Names, `v.py: 5 lines, 2 declarations
  1-1  var X
  4-5  func f  used 0`)
	check(t, x, "t.go", Docs, `t.go: 17 lines, 7 declarations
  3-3  type I interface  used 0
  7-7  type A int  used 0
      A is a number.
  8-8  type B = string  used 0
  11-11  type F func(aaaaaaaaaa, bbbbbbbbbb, cccccccccc, dddddddddd, eeeeeeeeee int) error  used 0
  13-13  var (x, y)
  15-15  const Max = 3
  17-17  func (g *G[T]) M()  used 0`)
	check(t, x, "t.go", Names, `t.go: 17 lines, 7 declarations
  3-3  type I  used 0
  7-7  type A  used 0
  8-8  type B  used 0
  11-11  type F  used 0
  13-13  var (x, y)
  15-15  const Max
  17-17  method G.M  used 0`)
	check(t, x, "t.go:17", Names, `t.go: 17 lines, 7 declarations
  17-17  method G.M  used 0`)
	check(t, x, "m.py", Docs, `m.py: 8 lines, 2 declarations
  1-8  @dec class A(B):  used 0
      Doc
  6-8  @property def p(self) -> int:  used 0`)
	check(t, x, "m.py", Names, `m.py: 8 lines, 2 declarations
  1-8  type A  used 0
  6-8  method A.p  used 0`)
	check(t, x, "z.js", Docs, `z.js: 10 lines, 6 declarations
  4-8  class Box  used 0
      Box holds a value.
  6-6  read = () =>  used 0
  7-7  set(v)  used 0
  9-9  let n = 1
  9-9  let m = 2
  10-10  const k = function (a)  used 0`)
	check(t, x, "z.js", Names, `z.js: 10 lines, 6 declarations
  4-8  type Box  used 0
  6-6  method Box.read  used 0
  7-7  method Box.set  used 0
  9-9  var n
  9-9  var m
  10-10  func k  used 0`)
	check(t, x, "s.ts", "", `s.ts: 7 lines, 5 declarations
  1-1  export interface Shape  used 0
  2-2  export type Id = string  used 0
  3-3  export enum Color  used 0
  4-7  export abstract class Base  used 0
  6-6  hello(): string  used 0`)
	check(t, x, "v.tsx", "", `v.tsx: 1 line, 1 declaration
  1-1  export function View()  used 0`)
}

func TestTestFiles(t *testing.T) {
	for p, want := range map[string]bool{
		"a/a_test.go":  true,
		"a/a.go":       false,
		"a/test_a.go":  false,
		"p/test_x.py":  true,
		"p/x_test.py":  true,
		"p/xtest.py":   false,
		"w/a.test.ts":  true,
		"w/a.spec.tsx": true,
		"w/a.test.js":  true,
		"w/test.ts":    false,
	} {
		if got := langOf(p).test(path.Base(p)); got != want {
			t.Errorf("%s: test %v, want %v", p, got, want)
		}
	}
}

func TestOutlineOne(t *testing.T) {
	x := Build(t.Context(), Dir(t.Context(), "testdata/mod"))
	check(t, x, "a/a.go:17", "", `a/a.go: 27 lines, 5 declarations
  16-22  func (s *Store) Add(v string) error  used 0 ~1`)
	check(t, x, "web/app.ts:7", "", `web/app.ts: 13 lines, 4 declarations
  6-9  title(): string  used 0 ~1`)
	check(t, x, "web/app.ts:5", "", `web/app.ts: 13 lines, 4 declarations
  4-11  export class App  used 1`)
	check(t, x, "a/a.go:6", "", `a/a.go: 27 lines, 5 declarations
  8-8  type Store struct  used 1`)
	check(t, x, "a/a.go:16-22", "", `a/a.go: 27 lines, 5 declarations
  16-22  func (s *Store) Add(v string) error  used 0 ~1`)
}

func TestOutlineRefusals(t *testing.T) {
	x := Build(t.Context(), Dir(t.Context(), "testdata/mod"))
	for _, c := range []struct {
		path string
		d    Detail
		from int
		want string
	}{
		{"a/a.gp", "", 0, `no "a/a.gp" in the tree. Near: a/a.go.`},
		{"a\nb.go", "", 0, `no "a\nb.go" in the tree. Near: go.mod.`},
		{strings.Repeat("x", 300), "", 0, `no "` + strings.Repeat("x", 200) + `…" in the tree. Near: go.mod.`},
		{"go.mod", "", 0, "outline reads Go, TypeScript, JavaScript and Python. go.mod has 1 line: read it with offset and limit, or grep it."},
		{"a/a.go", "", 9, "5 items, from 9 is past the last."},
		{"a/a.go", "full", 0, "detail is names, signatures, docs or code."},
		{"a/a.go:3", "", 0, "a/a.go:3 is in no declaration. Nearest: a/a.go:8 type Store."},
		{"a:5", "", 0, "a/ is a directory: send a file's path:line."},
		{"a:5", Code, 0, "a/ is a directory: send a file's path:line."},
	} {
		_, err := x.Outline(c.path, c.d, c.from)
		var r *Refusal
		if !errors.As(err, &r) || r.Text != c.want {
			t.Errorf("Outline(%q, %q, %d) = %v, want refusal %q", c.path, c.d, c.from, err, c.want)
		}
	}
	_, err := Build(t.Context(), mem("e.go", "package x\n")).Outline("e.go:1", "", 0)
	var r *Refusal
	if want := "e.go has no declaration: read it with offset and limit."; !errors.As(err, &r) || r.Text != want {
		t.Errorf("Outline(e.go:1) = %v, want refusal %q", err, want)
	}
	for _, p := range []string{"../x.go", "/etc/passwd", "../../etc/passwd"} {
		_, err := x.Outline(p, "", 0)
		var r *Refusal
		if !errors.As(err, &r) || !strings.HasPrefix(r.Text, "no ") || !strings.Contains(r.Text, "in the tree") {
			t.Errorf("Outline(%q) = %v, want a not-in-the-tree refusal", p, err)
		}
	}
}

func TestOutlineSyntaxError(t *testing.T) {
	x := Build(t.Context(), mem(
		"ok.go", "package x\n\nfunc Ok() {}\n",
		"bad.go", "package x\n\nfunc A() {}\n\nfunc (",
	))
	check(t, x, "bad.go", "", `bad.go: 5 lines, 1 declaration, syntax errors at line 5
  3-3  func A()  used 0`)
	check(t, x, "ok.go", "", `ok.go: 3 lines, 1 declaration
  3-3  func Ok()  used 0`)

	open := Build(t.Context(), mem("x.go", "package x\n\nfunc A() {\n\tx := 1\n"))
	check(t, open, "x.go", "", `x.go: 4 lines, 1 declaration, syntax errors at line 4
  3-4  func A()  used 0`)
	check(t, open, "x.go:4", "", `x.go: 4 lines, 1 declaration, syntax errors at line 4
  3-4  func A()  used 0`)
}

func TestOutlineBounds(t *testing.T) {
	var big strings.Builder
	big.WriteString("package x\n\n")
	for i := range 5000 {
		fmt.Fprintf(&big, "func F%04d() {}\n", i)
	}
	x := Build(t.Context(), mem(
		"big.go", big.String(),
		"long.go", "package x\n\nfunc Long("+strings.Repeat("a int, ", 5715)+") {}\n",
		"f.go", "package x\n\nfunc f(\n\ta int,\n\tb string,\n) (int, error) { return 0, nil }\n",
	))

	first := outline(t, x, "big.go", "", 0)
	if len(first) > Limit {
		t.Errorf("first page holds %d bytes, over %d", len(first), Limit)
	}
	lines := strings.Split(first, "\n")
	var n int
	if _, err := fmt.Sscanf(lines[len(lines)-1], "Next: outline path \"big.go\", from %d.", &n); err != nil {
		t.Fatalf("last line %q: %v", lines[len(lines)-1], err)
	}
	if lines[len(lines)-1] != fmt.Sprintf(`Next: outline path "big.go", from %d.`, n) || len(lines) != n+1 {
		t.Fatalf("first page has %d lines and ends %q, want %d item lines", len(lines), lines[len(lines)-1], n-1)
	}
	if want := fmt.Sprintf("  %d-%d  func F%04d()  used 0", n+1, n+1, n-2); lines[n-1] != want {
		t.Errorf("last item of the first page %q, want %q", lines[n-1], want)
	}
	second := strings.Split(outline(t, x, "big.go", "", n), "\n")
	if want := fmt.Sprintf("  %d-%d  func F%04d()  used 0", n+2, n+2, n-1); second[0] != "big.go: 5002 lines, 5000 declarations" || second[1] != want {
		t.Errorf("second page starts %q, %q, want item %d %q", second[0], second[1], n, want)
	}
	if last := outline(t, x, "big.go", "", 5000); last != "big.go: 5002 lines, 5000 declarations\n  5002-5002  func F4999()  used 0" {
		t.Errorf("last page %q", last)
	}
	// Header 37 bytes, items 1 to 7 26 bytes, 8 to 97 28, from 98 on 30, the
	// Next line held back 56: 203 items fit, and the page holds 5,974 bytes.
	names := outline(t, x, "big.go", Names, 0)
	if want := "\n  205-205  func F0202  used 0\nNext: outline path \"big.go\", detail \"names\", from 204."; len(names) != 5974 || !strings.HasSuffix(names, want) {
		t.Errorf("Outline(big.go, names): %d bytes, ends:\n%s\nwant 5974 bytes, ending:\n%s", len(names), names[max(len(names)-200, 0):], want)
	}

	text := strings.TrimSuffix(strings.SplitN(outline(t, x, "long.go", "", 0), "\n", 3)[1], "  used 0")
	text = strings.TrimPrefix(text, "  3-3  ")
	if len(text) != 200 || !strings.HasSuffix(text, "...") || !strings.HasPrefix(text, "func Long(a int, a int, ") {
		t.Errorf("long declaration text has %d bytes: %q", len(text), text)
	}
	check(t, x, "f.go", "", `f.go: 6 lines, 1 declaration
  3-6  func f( a int, b string, ) (int, error)  used 0`)
}

func TestDir(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	write := func(p, s string) {
		p = filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("ok.go", "package x\n")
	write("sub/b.py", "x = 1\n")
	write(".git/x.go", "package x\n")
	write("vendor/v.go", "package v\n")
	write("web/node_modules/n.js", "x\n")
	write("sub/testdata/t.go", "package t\n")
	write("huge.go", strings.Repeat("x", 1<<20+1))
	write("small.go", strings.Repeat("x", 1<<20))
	if err := os.WriteFile(filepath.Join(outside, "secret.go"), []byte("package s\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.go"), filepath.Join(root, "link.go")); err != nil {
		t.Fatal(err)
	}
	var got []string
	for p := range Dir(t.Context(), root) {
		got = append(got, p)
	}
	if want := "ok.go small.go sub/b.py"; strings.Join(got, " ") != want {
		t.Errorf("Dir read %q, want %q", got, want)
	}
}

// bomb is a gzip tarball of n .go files of 1 MiB of newlines each: the
// body is compressed once, and each header and body is a gzip member of
// its own, which a gzip reader reads as one stream.
func bomb(t *testing.T, n int) []byte {
	t.Helper()
	var body, out bytes.Buffer
	member := func(w io.Writer, b []byte) {
		gz := gzip.NewWriter(w)
		if _, err := gz.Write(b); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
	}
	member(&body, bytes.Repeat([]byte("\n"), 1<<20))
	for i := range n {
		var h bytes.Buffer
		if err := tar.NewWriter(&h).WriteHeader(&tar.Header{Name: fmt.Sprintf("repo/f%d.go", i), Mode: 0o644, Size: 1 << 20}); err != nil {
			t.Fatal(err)
		}
		member(&out, h.Bytes())
		out.Write(body.Bytes())
	}
	member(&out, make([]byte, 1024))
	return out.Bytes()
}

// 3,000 files of 1 MiB pass the 32 MiB of code an index holds: the reader
// stops at the 33rd, so the refusal comes in about a second and the Go
// heap takes about the 33 MiB read, where reading all would take 3 GB.
func TestCodeBudget(t *testing.T) {
	in := bomb(t, 3000)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	files, readErr := Tar(t.Context(), bytes.NewReader(in))
	x := Build(t.Context(), files)
	took := time.Since(start)
	runtime.ReadMemStats(&after)
	if err := readErr(); err != nil {
		t.Fatalf("Tar: %v", err)
	}
	if took > 10*time.Second {
		t.Errorf("the refusal took %v, over 10s", took)
	}
	if mb := (after.TotalAlloc - before.TotalAlloc) >> 20; mb > 200 {
		t.Errorf("Tar and Build allocated %d MB, over 200 MB", mb)
	}
	want := "the tree holds over 32 MiB of code: outline and uses index up to 32 MiB of code. grep it, and read ranges with offset and limit."
	_, err := x.Outline("f1.go", "", 0)
	var r *Refusal
	if !errors.As(err, &r) || r.Text != want {
		t.Errorf("Outline over the budget = %v, want refusal %q", err, want)
	}
	x.Read = "file, from and to"
	_, err = x.Uses("f1.go:1", 1, 0)
	if want := strings.Replace(want, "offset and limit", "file, from and to", 1); !errors.As(err, &r) || r.Text != want {
		t.Errorf("Uses over the budget = %v, want refusal %q", err, want)
	}
}

// A work tree of 20,001 files passes the 20,000 an index holds.
func TestFileBudget(t *testing.T) {
	dir := t.TempDir()
	for i := range 20001 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%05d.go", i)), []byte("package x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, err := Build(t.Context(), Dir(t.Context(), dir)).Outline(".", "", 0)
	var r *Refusal
	if want := "the tree holds over 20,000 files: outline and uses index up to 20,000 files. grep it, and read ranges with offset and limit."; !errors.As(err, &r) || r.Text != want {
		t.Errorf("Outline over 20,000 files = %v, want refusal %q", err, want)
	}
}

// Dir and Tar read a file other than code for its line count while 4 MiB
// of such files last, and go.mod always: past that, the refusal of a file
// outline does not read names no count.
func TestOtherBudget(t *testing.T) {
	big := strings.Repeat("x", 1<<20-1) + "\n"
	files := []string{"a.txt", big, "b.txt", big, "c.txt", big, "d.txt", big, "e.txt", big, "go.mod", "module m\n"}
	dir := t.TempDir()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for i := 0; i < len(files); i += 2 {
		if err := os.WriteFile(filepath.Join(dir, files[i]), []byte(files[i+1]), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := tw.WriteHeader(&tar.Header{Name: "repo/" + files[i], Mode: 0o644, Size: int64(len(files[i+1]))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(files[i+1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	tarFiles, _ := Tar(t.Context(), bytes.NewReader(buf.Bytes()))
	for name, x := range map[string]*Index{"Dir": Build(t.Context(), Dir(t.Context(), dir)), "Tar": Build(t.Context(), tarFiles)} {
		for p, want := range map[string]string{
			"d.txt":  "outline reads Go, TypeScript, JavaScript and Python. d.txt has 1 line: read it with offset and limit, or grep it.",
			"e.txt":  "outline reads Go, TypeScript, JavaScript and Python. e.txt is none of these: read it with offset and limit, or grep it.",
			"go.mod": "outline reads Go, TypeScript, JavaScript and Python. go.mod has 1 line: read it with offset and limit, or grep it.",
		} {
			_, err := x.Outline(p, "", 0)
			var r *Refusal
			if !errors.As(err, &r) || r.Text != want {
				t.Errorf("%s: Outline(%s) = %v, want refusal %q", name, p, err, want)
			}
		}
	}
}

func TestTar(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	add := func(h *tar.Header, body string) {
		h.Size, h.Mode = int64(len(body)), 0o644
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeXGlobalHeader, PAXRecords: map[string]string{"comment": "abc"}}); err != nil {
		t.Fatal(err)
	}
	add(&tar.Header{Typeflag: tar.TypeDir, Name: "repo-abc/"}, "")
	add(&tar.Header{Name: "repo-abc/ok.go"}, "package x\n")
	add(&tar.Header{Name: "repo-abc/sub/b.py"}, "x = 1\n")
	add(&tar.Header{Name: "repo-abc/.git/x.go"}, "package x\n")
	add(&tar.Header{Name: "repo-abc/vendor/v.go"}, "package v\n")
	add(&tar.Header{Name: "repo-abc/web/node_modules/n.js"}, "x\n")
	add(&tar.Header{Name: "repo-abc/sub/testdata/t.go"}, "package t\n")
	add(&tar.Header{Name: "repo-abc/huge.go"}, strings.Repeat("x", 1<<20+1))
	add(&tar.Header{Name: "repo-abc/small.go"}, strings.Repeat("x", 1<<20))
	add(&tar.Header{Typeflag: tar.TypeSymlink, Name: "repo-abc/link.go", Linkname: "/etc/passwd"}, "")
	add(&tar.Header{Name: "repo-abc/../evil.go"}, "package evil\n")
	add(&tar.Header{Name: "../evil2.go"}, "package evil\n")
	add(&tar.Header{Name: "/etc/passwd"}, "root\n")
	add(&tar.Header{Name: "/repo-abc/abs.go"}, "package abs\n")
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	files, readErr := Tar(t.Context(), bytes.NewReader(buf.Bytes()))
	var got []string
	for p, src := range files {
		got = append(got, p)
		if p == "ok.go" && string(src) != "package x\n" {
			t.Errorf("ok.go holds %q", src)
		}
	}
	if want := "ok.go sub/b.py small.go"; strings.Join(got, " ") != want {
		t.Errorf("Tar read %q, want %q", got, want)
	}
	if err := readErr(); err != nil {
		t.Errorf("Tar: %v", err)
	}

	for name, in := range map[string][]byte{"cut": buf.Bytes()[:buf.Len()/2], "not gzip": []byte("package x\n")} {
		files, readErr := Tar(t.Context(), bytes.NewReader(in))
		for range files {
		}
		if readErr() == nil {
			t.Errorf("Tar of a %s stream: no error", name)
		}
	}
}

func declName(d *Decl) string {
	if d.Recv != "" {
		return d.Recv + "." + d.Name
	}
	return d.Name
}

func TestRefs(t *testing.T) {
	x := Build(t.Context(), Dir(t.Context(), "testdata/mod"))
	var got []string
	for _, r := range x.Refs() {
		s := fmt.Sprintf("%s -> %s %d", declName(r.From), declName(r.To), r.Line)
		if r.ByName {
			s += " ~"
		}
		got = append(got, s)
	}
	want := []string{
		"New -> Store 27",
		"Store.Add -> Full 18",
		"Store.Add -> Store.check 21",
		"main -> New 11",
		"main -> Store.Add 12 ~",
		"main -> Closer 15",
		"main -> Closer.Close 16 ~",
		"main -> Closer.Close 18 ~",
		"TestAdd -> New 6",
		"TestAdd -> Store.Add 6 ~",
		"App.title -> fmtName 8",
		"App.title -> App.clean 8",
		"start -> App 13",
		"start -> App.title 13 ~",
		"run -> load 7",
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("Refs:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, r := range x.Refs() {
		if (r.From.Name == "Add" || r.From.Name == "check") && r.To.Name == "Store" {
			t.Errorf("a reference from %s to its own type Store", r.From.Name)
		}
	}
}

func TestRefsByName(t *testing.T) {
	x := Build(t.Context(), mem(
		"a/a.go", "package a\n\ntype conn interface{ Exec() }\n\nfunc Header() string { return \"\" }\n\nfunc F(c conn) { c.Exec(); c.Header() }\n",
		"b/b.go", "package b\n\ntype pg struct{}\n\nfunc (pg) Exec() {}\n",
		"a/a_test.go", "package a\n\nimport \"testing\"\n\ntype fake struct{}\n\nfunc (fake) Exec() {}\n\nfunc TestF(t *testing.T) {\n\tvar f fake\n\tf.Exec()\n\tF(f)\n\tHeader()\n}\n",
	))
	var got []string
	for _, r := range x.Refs() {
		s := fmt.Sprintf("%s -> %s %d", declName(r.From), declName(r.To), r.Line)
		if r.ByName {
			s += " ~"
		}
		got = append(got, s)
	}
	want := []string{"F -> conn 7", "F -> pg.Exec 7 ~", "TestF -> F 12", "TestF -> Header 13", "TestF -> fake 10"}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("Refs:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	check(t, x, "a/a.go", Names, `a/a.go: 7 lines, 3 declarations
  3-3  type conn  used 1
  5-5  func Header  used 0
  7-7  func F  used 0`)
}

func TestImports(t *testing.T) {
	x := Build(t.Context(), mem(
		"web/app.ts", "import { f } from \"../lib\"\nimport * as u from \"./u\"\n\nexport function main() { f(); u.g() }\n",
		"web/u.tsx", "export function g() {}\n",
		"lib/index.ts", "export function f() {}\n",
		"py/app.py", "from .y import a\nfrom . import z\nimport pkg.mod\nfrom pkg import mod as m\n\n\ndef main():\n    a()\n    z.b()\n    pkg.mod.c()\n    m.c()\n",
		"py/y.py", "def a():\n    pass\n",
		"py/z.py", "def b():\n    pass\n",
		"pkg/__init__.py", "",
		"pkg/mod.py", "def c():\n    pass\n",
	))
	var got []string
	for _, r := range x.Refs() {
		got = append(got, fmt.Sprintf("%s %s -> %s %s %d %v", r.From.Path, r.From.Name, r.To.Path, r.To.Name, r.Line, r.ByName))
	}
	want := []string{
		"py/app.py main -> pkg/mod.py c 10 false",
		"py/app.py main -> pkg/mod.py c 11 false",
		"py/app.py main -> py/y.py a 8 false",
		"py/app.py main -> py/z.py b 9 false",
		"web/app.ts main -> lib/index.ts f 4 false",
		"web/app.ts main -> web/u.tsx g 4 false",
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("Refs:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	check(t, x, ".", "", `.: 8 files (3 TypeScript, 5 Python), 23 lines, 7 declarations (tests left out)
dirs: lib/ 1 file, pkg/ 2 files, py/ 3 files, web/ 2 files
links:
  py/ -> pkg/
  web/ -> lib/
most used, 1-7 of 7:
  1  used 1  lib/index.ts:1-1  export function f()
  2  used 1  pkg/mod.py:1-2  def c():
  3  used 1  py/y.py:1-2  def a():
  4  used 1  py/z.py:1-2  def b():
  5  used 1  web/u.tsx:1-1  export function g()
  6  used 0  py/app.py:7-11  def main():
  7  used 0  web/app.ts:4-4  export function main()`)
	check(t, x, "py", "", `py/: 3 files (3 Python), 15 lines, 3 declarations (tests left out)
files: app.py 1, y.py 1, z.py 1
imports: pkg/
most used, 1-3 of 3:
  1  used 1  py/y.py:1-2  def a():
  2  used 1  py/z.py:1-2  def b():
  3  used 0  py/app.py:7-11  def main():`)
}

func TestUseCounts(t *testing.T) {
	x := Build(t.Context(), Dir(t.Context(), "testdata/mod"))
	want := map[string][2]int{
		"Store": {1, 0}, "Store.Add": {0, 1}, "Store.check": {1, 0}, "New": {1, 0}, "Full": {1, 0}, "Closer": {1, 0},
		"Closer.Close": {0, 1}, "main": {0, 0}, "App": {1, 0}, "App.title": {0, 1}, "App.clean": {1, 0}, "start": {0, 0},
		"fmtName": {1, 0}, "load": {1, 0}, "run": {0, 0},
	}
	n := 0
	for _, p := range x.paths {
		f := x.files[p]
		if f.lang == nil || f.test {
			continue
		}
		for _, d := range f.decls {
			if d.Kind == "const" || d.Kind == "var" {
				if d.Used != 0 || d.UsedByName != 0 {
					t.Errorf("%s %s: used %d ~%d, want no count", d.Kind, d.Name, d.Used, d.UsedByName)
				}
				continue
			}
			n++
			if w, ok := want[declName(d)]; !ok || [2]int{d.Used, d.UsedByName} != w {
				t.Errorf("%s: used %d ~%d, want %d ~%d", declName(d), d.Used, d.UsedByName, w[0], w[1])
			}
		}
	}
	if n != len(want) {
		t.Errorf("%d counted declarations, want %d", n, len(want))
	}
}

func TestOutlineDir(t *testing.T) {
	x := Build(t.Context(), Dir(t.Context(), "testdata/mod"))
	check(t, x, ".", "", `.: 6 files (3 Go, 2 TypeScript, 1 Python), 79 lines, 16 declarations (tests left out)
dirs: a/ 1 file, b/ 1 file, cmd/ 1 file, tools/ 1 file, web/ 2 files
links:
  cmd/ -> a/, b/
  a/ -> b/
most used, 1-15 of 15:
  1  used 1  a/a.go:8-8  type Store struct
  2  used 1  a/a.go:24-24  func (s *Store) check() error
  3  used 1  a/a.go:27-27  func New() *Store
  4  used 1  b/b.go:6-6  func Full(v string) error
  5  used 1  b/b.go:8-8  type Closer struct
  6  used 1  tools/x.py:1-3  def load(path):
  7  used 1  web/app.ts:4-11  export class App
  8  used 1  web/app.ts:10-10  clean(): string
  9  used 1  web/util.ts:1-3  export function fmtName(n: string): string
  10  used 0 ~1  a/a.go:16-22  func (s *Store) Add(v string) error
  11  used 0 ~1  b/b.go:10-10  func (Closer) Close() error
  12  used 0 ~1  web/app.ts:6-9  title(): string
  13  used 0  cmd/main.go:10-19  func main()
  14  used 0  tools/x.py:6-7  def run():
  15  used 0  web/app.ts:13-13  export const start = (a: App): string =>`)
	if root := outline(t, x, "", "", 0); root != outline(t, x, ".", "", 0) {
		t.Errorf("Outline(\"\") is not the root:\n%s", root)
	}
	check(t, x, "a", "", `a/: 1 file (1 Go), 27 lines, 5 declarations (tests left out)
files: a.go 5
imports: b/
imported by: cmd/
most used, 1-4 of 4:
  1  used 1  a/a.go:8-8  type Store struct
  2  used 1  a/a.go:24-24  func (s *Store) check() error
  3  used 1  a/a.go:27-27  func New() *Store
  4  used 0 ~1  a/a.go:16-22  func (s *Store) Add(v string) error`)
	if got := outline(t, x, "a/", Names, 3); got != `a/: 1 file (1 Go), 27 lines, 5 declarations (tests left out)
files: a.go 5
imports: b/
imported by: cmd/
most used, 3-4 of 4:
  3  used 1  a/a.go:27-27  func New
  4  used 0 ~1  a/a.go:16-22  method Store.Add` {
		t.Errorf("Outline(a/, names, 3):\n%s", got)
	}
	check(t, x, "b", "", `b/: 1 file (1 Go), 10 lines, 3 declarations (tests left out)
files: b.go 3
imported by: a/, cmd/
most used, 1-3 of 3:
  1  used 1  b/b.go:6-6  func Full(v string) error
  2  used 1  b/b.go:8-8  type Closer struct
  3  used 0 ~1  b/b.go:10-10  func (Closer) Close() error`)
	check(t, x, "web", "", `web/: 2 files (2 TypeScript), 16 lines, 5 declarations (tests left out)
files: app.ts 4, util.ts 1
most used, 1-5 of 5:
  1  used 1  web/app.ts:4-11  export class App
  2  used 1  web/app.ts:10-10  clean(): string
  3  used 1  web/util.ts:1-3  export function fmtName(n: string): string
  4  used 0 ~1  web/app.ts:6-9  title(): string
  5  used 0  web/app.ts:13-13  export const start = (a: App): string =>`)

	docs := Build(t.Context(), mem("docs/a.md", "# A\n", "docs/b.md", "# B\n", "x.go", "package x\n\nfunc F() {}\n"))
	for _, c := range []struct {
		path string
		from int
		want string
	}{
		{"docs", 0, "outline reads Go, TypeScript, JavaScript and Python. docs/ has 2 files and none is one of these: read them, or grep them."},
		{"docs/", 0, "outline reads Go, TypeScript, JavaScript and Python. docs/ has 2 files and none is one of these: read them, or grep them."},
		{".", 2, "1 item, from 2 is past the last."},
	} {
		_, err := docs.Outline(c.path, "", c.from)
		var r *Refusal
		if !errors.As(err, &r) || r.Text != c.want {
			t.Errorf("Outline(%q, %d) = %v, want refusal %q", c.path, c.from, err, c.want)
		}
	}
}

func TestLinksCut(t *testing.T) {
	files := []string{"go.mod", "module m\n", "core/core.go", "package core\n\nfunc C() {}\n"}
	var want strings.Builder
	want.WriteString("\nlinks:\n")
	for i := range 25 {
		d := fmt.Sprintf("d%02d", i)
		files = append(files, d+"/d.go", "package "+d+"\n\nimport \"m/core\"\n\nfunc F() { core.C() }\n")
		if i < 20 {
			want.WriteString("  " + d + "/ -> core/\n")
		}
	}
	want.WriteString("  and 5 more: outline a subdirectory.\nmost used, 1-26 of 26:\n  1  used 25  core/core.go:3-3  func C()\n")
	got := outline(t, Build(t.Context(), mem(files...)), ".", "", 0)
	if !strings.Contains(got, want.String()) {
		t.Errorf("Outline(.):\n%s\nwant it to hold:\n%s", got, want.String())
	}
}

func TestSkipped(t *testing.T) {
	root := t.TempDir()
	for p, s := range map[string]string{
		"go.mod":                  "module m\n",
		"a/a.go":                  "package a\n\nfunc F() {}\n",
		"web/node_modules/x/x.go": "package x\n\nimport \"m/a\"\n\nfunc G() { a.F() }\n",
		"vendor/y/y.go":           "package y\n\nimport \"m/a\"\n\nfunc G() { a.F() }\n",
		".worktrees/z/z.go":       "package z\n\nimport \"m/a\"\n\nfunc G() { a.F() }\n",
	} {
		p = filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	x := Build(t.Context(), Dir(t.Context(), root))
	check(t, x, ".", "", `.: 1 file (1 Go), 3 lines, 1 declaration (tests left out)
dirs: a/ 1 file
most used, 1-1 of 1:
  1  used 0  a/a.go:3-3  func F()`)
	check(t, x, "a", "", `a/: 1 file (1 Go), 3 lines, 1 declaration (tests left out)
files: a.go 1
most used, 1-1 of 1:
  1  used 0  a/a.go:3-3  func F()`)
	for _, p := range []string{"web", "web/node_modules/x/x.go", "vendor", "vendor/y/y.go", ".worktrees", ".worktrees/z/z.go"} {
		_, err := x.Outline(p, "", 0)
		var r *Refusal
		if !errors.As(err, &r) || !strings.HasPrefix(r.Text, fmt.Sprintf("no %q in the tree.", p)) {
			t.Errorf("Outline(%q) = %v, want a not-in-the-tree refusal", p, err)
		}
	}
	if len(x.Refs()) != 0 {
		t.Errorf("%d references, want none", len(x.Refs()))
	}
}

func TestRepositoryBuild(t *testing.T) {
	start := time.Now()
	x := Build(t.Context(), Dir(t.Context(), "../.."))
	took := time.Since(start)
	refs := x.Refs()
	byName := 0
	for _, r := range refs {
		if r.ByName {
			byName++
		}
	}
	var bad []string
	for _, p := range x.paths {
		if f := x.files[p]; f.errLine > 0 {
			bad = append(bad, fmt.Sprintf("%s:%d", p, f.errLine))
		}
	}
	t.Logf("built %d files in %v", len(x.paths), took.Round(time.Millisecond))
	t.Logf("%d of %d references by name (%.1f%%)", byName, len(refs), 100*float64(byName)/float64(max(len(refs), 1)))
	t.Logf("%d files with syntax errors: %s", len(bad), strings.Join(bad, ", "))
	if took > 30*time.Second {
		t.Errorf("the build took %v, over 30s", took)
	}
}

const compact = "\nCompact form: comments and blank lines are out, and a guard is on one line. Read the range before an edit."

func TestCodeOne(t *testing.T) {
	x := Build(t.Context(), Dir(t.Context(), "testdata/mod"))
	check(t, x, "a/a.go:17", Code, `a/a.go:16-22  func (s *Store) Add(v string) error  used 0 ~1
16	func (s *Store) Add(v string) error {
17-19		if len(s.items) >= Max { return b.Full(v) }
20		s.items = append(s.items, v)
21		return s.check()
22	}`+compact)
	check(t, x, "web/app.ts:7", Code, `web/app.ts:6-9  title(): string  used 0 ~1
6	  title(): string {
7	    if (!this.name) return "none"
8	    return fmtName(this.clean())
9	  }`+compact)
	check(t, x, "a/a.go:11", Code, `a/a.go:10-13  const (Max, min)
10	const (
11		Max = 3
12		min = 1
13	)`+compact)
}

func TestCodeNoFold(t *testing.T) {
	x := Build(t.Context(), Dir(t.Context(), "testdata/mod"))
	check(t, x, "cmd/main.go:10", Code, `cmd/main.go:10-19  func main()  used 0
10	func main() {
11		s := a.New()
12		if err := s.Add("x"); err != nil {
13			os.Exit(1)
14		}
15		var c b.Closer
16		c.Close()
17		f, _ := os.Open("x")
18		f.Close()
19	}`+compact)
}

func TestCodeFile(t *testing.T) {
	x := Build(t.Context(), Dir(t.Context(), "testdata/mod"))
	check(t, x, "web/app.ts", Code, `web/app.ts: 13 lines, 4 declarations
1	import { fmtName } from "./util"
4	export class App {
5	  name = ""
6	  title(): string {
7	    if (!this.name) return "none"
8	    return fmtName(this.clean())
9	  }
10	  clean(): string { return this.name.trim() }
11	}
13	export const start = (a: App): string => a.title()`+compact)
	check(t, x, "a/a.go", Code, `a/a.go: 27 lines, 5 declarations
2	package a
4	import "example.test/mod/b"
8	type Store struct{ items []string }
10	const (
11		Max = 3
12		min = 1
13	)
16	func (s *Store) Add(v string) error {
17-19		if len(s.items) >= Max { return b.Full(v) }
20		s.items = append(s.items, v)
21		return s.check()
22	}
24	func (s *Store) check() error { return nil }
27	func New() *Store { return &Store{} }`+compact)
	check(t, x, "tools/x.py", Code, `tools/x.py: 7 lines, 2 declarations
1	def load(path):
2	    """Load reads a file."""
3	    return open(path).read()
6	def run():
7	    return load("x")`+compact)
	_, err := x.Outline("a", Code, 0)
	var r *Refusal
	if want := "code needs a file or path:line. a/ is a directory."; !errors.As(err, &r) || r.Text != want {
		t.Errorf("Outline(a, code) = %v, want refusal %q", err, want)
	}
	_, err = x.Outline("a/a.go", Code, 9)
	if want := "5 items, from 9 is past the last."; !errors.As(err, &r) || r.Text != want {
		t.Errorf("Outline(a/a.go, code, 9) = %v, want refusal %q", err, want)
	}
	_, err = Build(t.Context(), mem("m.js", "module.exports = {a:1}\nconsole.log('x')\n")).Outline("m.js", Code, 0)
	if want := "m.js has no declaration: read it with offset and limit."; !errors.As(err, &r) || r.Text != want {
		t.Errorf("Outline(m.js, code) = %v, want refusal %q", err, want)
	}
}

func TestCodeFold(t *testing.T) {
	x103, x102 := strings.Repeat("x", 103), strings.Repeat("x", 102)
	x := Build(t.Context(), mem(
		"x.go", `package x

func f(v *T) (*T, error) {
	v, err := g()
	if err != nil {
		return nil, err
	}
	if v == nil {
		return nil, nil
	} else {
		v.n = 1
	}
	if a {
		return "`+x103+`"
	}
	if b {
		return "`+x102+`"
	}
	for {
		if v.done {
			break
		}
		if v.skip { // why
			continue
		}
	}
	s := "// kept" // cut
	/* gone */
	return v, nil
}

func g(a, b bool) int {
	if a {
		return 1
	} else if b {
		return 2
	}
	return 3
}
`,
		"f.py", "def f(x):\n    if x is None:\n        raise ValueError(\"x\")\n    return x\n",
		"f.ts", `function f(x: string) {
  if (!x) {
    throw new Error("x")
  }
  if (x == "a")
    return 1
  return 2
}
`,
	))
	check(t, x, "x.go:3", Code, `x.go:3-30  func f(v *T) (*T, error)  used 0
3	func f(v *T) (*T, error) {
4		v, err := g()
5-7		if err != nil { return nil, err }
8		if v == nil {
9			return nil, nil
10		} else {
11			v.n = 1
12		}
13		if a {
14			return "`+x103+`"
15		}
16-18		if b { return "`+x102+`" }
19		for {
20-22			if v.done { break }
23-25			if v.skip { continue }
26		}
27		s := "// kept"
29		return v, nil
30	}`+compact)
	check(t, x, "x.go:32", Code, `x.go:32-39  func g(a, b bool) int  used 1
32	func g(a, b bool) int {
33		if a {
34			return 1
35-37		} else if b { return 2 }
38		return 3
39	}`+compact)
	check(t, x, "f.py:1", Code, `f.py:1-4  def f(x):  used 0
1	def f(x):
2-3	    if x is None: raise ValueError("x")
4	    return x`+compact)
	check(t, x, "f.ts:1", Code, `f.ts:1-8  function f(x: string)  used 0
1	function f(x: string) {
2-4	  if (!x) { throw new Error("x") }
5-6	  if (x == "a") return 1
7	  return 2
8	}`+compact)
}

func TestCodePaging(t *testing.T) {
	var src strings.Builder
	for range 400 {
		src.WriteString("func f() {\n" + strings.Repeat("\tx++\n", 8) + "}\n")
	}
	x := Build(t.Context(), mem("big.go", src.String()))
	// Header 36 bytes, functions 1 to 10 822, each of 11 to 63 93, the
	// compact line 107 and the Next line 53: 63 functions fit in 5,947 bytes.
	got := outline(t, x, "big.go", Code, 0)
	want := "\n630\t}" + compact + "\nNext: outline path \"big.go\", detail \"code\", from 64."
	if len(got) != 5947 || !strings.HasPrefix(got, "big.go: 4000 lines, 400 declarations\n1\tfunc f() {\n2\t\tx++\n") || !strings.HasSuffix(got, want) {
		t.Errorf("Outline(big.go, code): %d bytes, ends:\n%s\nwant 5947 bytes, ending:\n%s", len(got), got[max(len(got)-200, 0):], want)
	}
	if got := outline(t, x, "big.go", Code, 64); !strings.HasPrefix(got, "big.go: 4000 lines, 400 declarations\n631\tfunc f() {\n") {
		t.Errorf("Outline(big.go, code, 64) starts:\n%s", got[:min(len(got), 200)])
	}

	one := Build(t.Context(), mem("big.go", "func f() {\n"+strings.Repeat("\tx++\n", 800)+"}\n"))
	// Header 32 bytes, lines 1 to 99 789, each of 100 on 9, the compact line
	// 107, the Cut line 75: 555 lines after the 99th fit, to line 654.
	got = outline(t, one, "big.go", Code, 0)
	want = "\n654\t\tx++" + compact + "\nCut at line 655 of big.go:1-802. Read lines 655-802 with offset and limit."
	if len(got) != 5998 || !strings.HasSuffix(got, want) {
		t.Errorf("Outline(big.go, code) with one function: %d bytes, ends:\n%s\nwant 5998 bytes, ending:\n%s", len(got), got[max(len(got)-200, 0):], want)
	}
}

// Read names the read call in every text that points to it.
func TestReadNamesTheReadCall(t *testing.T) {
	const read = "file, from and to"
	x := Build(t.Context(), Dir(t.Context(), "testdata/mod"))
	e := Build(t.Context(), mem("e.go", "package x\n"))
	one := Build(t.Context(), mem("big.go", "func f() {\n"+strings.Repeat("\tx++\n", 800)+"}\n"))
	x.Read, e.Read, one.Read = read, read, read
	var r *Refusal
	_, err := x.Outline("go.mod", "", 0)
	if want := "outline reads Go, TypeScript, JavaScript and Python. go.mod has 1 line: read it with file, from and to, or grep it."; !errors.As(err, &r) || r.Text != want {
		t.Errorf("Outline(go.mod) = %v, want refusal %q", err, want)
	}
	_, err = e.Outline("e.go:1", "", 0)
	if want := "e.go has no declaration: read it with file, from and to."; !errors.As(err, &r) || r.Text != want {
		t.Errorf("Outline(e.go:1) = %v, want refusal %q", err, want)
	}
	_, err = e.Uses("e.go:1", 1, 0)
	if want := "e.go has no declaration: read it with file, from and to."; !errors.As(err, &r) || r.Text != want {
		t.Errorf("Uses(e.go:1) = %v, want refusal %q", err, want)
	}
	// as TestCodePaging's one function, with a Cut line of 76 bytes
	got := outline(t, one, "big.go", Code, 0)
	want := "\n654\t\tx++" + compact + "\nCut at line 655 of big.go:1-802. Read lines 655-802 with file, from and to."
	if len(got) != 5999 || !strings.HasSuffix(got, want) {
		t.Errorf("Outline(big.go, code): %d bytes, ends:\n%s\nwant 5999 bytes, ending:\n%s", len(got), got[max(len(got)-200, 0):], want)
	}
}

func TestBodilessCut(t *testing.T) {
	x := Build(t.Context(), mem("l.go", "package x\n\nvar v = \""+strings.Repeat("a", 100)+"\"\n\nvar (\n"+
		"\ta123456789 = 1\n\tb123456789 = 1\n\tc123456789 = 1\n\td123456789 = 1\n\te123456789 = 1\n"+
		"\tf123456789 = 1\n\tg123456789 = 1\n\th123456789 = 1\n\ti123456789 = 1\n\tj123456789 = 1\n)\n\n"+
		"func F(a int) { _ = \""+strings.Repeat("a", 100)+"\" }\n"))
	check(t, x, "l.go", "", `l.go: 18 lines, 3 declarations
  3-3  var v = "`+strings.Repeat("a", 68)+`...
  5-16  var (a123456789, b123456789, c123456789, d123456789, e123456789, f123456789, ...
  18-18  func F(a int)  used 0`)
}

func uses(t *testing.T, x *Index, symbol string, depth, from int) string {
	t.Helper()
	got, err := x.Uses(symbol, depth, from)
	if err != nil {
		t.Fatalf("Uses(%q, %d, %d): %v", symbol, depth, from, err)
	}
	return got
}

func checkUses(t *testing.T, x *Index, symbol string, depth int, want string) {
	t.Helper()
	if got := uses(t, x, symbol, depth, 0); got != want {
		t.Errorf("Uses(%q, %d):\n%s\nwant:\n%s", symbol, depth, got, want)
	}
}

func TestUses(t *testing.T) {
	x := Build(t.Context(), Dir(t.Context(), "testdata/mod"))
	add := `func (s *Store) Add(v string) error
a/a.go:16-22
used by 1, and 1 test:
  1 ~  cmd/main.go:10-19  func main  at 12
  2 ~  a/a_test.go:5-9  func TestAdd  at 6  (test)
uses 2:
  3  b/b.go:6-6  func Full  at 18
  4  a/a.go:24-24  func (s *Store) check  at 21
~ marks a match by name only.`
	checkUses(t, x, "a/a.go:17", 0, add)
	checkUses(t, x, "a/a.go:16-22", 0, add)
	checkUses(t, x, "Store.Add", 0, add)
	checkUses(t, x, "App.title", 0, `title(): string
web/app.ts:6-9
used by 1:
  1 ~  web/app.ts:13-13  export const start  at 13
uses 2:
  2  web/util.ts:1-3  export function fmtName  at 8
  3  web/app.ts:10-10  clean  at 8
~ marks a match by name only.`)
	checkUses(t, x, "a/a.go:6", 0, `type Store struct
a/a.go:8-8
used by 1:
  1  a/a.go:27-27  func New  at 27
uses 0:`)
}

func TestUsesTree(t *testing.T) {
	x := Build(t.Context(), Dir(t.Context(), "testdata/mod"))
	checkUses(t, x, "main", 2, `func main()
cmd/main.go:10-19
used by 0:
uses 4, depth 2:
  1  a/a.go:27-27  func New  at 11
    2  a/a.go:8-8  type Store  at 27
  3 ~  a/a.go:16-22  func (s *Store) Add  at 12
  4  b/b.go:8-8  type Closer  at 15
  5 ~  b/b.go:10-10  func (Closer) Close  at 16
~ marks a match by name only.`)
}

func TestUsesCycle(t *testing.T) {
	x := Build(t.Context(), mem("x.go", "package x\n\nfunc a() { b() }\n\nfunc b() { a() }\n"))
	checkUses(t, x, "a", 3, `func a()
x.go:3-3
used by 1, depth 3:
  1  x.go:5-5  func b  at 5
uses 1, depth 3:
  2  x.go:5-5  func b  at 3`)
}

func TestUsesFit(t *testing.T) {
	var b, leaves strings.Builder
	b.WriteString("package x\n\nfunc r() {")
	for i := range 5 {
		fmt.Fprintf(&b, " f%d();", i)
	}
	b.WriteString(" }\n")
	for i := range 5 {
		fmt.Fprintf(&b, "func f%d() {", i)
		for j := range 5 {
			fmt.Fprintf(&b, " g%d%d();", i, j)
		}
		b.WriteString(" }\n")
		for j := range 5 {
			fmt.Fprintf(&b, "func g%d%d() {", i, j)
			for k := range 5 {
				fmt.Fprintf(&b, " h%d%d%d();", i, j, k)
				fmt.Fprintf(&leaves, "func h%d%d%d() {}\n", i, j, k)
			}
			b.WriteString(" }\n")
		}
	}
	x := Build(t.Context(), mem("x.go", b.String()+leaves.String()))
	// Depth 3 adds 125 lines of over 40 bytes to 30 lines: over 6,000 bytes.
	got, two := uses(t, x, "r", 3, 0), uses(t, x, "r", 2, 0)
	if len(got) > Limit || !strings.Contains(got, "\nuses 5, depth 3 did not fit, shown to depth 2:\n") ||
		strings.Replace(got, "depth 3 did not fit, shown to depth 2", "depth 2", 1) != two || strings.Contains(got, "\n      ") {
		t.Errorf("Uses(r, 3): %d bytes:\n%s\nwant the depth 2 tree:\n%s", len(got), got, two)
	}
}

func TestUsesRefusals(t *testing.T) {
	x := Build(t.Context(), func(yield func(string, []byte) bool) {
		for p, src := range Dir(t.Context(), "testdata/mod") {
			if !yield(p, src) {
				return
			}
		}
		yield("b/new.go", []byte("package b\n\nfunc New() int { return 0 }\n"))
	})
	for _, c := range []struct {
		symbol      string
		depth, from int
		want        string
	}{
		{"New", 0, 0, "2 declarations named New:\n  a/a.go:27  func New() *Store\n  b/new.go:3  func New() int\nsend one of these as symbol."},
		{"Nw", 0, 0, `no declaration named "Nw". Near: New (a/a.go:27), New (b/new.go:3).`},
		{"main", 4, 0, "depth is 1, 2 or 3."},
		{"main", 2, 3, "from pages depth 1. Send depth 1 with from, or uses on a line's path:first."},
		{"main", 1, 9, "4 items, from 9 is past the last."},
		{"a/a.go:3", 0, 0, "a/a.go:3 is in no declaration. Nearest: a/a.go:8 type Store."},
		{"go.mod:1", 0, 0, "uses reads Go, TypeScript, JavaScript and Python. go.mod is none of these."},
		{"a/a.gp:3", 0, 0, `no "a/a.gp" in the tree. Near: a/a.go.`},
		{"a:5", 0, 0, "a/ is a directory: send a file's path:line."},
	} {
		_, err := x.Uses(c.symbol, c.depth, c.from)
		var r *Refusal
		if !errors.As(err, &r) || r.Text != c.want {
			t.Errorf("Uses(%q, %d, %d) = %v, want refusal %q", c.symbol, c.depth, c.from, err, c.want)
		}
	}
	_, err := x.Uses(strings.Repeat("y", 300), 0, 0)
	if r := (*Refusal)(nil); !errors.As(err, &r) || !strings.HasPrefix(r.Text, `no declaration named "`+strings.Repeat("y", 200)+`…". Near: `) {
		t.Errorf("Uses of 300 bytes = %v, want the name cut at 200 and quoted", err)
	}
	for _, s := range []string{"../../etc/passwd:1", "/etc/passwd:1"} {
		_, err := x.Uses(s, 0, 0)
		var r *Refusal
		if !errors.As(err, &r) || !strings.HasPrefix(r.Text, "no ") || !strings.Contains(r.Text, "in the tree") {
			t.Errorf("Uses(%q) = %v, want a not-in-the-tree refusal", s, err)
		}
	}
	if got := uses(t, x, "a.New", 0, 0); !strings.HasPrefix(got, "func New() *Store\na/a.go:27-27\n") {
		t.Errorf("Uses(a.New):\n%s", got)
	}
	if got := uses(t, x, "b.New", 0, 0); !strings.HasPrefix(got, "func New() int\nb/new.go:3-3\n") {
		t.Errorf("Uses(b.New):\n%s", got)
	}
}

func TestUsesPaging(t *testing.T) {
	var b strings.Builder
	b.WriteString("package x\n\nfunc T() {}\n")
	for k := 1; k <= 400; k++ {
		fmt.Fprintf(&b, "func c%d() { T() }\n", k)
	}
	x := Build(t.Context(), mem("f.go", b.String()))
	// Head 30 bytes; items 1 to 6 29 each, 7 to 9 32, 10 to 96 34, 97 to 99
	// 37, from 100 on 39; held back 46 for the Next line and the uses
	// header: 66 items after the 99th fit.
	got := uses(t, x, "T", 0, 0)
	if want := "\n  165  f.go:168-168  func c165  at 168\nNext: uses symbol \"f.go:3\", from 166."; len(got) > Limit || !strings.HasSuffix(got, want) {
		t.Errorf("Uses(T): %d bytes, ends:\n%s\nwant within %d bytes, ending:\n%s", len(got), got[max(len(got)-200, 0):], Limit, want)
	}
	got = uses(t, x, "f.go:3", 1, 166)
	if want := "func T()\nf.go:3-3\nused by 400:\n  166  f.go:169-169  func c166  at 169\n"; !strings.HasPrefix(got, want) {
		t.Errorf("Uses(f.go:3, 1, 166) starts:\n%s\nwant:\n%s", got[:min(len(got), 200)], want)
	}
	// 151 items of 39 bytes fit after the head of 30.
	if want := "\n  316  f.go:319-319  func c316  at 319\nNext: uses symbol \"f.go:3\", from 317."; !strings.HasSuffix(got, want) {
		t.Errorf("Uses(f.go:3, 1, 166) ends:\n%s\nwant:\n%s", got[max(len(got)-200, 0):], want)
	}
	got = uses(t, x, "f.go:3", 1, 317)
	if want := "\n  400  f.go:403-403  func c400  at 403\nuses 0:"; !strings.HasSuffix(got, want) {
		t.Errorf("Uses(f.go:3, 1, 317) ends:\n%s\nwant:\n%s", got[max(len(got)-200, 0):], want)
	}
}

func TestQualifierChain(t *testing.T) {
	src := "package c\n\ntype T struct{}\n\nfunc (T) A() T { return T{} }\n\nfunc F() {\n\tb()" + strings.Repeat(".A()", 16000) + "\n}\n"
	files := mem("c.go", src, "g.go", "package c\n\nimport \"time\"\n\nfunc G() { time.Now().A() }\n")
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	x := Build(t.Context(), files)
	runtime.ReadMemStats(&after)
	// The build takes about 100 ms, and 2.6 s when a match may start at any
	// depth: the best of three under 1 s.
	best := time.Hour
	for range 3 {
		start := time.Now()
		Build(t.Context(), files)
		best = min(best, time.Since(start))
	}
	if best > time.Second {
		t.Errorf("a chain of 16,000 calls built in %v at best, over 1s", best)
	}
	// The source holds 64 KB, and a copy of each call's qualifier would add
	// up to 4 x 16,000^2 / 2 bytes, 512 MB.
	if mb := (after.TotalAlloc - before.TotalAlloc) >> 20; mb > 64 {
		t.Errorf("a chain of 16,000 calls allocated %d MB, over 64 MB", mb)
	}
	var got []string
	for _, r := range x.Refs() {
		got = append(got, fmt.Sprintf("%s -> %s %d %v", declName(r.From), declName(r.To), r.Line, r.ByName))
	}
	if want := "F -> T.A 8 true"; strings.Join(got, "; ") != want {
		t.Errorf("Refs = %q, want %q", got, want)
	}
}

func TestRefsOutsideDecls(t *testing.T) {
	x := Build(t.Context(), mem("small.py", "def a():\n    pass\n\na()\n\nclass B:\n    def c(self):\n        a()\n\n    x = a()\n\nB().c()\n"))
	var got []string
	for _, r := range x.Refs() {
		got = append(got, fmt.Sprintf("%s -> %s %d", declName(r.From), declName(r.To), r.Line))
	}
	slices.Sort(got)
	if want := "B -> a 10; B.c -> a 8"; strings.Join(got, "; ") != want {
		t.Errorf("Refs = %q, want %q", got, want)
	}

	// The same calls and declarations in two orders: a call after every
	// declaration must not cost a walk back over them. The pass pushes each
	// declaration once and pops it at most once.
	var defs, calls strings.Builder
	for i := range 40000 {
		fmt.Fprintf(&defs, "def f%d():\n    pass\n", i)
		fmt.Fprintf(&calls, "f%d()\n", i)
	}
	for _, src := range []string{calls.String() + defs.String(), defs.String() + calls.String()} {
		stackSteps.Store(0)
		Build(t.Context(), mem("big.py", src))
		if n := stackSteps.Load(); n > 80000 {
			t.Errorf("40,000 calls and 40,000 declarations took %d stack steps, over 80,000", n)
		}
	}
}

func TestImportJSEnding(t *testing.T) {
	x := Build(t.Context(), mem(
		"web/app.ts", "import { fmt } from \"./util.js\"\nimport { h } from \"./h.mjs\"\n\nexport function main() { fmt(); h() }\n",
		"web/util.ts", "export function fmt() {}\n",
		"web/h.mts", "export function h() {}\n",
		"web/fmt.ts", "export function fmt() {}\n",
	))
	var got []string
	for _, r := range x.Refs() {
		got = append(got, fmt.Sprintf("%s -> %s %s %v", declName(r.From), r.To.Path, declName(r.To), r.ByName))
	}
	slices.Sort(got)
	if want := "main -> web/h.mts h false; main -> web/util.ts fmt false"; strings.Join(got, "; ") != want {
		t.Errorf("Refs = %q, want %q", got, want)
	}
}

func TestCodeKeeps(t *testing.T) {
	x := Build(t.Context(), mem(
		"e.go", "//go:build linux\n\npackage x\n\nimport _ \"embed\"\n\n//go:embed x.txt\nvar data string\n\n// Run runs.\n//nolint:gocyclo\nfunc Run() {}\n",
		"s.go", "package x\n\nfunc s() string {\n\ta := `one  \n\n\ttwo`\n\tb := 1  \n\n\treturn a\n}\n",
		"p.py", "def p():\n    \"\"\"Doc.  \n\n    More.\n    \"\"\"\n\n    return 1\n",
		"t.js", "function t() {\n  return `a\n\n  b  \n`\n}\n",
	))
	check(t, x, "e.go", Code, "e.go: 12 lines, 2 declarations\n1\t//go:build linux\n3\tpackage x\n5\timport _ \"embed\"\n7\t//go:embed x.txt\n8\tvar data string\n11\t//nolint:gocyclo\n12\tfunc Run() {}"+compact)
	check(t, x, "s.go:3", Code, "s.go:3-10  func s() string  used 0\n3\tfunc s() string {\n4\t\ta := `one  \n5\t\n6\t\ttwo`\n7\t\tb := 1\n9\t\treturn a\n10\t}"+compact)
	check(t, x, "p.py:1", Code, "p.py:1-7  def p():  used 0\n1\tdef p():\n2\t    \"\"\"Doc.  \n3\t\n4\t    More.\n5\t    \"\"\"\n7\t    return 1"+compact)
	check(t, x, "t.js:1", Code, "t.js:1-6  function t()  used 0\n1\tfunction t() {\n2\t  return `a\n3\t\n4\t  b  \n5\t`\n6\t}"+compact)
}

func TestCodeFoldComments(t *testing.T) {
	long := strings.Repeat("x", 120)
	x := Build(t.Context(), mem(
		"c.go", `package x

func h(a, b bool) int {
	if a /* why */ {
		return 1
	}
	if b {
		return 2 /* two */
	}
	if !a {
		// none
		return 3
	} // done
	if a && b /* `+long+` */ {
		return 4
	}
	x := /* c */ 4
	/* c */ x++
	var/*c*/y = 5
	return x + y
}
`,
		"c.py", "def g(x):\n    if x:\n        return 2  # c\n    if not x:  # why\n        # really\n        return 3\n    return 4\n",
		"c.ts", "function k(x: string) {\n  if (!x) { // none\n    return 0 // zero\n  }\n  return 1\n}\n",
	))
	check(t, x, "c.go:3", Code, `c.go:3-21  func h(a, b bool) int  used 0
3	func h(a, b bool) int {
4-6		if a { return 1 }
7-9		if b { return 2 }
10-13		if !a { return 3 }
14-16		if a && b { return 4 }
17		x := 4
18		x++
19		var y = 5
20		return x + y
21	}`+compact)
	check(t, x, "c.py:1", Code, `c.py:1-7  def g(x):  used 0
1	def g(x):
2-3	    if x: return 2
4-6	    if not x: return 3
7	    return 4`+compact)
	check(t, x, "c.ts:1", Code, `c.ts:1-6  function k(x: string)  used 0
1	function k(x: string) {
2-4	  if (!x) { return 0 }
5	  return 1
6	}`+compact)
}

// tgzOf is a gzip tarball of the paths and bodies under one top directory.
func tgzOf(t *testing.T, files ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for i := 0; i < len(files); i += 2 {
		if err := tw.WriteHeader(&tar.Header{Name: "repo/" + files[i], Mode: 0o644, Size: int64(len(files[i+1]))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(files[i+1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// limited sets *v to n for the test.
func limited[T any](t *testing.T, v *T, n T) {
	old := *v
	*v = n
	t.Cleanup(func() { *v = old })
}

// Tar and Dir leave out a path over 4096 bytes or 100 elements and one with
// a control character, which an outline would print as written, and the
// file limit does not count them.
func TestBadPaths(t *testing.T) {
	limited(t, &maxFiles, 2)
	deep := strings.Repeat("d/", 100) + "x.go"
	forged := "a\nNext: uses symbol \"X\", from 1.go"
	body := "package x\n\nfunc F() {}\n"
	files, _ := Tar(t.Context(), bytes.NewReader(tgzOf(t,
		"a.go", body, strings.Repeat("l", 4097)+".go", body, deep, body, forged, body, "tab\t.go", body, "b.go", body)))
	var got []string
	for p := range files {
		got = append(got, p)
	}
	if want := "a.go b.go"; strings.Join(got, " ") != want {
		t.Errorf("Tar read %q, want %q", got, want)
	}

	dir := t.TempDir()
	for _, p := range []string{"a.go", deep, forged, "b.go"} {
		if err := os.MkdirAll(filepath.Join(dir, path.Dir(p)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, p), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got = nil
	for p := range Dir(t.Context(), dir) {
		got = append(got, p)
	}
	if want := "a.go b.go"; strings.Join(got, " ") != want {
		t.Errorf("Dir read %q, want %q", got, want)
	}
	if out, err := Build(t.Context(), Dir(t.Context(), dir)).Outline(".", Names, 0); err != nil || strings.Contains(out, "Next:") {
		t.Errorf("Outline(.) = %v\n%s\nwant both files and no Next line", err, out)
	}
}

// A page whose first item does not fit shows it anyway: before, a directory
// whose one declaration sat under a 4,000-byte path printed "most used,
// 1-0 of 1" and a Next line back to item 1, and uses did the same. Here
// each page holds one of the two.
func TestPageShowsItsFirstItem(t *testing.T) {
	long := strings.Repeat("l", 3990) + "/x.go"
	x := Build(t.Context(), mem(long, "package x\n\nfunc F() {}\n\nfunc G() { F() }\n"))
	out, err := x.Outline(".", Names, 0)
	if want := "\nmost used, 1-1 of 2:\n  1  used 1  " + long + ":3-3  func F\nNext: outline path \".\", detail \"names\", from 2."; err != nil || !strings.HasSuffix(out, want) {
		t.Errorf("Outline(.) = %v\n%s\nwant the end:\n%s", err, out, want)
	}
	out, err = x.Outline(".", Names, 2)
	if want := "\nmost used, 2-2 of 2:\n  2  used 0  " + long + ":5-5  func G"; err != nil || !strings.HasSuffix(out, want) {
		t.Errorf("Outline(., from 2) = %v\n%s\nwant the end:\n%s", err, out, want)
	}
	out, err = x.Uses(long+":3", 1, 0)
	if want := "func F()\n" + long + ":3-3\nused by 1:\n  1  " + long + ":5-5  func G  at 5\nuses 0:"; err != nil || out != want {
		t.Errorf("Uses(F) = %v\n%s\nwant:\n%s", err, out, want)
	}
}

// The module of a Go file's directory is looked up once a directory, not
// once an import: 98 directories deep, 2,001 imports walk 98 directories
// and the root.
func TestModuleOncePerDirectory(t *testing.T) {
	var src strings.Builder
	src.WriteString("package x\n\nimport (\n")
	for i := range 2000 {
		fmt.Fprintf(&src, "\t\"m/p%d\"\n", i)
	}
	src.WriteString("\t\"m/lib\"\n)\n\nfunc F() { lib.L() }\n")
	modSteps.Store(0)
	x := Build(t.Context(), mem("go.mod", "module m\n", strings.Repeat("d/", 98)+"x.go", src.String(), "lib/lib.go", "package lib\n\nfunc L() {}\n"))
	if n := modSteps.Load(); n != 99 {
		t.Errorf("the module lookups walked %d directories, want 99", n)
	}
	if got := outline(t, x, "lib/lib.go", Names, 0); !strings.Contains(got, "3-3  func L  used 1") {
		t.Errorf("Outline(lib/lib.go):\n%s\nwant L used once through the import", got)
	}
}

// Past maxDecls declarations or maxRefs references the index refuses and
// names the limit.
func TestDeclAndRefCaps(t *testing.T) {
	src := mem("a.py", "def a():\n    b()\n    b()\n\ndef b():\n    pass\n", "c.py", "def c():\n    pass\n\ndef d():\n    pass\n")
	for _, c := range []struct {
		cap  *int
		n    int
		want string
	}{
		{&maxDecls, 3, "the tree holds over 3 declarations: outline and uses index up to 3 declarations. grep it, and read ranges with offset and limit."},
		{&maxRefs, 1, "the tree holds over 1 references: outline and uses index up to 1 references. grep it, and read ranges with offset and limit."},
	} {
		limited(t, c.cap, c.n)
		_, err := Build(t.Context(), src).Outline(".", "", 0)
		if r := (*Refusal)(nil); !errors.As(err, &r) || r.Text != c.want {
			t.Errorf("Outline over the cap = %v, want refusal %q", err, c.want)
		}
		limited(t, c.cap, c.n+1)
		if _, err := Build(t.Context(), src).Outline(".", "", 0); err != nil {
			t.Errorf("Outline at the cap = %v, want the outline", err)
		}
	}
	if got := thousands(1000000); got != "1,000,000" {
		t.Errorf("thousands(1000000) = %q", got)
	}
}

// A context that ends stops the readers and Build, and the index refuses
// with its cause.
func TestDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeoutCause(t.Context(), 0, errors.New("indexing the tree took over 20s"))
	defer cancel()
	<-ctx.Done()
	files, readErr := Tar(ctx, bytes.NewReader(tgzOf(t, "a.go", "package a\n")))
	x := Build(ctx, files)
	if err := readErr(); err != nil {
		t.Errorf("Tar's error = %v, want none: the deadline is no read error", err)
	}
	want := "indexing the tree took over 20s: outline and uses stop there. grep it, and read ranges with offset and limit."
	if _, err := x.Uses("a.go:1", 1, 0); err == nil || err.Error() != want {
		t.Errorf("Uses past the deadline = %v, want refusal %q", err, want)
	}
	n := 0
	for range Dir(ctx, "testdata/mod") {
		n++
	}
	if n != 0 {
		t.Errorf("Dir past the deadline read %d files, want none", n)
	}
}

// One file past fileTime is left out and the rest indexed: 64 KiB of "("
// takes tree-sitter's query 6 s, and here stops at 200 ms.
func TestSlowFileLeftOut(t *testing.T) {
	limited(t, &fileTime, 200*time.Millisecond)
	x := Build(t.Context(), mem("p.go", strings.Repeat("(", 64<<10), "a.go", "package a\n\nfunc A() {}\n"))
	if got := outline(t, x, "a.go", Names, 0); got != "a.go: 3 lines, 1 declaration\n  3-3  func A  used 0" {
		t.Errorf("Outline(a.go) = %q", got)
	}
	_, err := x.Outline("p.go", "", 0)
	if want := "outline and uses leave out p.go: indexing it took over 200ms. read it with offset and limit, or grep it."; err == nil || err.Error() != want {
		t.Errorf("Outline(p.go) = %v, want refusal %q", err, want)
	}
	if _, err := x.Uses("p.go:1", 1, 0); err == nil || !strings.HasPrefix(err.Error(), "outline and uses leave out p.go: indexing it took over 200ms.") {
		t.Errorf("Uses(p.go:1) = %v, want the same refusal", err)
	}
}

// A code file over maxParse bytes is not parsed: the index leaves it out
// and says why.
func TestLargeFileLeftOut(t *testing.T) {
	limited(t, &maxParse, 1024)
	x := Build(t.Context(), mem("big.go", "package x\n\nfunc Big() {}\n"+strings.Repeat("\n", 1024), "a.go", "package a\n\nfunc A() {}\n"))
	_, err := x.Outline("big.go", "", 0)
	if want := "outline and uses leave out big.go: it is over 1 KiB. read it with offset and limit, or grep it."; err == nil || err.Error() != want {
		t.Errorf("Outline(big.go) = %v, want refusal %q", err, want)
	}
	if got := outline(t, x, ".", Names, 0); !strings.HasPrefix(got, ".: 2 files (2 Go), 1030 lines, 1 declaration (tests left out)\n1 file left out: too large or too slow to index. Outlining one says which.\n") ||
		!strings.Contains(got, "1-1 of 1:\n  1  used 0  a.go:3-3  func A") {
		t.Errorf("Outline(.) = %q, want the file left out named and A alone", got)
	}
}
