package codemap

import (
	"errors"
	"fmt"
	"iter"
	"os"
	"path/filepath"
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
	x := Build(Dir("testdata/mod"))
	check(t, x, "a/a.go", "", `a/a.go: 27 lines, 5 declarations
  8-8  type Store struct  used 1
  10-13  const (Max, min)
  16-22  func (s *Store) Add(v string) error  used 1
  24-24  func (s *Store) check() error  used 1
  27-27  func New() *Store  used 1`)
	check(t, x, "web/app.ts", "", `web/app.ts: 13 lines, 4 declarations
  4-11  export class App  used 1
  6-9  title(): string  used 1
  10-10  clean(): string  used 1
  13-13  export const start = (a: App): string =>  used 0`)
	check(t, x, "tools/x.py", Signatures, `tools/x.py: 7 lines, 2 declarations
  1-3  def load(path):  used 1
  6-7  def run():  used 0`)
	check(t, x, "b/b.go", "", `b/b.go: 10 lines, 3 declarations
  6-6  func Full(v string) error  used 1
  8-8  type Closer struct  used 1
  10-10  func (Closer) Close() error  used 1`)
	check(t, x, "cmd/main.go", "", `cmd/main.go: 19 lines, 1 declaration
  10-19  func main()  used 0`)
	check(t, x, "web/util.ts", "", `web/util.ts: 3 lines, 1 declaration
  1-3  export function fmtName(n: string): string  used 1`)
	check(t, x, "a/a_test.go", "", `a/a_test.go: 9 lines, 1 declaration
  5-9  func TestAdd(t *testing.T)  used 0`)

	check(t, x, "a/a.go", Names, `a/a.go: 27 lines, 5 declarations
  8-8  type Store  used 1
  10-13  const (Max, min)
  16-22  method Store.Add  used 1
  24-24  method Store.check  used 1
  27-27  func New  used 1`)
	check(t, x, "web/app.ts", Names, `web/app.ts: 13 lines, 4 declarations
  4-11  type App  used 1
  6-9  method App.title  used 1
  10-10  method App.clean  used 1
  13-13  func start  used 0`)
	check(t, x, "tools/x.py", Names, `tools/x.py: 7 lines, 2 declarations
  1-3  func load  used 1
  6-7  func run  used 0`)

	check(t, x, "a/a.go", Docs, `a/a.go: 27 lines, 5 declarations
  8-8  type Store struct  used 1
      Store keeps items.
  10-13  const (Max, min)
  16-22  func (s *Store) Add(v string) error  used 1
      Add puts v in the store.
  24-24  func (s *Store) check() error  used 1
  27-27  func New() *Store  used 1
      New makes a store.`)
	check(t, x, "web/app.ts", Docs, `web/app.ts: 13 lines, 4 declarations
  4-11  export class App  used 1
      App holds the page state.
  6-9  title(): string  used 1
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
  16-22  func (s *Store) Add(v string) error  used 1`)
	check(t, x, "web/app.ts:7", "", `web/app.ts: 13 lines, 4 declarations
  6-9  title(): string  used 1`)
	check(t, x, "web/app.ts:5", "", `web/app.ts: 13 lines, 4 declarations
  4-11  export class App  used 1`)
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

func declName(d *Decl) string {
	if d.Recv != "" {
		return d.Recv + "." + d.Name
	}
	return d.Name
}

func TestRefs(t *testing.T) {
	x := Build(Dir("testdata/mod"))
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
	x := Build(mem(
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
	x := Build(mem(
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
	x := Build(Dir("testdata/mod"))
	want := map[string]int{
		"Store": 1, "Store.Add": 1, "Store.check": 1, "New": 1, "Full": 1, "Closer": 1, "Closer.Close": 1, "main": 0,
		"App": 1, "App.title": 1, "App.clean": 1, "start": 0, "fmtName": 1, "load": 1, "run": 0,
	}
	n := 0
	for _, p := range x.paths {
		f := x.files[p]
		if f.lang == nil || f.test {
			continue
		}
		for _, d := range f.decls {
			if d.Kind == "const" || d.Kind == "var" {
				if d.Used != 0 {
					t.Errorf("%s %s: used %d, want no count", d.Kind, d.Name, d.Used)
				}
				continue
			}
			n++
			if w, ok := want[declName(d)]; !ok || d.Used != w {
				t.Errorf("%s: used %d, want %d", declName(d), d.Used, w)
			}
		}
	}
	if n != len(want) {
		t.Errorf("%d counted declarations, want %d", n, len(want))
	}
}

func TestOutlineDir(t *testing.T) {
	x := Build(Dir("testdata/mod"))
	check(t, x, ".", "", `.: 6 files (3 Go, 2 TypeScript, 1 Python), 79 lines, 16 declarations (tests left out)
dirs: a/ 1 file, b/ 1 file, cmd/ 1 file, tools/ 1 file, web/ 2 files
links:
  cmd/ -> a/, b/
  a/ -> b/
most used, 1-15 of 15:
  1  used 1  a/a.go:8-8  type Store struct
  2  used 1  a/a.go:16-22  func (s *Store) Add(v string) error
  3  used 1  a/a.go:24-24  func (s *Store) check() error
  4  used 1  a/a.go:27-27  func New() *Store
  5  used 1  b/b.go:6-6  func Full(v string) error
  6  used 1  b/b.go:8-8  type Closer struct
  7  used 1  b/b.go:10-10  func (Closer) Close() error
  8  used 1  tools/x.py:1-3  def load(path):
  9  used 1  web/app.ts:4-11  export class App
  10  used 1  web/app.ts:6-9  title(): string
  11  used 1  web/app.ts:10-10  clean(): string
  12  used 1  web/util.ts:1-3  export function fmtName(n: string): string
  13  used 0  cmd/main.go:10-19  func main()
  14  used 0  tools/x.py:6-7  def run():
  15  used 0  web/app.ts:13-13  export const start = (a: App): string =>`)
	check(t, x, "a", "", `a/: 1 file (1 Go), 27 lines, 5 declarations (tests left out)
files: a.go 5
imports: b/
imported by: cmd/
most used, 1-4 of 4:
  1  used 1  a/a.go:8-8  type Store struct
  2  used 1  a/a.go:16-22  func (s *Store) Add(v string) error
  3  used 1  a/a.go:24-24  func (s *Store) check() error
  4  used 1  a/a.go:27-27  func New() *Store`)
	if got := outline(t, x, "a/", Names, 3); got != `a/: 1 file (1 Go), 27 lines, 5 declarations (tests left out)
files: a.go 5
imports: b/
imported by: cmd/
most used, 3-4 of 4:
  3  used 1  a/a.go:24-24  method Store.check
  4  used 1  a/a.go:27-27  func New` {
		t.Errorf("Outline(a/, names, 3):\n%s", got)
	}
	check(t, x, "b", "", `b/: 1 file (1 Go), 10 lines, 3 declarations (tests left out)
files: b.go 3
imported by: a/, cmd/
most used, 1-3 of 3:
  1  used 1  b/b.go:6-6  func Full(v string) error
  2  used 1  b/b.go:8-8  type Closer struct
  3  used 1  b/b.go:10-10  func (Closer) Close() error`)
	check(t, x, "web", "", `web/: 2 files (2 TypeScript), 16 lines, 5 declarations (tests left out)
files: app.ts 4, util.ts 1
most used, 1-5 of 5:
  1  used 1  web/app.ts:4-11  export class App
  2  used 1  web/app.ts:6-9  title(): string
  3  used 1  web/app.ts:10-10  clean(): string
  4  used 1  web/util.ts:1-3  export function fmtName(n: string): string
  5  used 0  web/app.ts:13-13  export const start = (a: App): string =>`)

	docs := Build(mem("docs/a.md", "# A\n", "docs/b.md", "# B\n", "x.go", "package x\n\nfunc F() {}\n"))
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
	got := outline(t, Build(mem(files...)), ".", "", 0)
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
	x := Build(Dir(root))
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
		if !errors.As(err, &r) || !strings.HasPrefix(r.Text, "no "+p+" in the tree.") {
			t.Errorf("Outline(%q) = %v, want a not-in-the-tree refusal", p, err)
		}
	}
	if len(x.Refs()) != 0 {
		t.Errorf("%d references, want none", len(x.Refs()))
	}
}

func TestRepositoryBuild(t *testing.T) {
	start := time.Now()
	x := Build(Dir("../.."))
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
