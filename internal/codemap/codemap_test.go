package codemap_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codemap"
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

func outline(t *testing.T, x *codemap.Index, path string, d codemap.Detail, from int) string {
	t.Helper()
	got, err := x.Outline(path, d, from)
	if err != nil {
		t.Fatalf("Outline(%q, %q, %d): %v", path, d, from, err)
	}
	return got
}

func check(t *testing.T, x *codemap.Index, path string, d codemap.Detail, want string) {
	t.Helper()
	if got := outline(t, x, path, d, 0); got != want {
		t.Errorf("Outline(%q, %q):\n%s\nwant:\n%s", path, d, got, want)
	}
}

func TestOutlineFile(t *testing.T) {
	x := codemap.Build(t.Context(), codemap.Dir(t.Context(), "testdata/mod"))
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
	check(t, x, "tools/x.py", codemap.Signatures, `tools/x.py: 7 lines, 2 declarations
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

	check(t, x, "a/a.go", codemap.Names, `a/a.go: 27 lines, 5 declarations
  8-8  type Store  used 1
  10-13  const (Max, min)
  16-22  method Store.Add  used 0 ~1
  24-24  method Store.check  used 1
  27-27  func New  used 1`)
	check(t, x, "web/app.ts", codemap.Names, `web/app.ts: 13 lines, 4 declarations
  4-11  type App  used 1
  6-9  method App.title  used 0 ~1
  10-10  method App.clean  used 1
  13-13  func start  used 0`)
	check(t, x, "tools/x.py", codemap.Names, `tools/x.py: 7 lines, 2 declarations
  1-3  func load  used 1
  6-7  func run  used 0`)

	check(t, x, "a/a.go", codemap.Docs, `a/a.go: 27 lines, 5 declarations
  8-8  type Store struct  used 1
      Store keeps items.
  10-13  const (Max, min)
  16-22  func (s *Store) Add(v string) error  used 0 ~1
      Add puts v in the store.
  24-24  func (s *Store) check() error  used 1
  27-27  func New() *Store  used 1
      New makes a store.`)
	check(t, x, "web/app.ts", codemap.Docs, `web/app.ts: 13 lines, 4 declarations
  4-11  export class App  used 1
      App holds the page state.
  6-9  title(): string  used 0 ~1
  10-10  clean(): string  used 1
  13-13  export const start = (a: App): string =>  used 0`)
	check(t, x, "tools/x.py", codemap.Docs, `tools/x.py: 7 lines, 2 declarations
  1-3  def load(path):  used 1
      Load reads a file.
  6-7  def run():  used 0`)

}

func TestOutlineRefusals(t *testing.T) {
	x := codemap.Build(t.Context(), codemap.Dir(t.Context(), "testdata/mod"))
	for _, c := range []struct {
		path string
		d    codemap.Detail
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
		{"a:5", codemap.Code, 0, "a/ is a directory: send a file's path:line."},
	} {
		_, err := x.Outline(c.path, c.d, c.from)
		var r *codemap.Refusal
		if !errors.As(err, &r) || r.Text != c.want {
			t.Errorf("Outline(%q, %q, %d) = %v, want refusal %q", c.path, c.d, c.from, err, c.want)
		}
	}
	_, err := codemap.Build(t.Context(), mem("e.go", "package x\n")).Outline("e.go:1", "", 0)
	var r *codemap.Refusal
	if want := "e.go has no declaration: read it with offset and limit."; !errors.As(err, &r) || r.Text != want {
		t.Errorf("Outline(e.go:1) = %v, want refusal %q", err, want)
	}
	for _, p := range []string{"../x.go", "/etc/passwd", "../../etc/passwd"} {
		_, err := x.Outline(p, "", 0)
		var r *codemap.Refusal
		if !errors.As(err, &r) || !strings.HasPrefix(r.Text, "no ") || !strings.Contains(r.Text, "in the tree") {
			t.Errorf("Outline(%q) = %v, want a not-in-the-tree refusal", p, err)
		}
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
	files, readErr := codemap.Tar(t.Context(), bytes.NewReader(in))
	x := codemap.Build(t.Context(), files)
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
	var r *codemap.Refusal
	if !errors.As(err, &r) || r.Text != want {
		t.Errorf("Outline over the budget = %v, want refusal %q", err, want)
	}
	x.Read = "file, from and to"
	_, err = x.Uses("f1.go:1", 1, 0)
	if want := strings.Replace(want, "offset and limit", "file, from and to", 1); !errors.As(err, &r) || r.Text != want {
		t.Errorf("Uses over the budget = %v, want refusal %q", err, want)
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

	files, readErr := codemap.Tar(t.Context(), bytes.NewReader(buf.Bytes()))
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
		files, readErr := codemap.Tar(t.Context(), bytes.NewReader(in))
		for range files {
		}
		if readErr() == nil {
			t.Errorf("Tar of a %s stream: no error", name)
		}
	}
}

func TestOutlineDir(t *testing.T) {
	x := codemap.Build(t.Context(), codemap.Dir(t.Context(), "testdata/mod"))
	check(t, x, ".", "", `.: 6 files (3 Go, 2 TypeScript, 1 Python), 79 lines, 16 declarations (without tests)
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
	check(t, x, "a", "", `a/: 1 file (1 Go), 27 lines, 5 declarations (without tests)
files: a.go 5
tests: a_test.go 1
imports: b/
imported by: cmd/
most used, 1-4 of 4:
  1  used 1  a/a.go:8-8  type Store struct
  2  used 1  a/a.go:24-24  func (s *Store) check() error
  3  used 1  a/a.go:27-27  func New() *Store
  4  used 0 ~1  a/a.go:16-22  func (s *Store) Add(v string) error`)
	if got := outline(t, x, "a/", codemap.Names, 3); got != `a/: 1 file (1 Go), 27 lines, 5 declarations (without tests)
files: a.go 5
tests: a_test.go 1
imports: b/
imported by: cmd/
most used, 3-4 of 4:
  3  used 1  a/a.go:27-27  func New
  4  used 0 ~1  a/a.go:16-22  method Store.Add` {
		t.Errorf("Outline(a/, names, 3):\n%s", got)
	}
	check(t, x, "b", "", `b/: 1 file (1 Go), 10 lines, 3 declarations (without tests)
files: b.go 3
imported by: a/, cmd/
most used, 1-3 of 3:
  1  used 1  b/b.go:6-6  func Full(v string) error
  2  used 1  b/b.go:8-8  type Closer struct
  3  used 0 ~1  b/b.go:10-10  func (Closer) Close() error`)
	check(t, x, "web", "", `web/: 2 files (2 TypeScript), 16 lines, 5 declarations (without tests)
files: app.ts 4, util.ts 1
most used, 1-5 of 5:
  1  used 1  web/app.ts:4-11  export class App
  2  used 1  web/app.ts:10-10  clean(): string
  3  used 1  web/util.ts:1-3  export function fmtName(n: string): string
  4  used 0 ~1  web/app.ts:6-9  title(): string
  5  used 0  web/app.ts:13-13  export const start = (a: App): string =>`)

	docs := codemap.Build(t.Context(), mem("docs/a.md", "# A\n", "docs/b.md", "# B\n", "x.go", "package x\n\nfunc F() {}\n"))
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
		var r *codemap.Refusal
		if !errors.As(err, &r) || r.Text != c.want {
			t.Errorf("Outline(%q, %d) = %v, want refusal %q", c.path, c.from, err, c.want)
		}
	}
}

