package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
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
	abs, err := filepath.Abs(fixture)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		args   []string
		stdin  []byte
		code   int
		stdout string
	}{
		{"file", []string{"outline", "a/a.go"}, nil, 0, aGo + outlineEnd},
		{"refusal", []string{"outline", "nope.go"}, nil, 1, "no \"nope.go\" in the tree. Near: go.mod.\n"},
		{"tar", []string{"-tar", "outline", "a/a.go"}, tgz(t), 0, aGo + outlineEnd},
		{"bad tar", []string{"-tar", "outline", "a/a.go"}, []byte("package x\n"), 2, ""},
		{"no command", nil, nil, 2, ""},
		{"absolute", []string{"outline", abs + "/a/a.go"}, nil, 0, aGo + outlineEnd},
		{"absolute path:line", []string{"uses", abs + "/a/a.go:99"}, nil, 1, "a/a.go:99 is in no declaration. Nearest: a/a.go:27 func New.\n"},
		{"outside", []string{"outline", "/etc/passwd"}, nil, 1, "\"/etc/passwd\" is outside the workspace " + abs + ": send a path under it, or one relative to it.\n"},
		{"sibling", []string{"outline", abs + "x/a.go"}, nil, 1, "\"" + abs + "x/a.go\" is outside the workspace " + abs + ": send a path under it, or one relative to it.\n"},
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

// numbersTree is a tree of six files outside tests and one test file.
func numbersTree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for p, src := range map[string]string{
		"main.go":     "package main\n\nfunc main() {\n\tprintln(1)\n}\n",
		"a/a.go":      "package a\n\nfunc Big() int {\n\tx := 1\n\ty := small()\n\treturn x + y\n}\n\nfunc small() int { return 1 }\n\ntype T struct{}\n\nfunc (T) M() {}\n",
		"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestBig(t *testing.T) {\n\tif Big() != 6 {\n\t\tt.Fatal()\n\t}\n}\n",
		"b/b.go":      "package b\n\nfunc Mid() int {\n\treturn 1\n}\n",
		"web/app.ts":  "export function ts1() {\n  return 1;\n}\n",
		"tools/x.py":  "def py1():\n    return 1\n",
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, p), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

type number struct {
	Metric, Path string
	Value        float64
	Unit, Better string
}

// numbers runs codemap numbers and checks that standard output is one JSON
// list of valid entries and nothing else.
func numbers(t *testing.T, args ...string) []number {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if code := run(append([]string{"numbers"}, args...), nil, &stdout, &stderr, "/nonexistent"); code != 0 || stderr.Len() > 0 {
		t.Fatalf("codemap numbers %v: exit %d, error output %q", args, code, stderr.String())
	}
	var raw []map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &raw); err != nil || raw == nil {
		t.Fatalf("standard output is not a JSON list: %v\n%s", err, stdout.String())
	}
	if !bytes.HasSuffix(stdout.Bytes(), []byte("]\n")) || bytes.Count(stdout.Bytes(), []byte("\n")) != 1 {
		t.Errorf("standard output is more than one line of JSON:\n%s", stdout.String())
	}
	seen := map[[2]string]bool{}
	var out []number
	for _, e := range raw {
		if len(e) != 5 {
			t.Errorf("entry %v does not have exactly five keys", e)
		}
		var n number
		b, _ := json.Marshal(map[string]any{"Metric": e["metric"], "Path": e["path"], "Value": e["value"], "Unit": e["unit"], "Better": e["better"]})
		if err := json.Unmarshal(b, &n); err != nil {
			t.Fatalf("entry %v: %v", e, err)
		}
		for _, k := range []string{"metric", "path", "value", "unit", "better"} {
			if _, ok := e[k]; !ok {
				t.Errorf("entry %v lacks %q", e, k)
			}
		}
		if n.Metric == "" || n.Path == "" || n.Unit == "" || math.IsNaN(n.Value) || math.IsInf(n.Value, 0) {
			t.Errorf("entry %v is not valid", e)
		}
		if n.Better != "lower" && n.Better != "higher" && n.Better != "" {
			t.Errorf("entry %v: better is %q", e, n.Better)
		}
		if k := [2]string{n.Metric, n.Path}; seen[k] {
			t.Errorf("entry %v is a duplicate", e)
		} else {
			seen[k] = true
		}
		out = append(out, n)
	}
	return out
}

