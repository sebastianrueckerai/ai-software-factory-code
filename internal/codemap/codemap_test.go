package codemap

import (
	"errors"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	x := Build(Dir("testdata/mod"))
	check(t, x, "a/a.go", "", `a/a.go: 27 lines, 5 declarations
  8-8  type Store struct  used 0
  10-13  const (Max, min)
  16-22  func (s *Store) Add(v string) error  used 0
  24-24  func (s *Store) check() error  used 0
  27-27  func New() *Store  used 0`)
	check(t, x, "web/app.ts", "", `web/app.ts: 13 lines, 4 declarations
  4-11  export class App  used 0
  6-9  title(): string  used 0
  10-10  clean(): string  used 0
  13-13  export const start = (a: App): string =>  used 0`)
	check(t, x, "tools/x.py", Signatures, `tools/x.py: 7 lines, 2 declarations
  1-3  def load(path):  used 0
  6-7  def run():  used 0`)
	check(t, x, "b/b.go", "", `b/b.go: 10 lines, 3 declarations
  6-6  func Full(v string) error  used 0
  8-8  type Closer struct  used 0
  10-10  func (Closer) Close() error  used 0`)
	check(t, x, "cmd/main.go", "", `cmd/main.go: 19 lines, 1 declaration
  10-19  func main()  used 0`)
	check(t, x, "web/util.ts", "", `web/util.ts: 3 lines, 1 declaration
  1-3  export function fmtName(n: string): string  used 0`)
	check(t, x, "a/a_test.go", "", `a/a_test.go: 9 lines, 1 declaration
  5-9  func TestAdd(t *testing.T)  used 0`)

	check(t, x, "a/a.go", Names, `a/a.go: 27 lines, 5 declarations
  8-8  type Store  used 0
  10-13  const (Max, min)
  16-22  method Store.Add  used 0
  24-24  method Store.check  used 0
  27-27  func New  used 0`)
	check(t, x, "web/app.ts", Names, `web/app.ts: 13 lines, 4 declarations
  4-11  type App  used 0
  6-9  method App.title  used 0
  10-10  method App.clean  used 0
  13-13  func start  used 0`)
	check(t, x, "tools/x.py", Names, `tools/x.py: 7 lines, 2 declarations
  1-3  func load  used 0
  6-7  func run  used 0`)

	check(t, x, "a/a.go", Docs, `a/a.go: 27 lines, 5 declarations
  8-8  type Store struct  used 0
      Store keeps items.
  10-13  const (Max, min)
  16-22  func (s *Store) Add(v string) error  used 0
      Add puts v in the store.
  24-24  func (s *Store) check() error  used 0
  27-27  func New() *Store  used 0
      New makes a store.`)
	check(t, x, "web/app.ts", Docs, `web/app.ts: 13 lines, 4 declarations
  4-11  export class App  used 0
      App holds the page state.
  6-9  title(): string  used 0
  10-10  clean(): string  used 0
  13-13  export const start = (a: App): string =>  used 0`)
	check(t, x, "tools/x.py", Docs, `tools/x.py: 7 lines, 2 declarations
  1-3  def load(path):  used 0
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
	x := Build(mem(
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
	))
	check(t, x, "c.go", Docs, `c.go: 4 lines, 2 declarations
  3-3  var n
  4-4  func F()  used 0`)
	check(t, x, "t.go", Docs, `t.go: 17 lines, 7 declarations
  3-3  type I interface  used 0
  7-7  type A int  used 0
      A is a number.
  8-8  type B = string  used 0
  11-11  type F func(aaaaaaaaaa, bbbbbbbbbb, cccccccccc, dddddddddd, eee...  used 0
  13-13  var (x, y)
  15-15  const Max
  17-17  func (g *G[T]) M()  used 0`)
	check(t, x, "t.go:17", Names, `t.go: 17 lines, 7 declarations
  17-17  method G.M  used 0`)
	check(t, x, "m.py", Docs, `m.py: 8 lines, 2 declarations
  1-8  @dec class A(B):  used 0
      Doc
  6-8  @property def p(self) -> int:  used 0`)
	check(t, x, "m.py", Names, `m.py: 8 lines, 2 declarations
  1-8  type A  used 0
  6-8  method A.p  used 0`)
	check(t, x, "z.js", Docs, `z.js: 10 lines, 5 declarations
  4-8  class Box  used 0
      Box holds a value.
  6-6  read = () =>  used 0
  7-7  set(v)  used 0
  9-9  var (n, m)
  10-10  const k = function (a)  used 0`)
	check(t, x, "z.js", Names, `z.js: 10 lines, 5 declarations
  4-8  type Box  used 0
  6-6  method Box.read  used 0
  7-7  method Box.set  used 0
  9-9  var (n, m)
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
	for path, want := range map[string]bool{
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
		if got := langOf(path).test(filepath.Base(path)); got != want {
			t.Errorf("%s: test %v, want %v", path, got, want)
		}
	}
}

func TestOutlineOne(t *testing.T) {
	x := Build(Dir("testdata/mod"))
	check(t, x, "a/a.go:17", "", `a/a.go: 27 lines, 5 declarations
  16-22  func (s *Store) Add(v string) error  used 0`)
	check(t, x, "web/app.ts:7", "", `web/app.ts: 13 lines, 4 declarations
  6-9  title(): string  used 0`)
	check(t, x, "web/app.ts:5", "", `web/app.ts: 13 lines, 4 declarations
  4-11  export class App  used 0`)
}

func TestOutlineRefusals(t *testing.T) {
	x := Build(Dir("testdata/mod"))
	for _, c := range []struct {
		path string
		d    Detail
		from int
		want string
	}{
		{"a/a.gp", "", 0, "no a/a.gp in the tree. Near: a/a.go."},
		{"go.mod", "", 0, "outline reads Go, TypeScript, JavaScript and Python. go.mod has 1 line: read it with offset and limit, or grep it."},
		{"a/a.go", "", 9, "5 items, from 9 is past the last."},
		{"a/a.go", "full", 0, "detail is names, signatures, docs or code."},
		{"a/a.go:3", "", 0, "a/a.go:3 is in no declaration. Nearest: a/a.go:8 type Store."},
	} {
		_, err := x.Outline(c.path, c.d, c.from)
		var r *Refusal
		if !errors.As(err, &r) || r.Text != c.want {
			t.Errorf("Outline(%q, %q, %d) = %v, want refusal %q", c.path, c.d, c.from, err, c.want)
		}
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
	x := Build(mem(
		"ok.go", "package x\n\nfunc Ok() {}\n",
		"bad.go", "package x\n\nfunc A() {}\n\nfunc (",
	))
	check(t, x, "bad.go", "", `bad.go: 5 lines, 1 declaration, syntax errors at line 5
  3-3  func A()  used 0`)
	check(t, x, "ok.go", "", `ok.go: 3 lines, 1 declaration
  3-3  func Ok()  used 0`)
}

func TestOutlineBounds(t *testing.T) {
	var big strings.Builder
	big.WriteString("package x\n\n")
	for i := range 5000 {
		fmt.Fprintf(&big, "func F%04d() {}\n", i)
	}
	x := Build(mem(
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
	for p := range Dir(root) {
		got = append(got, p)
	}
	if want := "ok.go small.go sub/b.py"; strings.Join(got, " ") != want {
		t.Errorf("Dir read %q, want %q", got, want)
	}
}