const compact = "\nCompact form: comments and blank lines are out, and a guard is on one line. Read the range before an edit."

func TestCodeOne(t *testing.T) {
	x := codemap.Build(t.Context(), codemap.Dir(t.Context(), "testdata/mod"))
	check(t, x, "a/a.go:17", codemap.Code, `a/a.go:16-22  func (s *Store) Add(v string) error  used 0 ~1
16	func (s *Store) Add(v string) error {
17-19		if len(s.items) >= Max { return b.Full(v) }
20		s.items = append(s.items, v)
21		return s.check()
22	}`+compact)
	check(t, x, "web/app.ts:7", codemap.Code, `web/app.ts:6-9  title(): string  used 0 ~1
6	  title(): string {
7	    if (!this.name) return "none"
8	    return fmtName(this.clean())
9	  }`+compact)
	check(t, x, "a/a.go:11", codemap.Code, `a/a.go:10-13  const (Max, min)
10	const (
11		Max = 3
12		min = 1
13	)`+compact)
}

func uses(t *testing.T, x *codemap.Index, symbol string, depth, from int) string {
	t.Helper()
	got, err := x.Uses(symbol, depth, from)
	if err != nil {
		t.Fatalf("Uses(%q, %d, %d): %v", symbol, depth, from, err)
	}
	return got
}