// With -long 3, by hand. Function lengths outside tests: Big 5, small 1,
// method M 1, Mid 3, main 3, ts1 3, py1 2. TestBig is a test.
//   - long_functions: only Big (5 > 3), in a, so "." 1 and a 1.
//   - function_length_p95: sorted 1 1 2 3 3 3 5, n 7, index ceil(6.65)-1 = 6, so 5.
//   - largest_package_share: lines main.go 5, a/a.go 13 (a_test.go left out),
//     b 5, web 3, tools 2 make 28; 13/28 = 0.4643.
//   - unused_candidates: Big (only the test calls it), T, Mid, ts1 and py1;
//     small has the call of Big, main is left out, and the unused method M is
//     no candidate, as a call through an interface is not resolved. So "." 5, a 2, b 1,
//     tools 1, web 1.
func TestNumbers(t *testing.T) {
	want := []number{
		{"function_length_p95", ".", 5, "lines", "lower"},
		{"largest_package_share", ".", 0.4643, "share", "lower"},
		{"long_functions", ".", 1, "functions", "lower"},
		{"long_functions", "a", 1, "functions", "lower"},
		{"unused_candidates", ".", 5, "declarations", "lower"},
		{"unused_candidates", "a", 2, "declarations", "lower"},
		{"unused_candidates", "b", 1, "declarations", "lower"},
		{"unused_candidates", "tools", 1, "declarations", "lower"},
		{"unused_candidates", "web", 1, "declarations", "lower"},
	}
	got := numbers(t, "-long", "3", numbersTree(t))
	if !slices.Equal(got, want) {
		t.Errorf("codemap numbers -long 3:\n%v\nwant:\n%v", got, want)
	}
}

// By default a function is long over 80 lines: none here, so the one
// long_functions entry is the root's 0.
func TestNumbersDefaultLong(t *testing.T) {
	var long []number
	for _, n := range numbers(t, numbersTree(t)) {
		if n.Metric == "long_functions" {
			long = append(long, n)
		}
	}
	if want := []number{{"long_functions", ".", 0, "functions", "lower"}}; !slices.Equal(long, want) {
		t.Errorf("long_functions entries %v, want %v", long, want)
	}
}

// An empty tree counts 0 at the root for each count, so that a count that
// falls to 0 is stored as 0.
func TestNumbersEmpty(t *testing.T) {
	var stdout, stderr bytes.Buffer
	want := `[{"metric":"long_functions","path":".","value":0,"unit":"functions","better":"lower"},` +
		`{"metric":"unused_candidates","path":".","value":0,"unit":"declarations","better":"lower"}]` + "\n"
	if code := run([]string{"numbers", t.TempDir()}, nil, &stdout, &stderr, "."); code != 0 || stdout.String() != want || stderr.Len() > 0 {
		t.Errorf("codemap numbers on an empty directory: exit %d, %q, error output %q, want exit 0 and %q", code, stdout.String(), stderr.String(), want)
	}
}

func TestNumbersUsage(t *testing.T) {
	for _, args := range [][]string{{"numbers"}, {"numbers", "-from", "1", "."}, {"numbers", "-long", "x", "."}} {
		var stdout, stderr bytes.Buffer
		if code := run(args, nil, &stdout, &stderr, "."); code != 2 || stdout.Len() > 0 {
			t.Errorf("codemap %v: exit %d, %q, want exit 2 and no standard output", args, code, stdout.String())
		}
	}
}
