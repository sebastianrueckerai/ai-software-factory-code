package scripts

import (
	"bufio"
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// testSources calls each with the slash path, from the module root, of every
// _test.go file the go tool builds, and its bytes.
func testSources(t *testing.T, each func(path string, src []byte)) {
	t.Helper()
	err := filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if p != ".." && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "testdata" || name == "vendor") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel("..", p)
		if err != nil {
			return err
		}
		each(filepath.ToSlash(rel), src)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// budget reads .test-budget: lines of a key and a count, # starts a comment.
func budget(t *testing.T) map[string]int {
	t.Helper()
	f, err := os.Open("../.test-budget")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	want := map[string]int{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, count, ok := strings.Cut(line, " ")
		n, err := strconv.Atoi(strings.TrimSpace(count))
		if !ok || err != nil {
			t.Fatalf(".test-budget: %q is not a key and a count", line)
		}
		want[key] = n
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return want
}

// The test lines of each package directory may only fall: .test-budget holds
// each count, and a count that fell lowers its line in the same commit.
func TestTestLinesOnlyFall(t *testing.T) {
	got := map[string]int{}
	testSources(t, func(path string, src []byte) {
		got[filepath.Dir(path)] += bytes.Count(src, []byte("\n"))
	})
	want := budget(t)
	for dir, n := range got {
		max, ok := want[dir]
		switch {
		case !ok:
			t.Errorf("%s holds %d test lines and has no line in .test-budget: add the line %q", dir, n, dir+" "+strconv.Itoa(n))
		case n > max:
			t.Errorf("%s holds %d test lines, over the %d in .test-budget: delete as many test lines as you add, by a table or a shared helper", dir, n, max)
		case n < max:
			t.Errorf("%s holds %d test lines, under the %d in .test-budget: lower its line to %d", dir, n, max, n)
		}
	}
	for key := range want {
		if _, ok := got[key]; !ok && key != "fakes" {
			t.Errorf(".test-budget names %s, which holds no test file: delete its line", key)
		}
	}
}

// reference is a card, issue or pull request number, or a date.
var reference = regexp.MustCompile(`#[0-9]+|(?i:\b(card|issue|pr|pull request) [0-9]+)|\b20[0-9]{2}-[01][0-9]-[0-3][0-9]\b`)

// A test's doc comment says what the test proves in at most three lines,
// and names no card, issue, pull request or date.
func TestTestDocCommentsAreShortAndNameNoReference(t *testing.T) {
	fset := token.NewFileSet()
	testSources(t, func(path string, src []byte) {
		f, err := parser.ParseFile(fset, path, src, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			t.Error(err)
			return
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") || fn.Doc == nil {
				continue
			}
			at := fset.Position(fn.Doc.Pos())
			if n := fset.Position(fn.Doc.End()).Line - at.Line + 1; n > 3 {
				t.Errorf("%s:%d: the doc comment of %s has %d lines: say what the test proves in at most 3", path, at.Line, fn.Name.Name, n)
			}
			if refs := reference.FindAllString(fn.Doc.Text(), -1); refs != nil {
				t.Errorf("%s:%d: the doc comment of %s names %s: say what the test proves, not where it came from", path, at.Line, fn.Name.Name, strings.Join(refs, ", "))
			}
		}
	})
}

// fake is the name of a test double: a fake, stub, mem or acc type.
var fake = regexp.MustCompile(`^(?i:fake|stub|mem|acc)`)

// The count of test doubles in test files may only fall, as the fakes line
// of .test-budget holds it: a test extends a double that exists.
func TestFakeTypesOnlyFall(t *testing.T) {
	fakes := 0
	fset := token.NewFileSet()
	testSources(t, func(path string, src []byte) {
		f, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
		if err != nil {
			t.Error(err)
			return
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if ts, ok := n.(*ast.TypeSpec); ok && fake.MatchString(ts.Name.Name) {
				fakes++
			}
			return true
		})
	})
	max, ok := budget(t)["fakes"]
	switch {
	case !ok:
		t.Errorf(".test-budget has no fakes line: add the line \"fakes %d\"", fakes)
	case fakes > max:
		t.Errorf("the test files declare %d fake, stub, mem or acc types, over the %d in .test-budget: extend an existing double instead of adding one", fakes, max)
	case fakes < max:
		t.Errorf("the test files declare %d fake, stub, mem or acc types, under the %d in .test-budget: lower its fakes line to %d", fakes, max, fakes)
	}
}