func checkUses(t *testing.T, x *codemap.Index, symbol string, depth int, want string) {
	t.Helper()
	if got := uses(t, x, symbol, depth, 0); got != want {
		t.Errorf("Uses(%q, %d):\n%s\nwant:\n%s", symbol, depth, got, want)
	}
}

func TestUses(t *testing.T) {
	x := codemap.Build(t.Context(), codemap.Dir(t.Context(), "testdata/mod"))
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

func TestUsesRefusals(t *testing.T) {
	x := codemap.Build(t.Context(), func(yield func(string, []byte) bool) {
		for p, src := range codemap.Dir(t.Context(), "testdata/mod") {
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
		var r *codemap.Refusal
		if !errors.As(err, &r) || r.Text != c.want {
			t.Errorf("Uses(%q, %d, %d) = %v, want refusal %q", c.symbol, c.depth, c.from, err, c.want)
		}
	}
	_, err := x.Uses(strings.Repeat("y", 300), 0, 0)
	if r := (*codemap.Refusal)(nil); !errors.As(err, &r) || !strings.HasPrefix(r.Text, `no declaration named "`+strings.Repeat("y", 200)+`…". Near: `) {
		t.Errorf("Uses of 300 bytes = %v, want the name cut at 200 and quoted", err)
	}
	for _, s := range []string{"../../etc/passwd:1", "/etc/passwd:1"} {
		_, err := x.Uses(s, 0, 0)
		var r *codemap.Refusal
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

func TestQualifierChain(t *testing.T) {
	src := "package c\n\ntype T struct{}\n\nfunc (T) A() T { return T{} }\n\nfunc F() {\n\tb()" + strings.Repeat(".A()", 16000) + "\n}\n"
	files := mem("c.go", src, "g.go", "package c\n\nimport \"time\"\n\nfunc G() { time.Now().A() }\n")
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	x := codemap.Build(t.Context(), files)
	runtime.ReadMemStats(&after)
	// The build takes about 100 ms, and 2.6 s when a match may start at any
	// depth: the best of three under 1 s.
	best := time.Hour
	for range 3 {
		start := time.Now()
		codemap.Build(t.Context(), files)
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
	// The one reference is F's chain to T.A, by name: time.Now().A() in G names no declaration.
	checkUses(t, x, "T.A", 1, `func (T) A() T
c.go:5-5
used by 1:
  1 ~  c.go:7-9  func F  at 8
uses 0:
~ marks a match by name only.`)
	checkUses(t, x, "G", 1, `func G()
g.go:5-5
used by 0:
uses 0:`)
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

// A context that ends stops the readers and Build, and the index refuses
// with its cause.
func TestDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeoutCause(t.Context(), 0, errors.New("indexing the tree took over 20s"))
	defer cancel()
	<-ctx.Done()
	files, readErr := codemap.Tar(ctx, bytes.NewReader(tgzOf(t, "a.go", "package a\n")))
	x := codemap.Build(ctx, files)
	if err := readErr(); err != nil {
		t.Errorf("Tar's error = %v, want none: the deadline is no read error", err)
	}
	want := "indexing the tree took over 20s: outline and uses stop there. grep it, and read ranges with offset and limit."
	if _, err := x.Uses("a.go:1", 1, 0); err == nil || err.Error() != want {
		t.Errorf("Uses past the deadline = %v, want refusal %q", err, want)
	}
	n := 0
	for range codemap.Dir(ctx, "testdata/mod") {
		n++
	}
	if n != 0 {
		t.Errorf("Dir past the deadline read %d files, want none", n)
	}
}
