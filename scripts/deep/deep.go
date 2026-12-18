package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	minSeconds   = 10
	failureLines = 20
	inputBytes   = 1500
)

// fuzzTest is one fuzz function: its package, the file and line it sits at.
type fuzzTest struct {
	Name, Pkg, Dir, File string
	Line                 int
}

var failingInput = regexp.MustCompile(`Failing input written to (\S+)`)

// discover lists the fuzz functions of the test files of every package of
// the module at dir, by parsing the files: no test binary is built.
func discover(dir string) ([]fuzzTest, error) {
	cmd := exec.Command("go", "list", "-json", "./...")
	cmd.Dir = dir
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %w", err)
	}
	var tests []fuzzTest
	dec := json.NewDecoder(bytes.NewReader(out))
	for dec.More() {
		var p struct {
			ImportPath, Dir           string
			TestGoFiles, XTestGoFiles []string
		}
		if err := dec.Decode(&p); err != nil {
			return nil, err
		}
		for _, f := range append(p.TestGoFiles, p.XTestGoFiles...) {
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, filepath.Join(p.Dir, f), nil, 0)
			if err != nil {
				return nil, err
			}
			for _, d := range file.Decls {
				if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Fuzz") {
					tests = append(tests, fuzzTest{Name: fn.Name.Name, Pkg: p.ImportPath, Dir: p.Dir, File: f, Line: fset.Position(fn.Pos()).Line})
				}
			}
		}
	}
	return tests, nil
}

// share is the seconds of each of n fuzz tests out of total.
func share(total, n int) int {
	return max(minSeconds, total/max(n, 1))
}

// crash is what one fuzz run found: the failure's words and the input.
type crash struct {
	test        fuzzTest
	text, input string
	inputName   string
}

// fuzz runs t for seconds. A crash is a failure that wrote its input; any
// other failure is an error.
func fuzz(dir string, t fuzzTest, seconds int) (*crash, error) {
	cmd := exec.Command("go", "test", "-run", "^$", "-fuzz", "^"+t.Name+"$", "-fuzztime", strconv.Itoa(seconds)+"s", t.Pkg) // #nosec G204 G702 -- the names are those of the module's own test files
	cmd.Dir = dir
	raw, err := cmd.CombinedOutput()
	if err == nil {
		return nil, nil
	}
	m := failingInput.FindSubmatch(raw)
	if m == nil {
		return nil, fmt.Errorf("%s in %s failed without a failing input: %v\n%s", t.Name, t.Pkg, err, lastLines(string(raw), 10))
	}
	root, err := os.OpenRoot(t.Dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	input, err := root.ReadFile(string(m[1]))
	if err != nil {
		return nil, err
	}
	if err := root.Remove(string(m[1])); err != nil {
		return nil, err
	}
	lines := strings.Split(string(raw), "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "--- FAIL") {
			lines = lines[i:]
			break
		}
	}
	return &crash{test: t, text: strings.Join(lines[:min(len(lines), failureLines)], "\n"), input: cut(string(input), inputBytes), inputName: filepath.Base(string(m[1]))}, nil
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// run fuzzes every fuzz test of the module at dir and returns the SARIF
// document of its crashes; progress goes to log.
func run(dir string, total int, log io.Writer) ([]byte, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	tests, err := discover(dir)
	if err != nil {
		return nil, err
	}
	seconds := share(total, len(tests))
	results := []any{}
	for _, t := range tests {
		fmt.Fprintf(log, "deep: %s in %s for %d seconds\n", t.Name, t.Pkg, seconds)
		c, err := fuzz(dir, t, seconds)
		if err != nil {
			return nil, err
		}
		if c == nil {
			continue
		}
		rel, err := filepath.Rel(dir, filepath.Join(t.Dir, t.File))
		if err != nil {
			return nil, err
		}
		results = append(results, map[string]any{
			"ruleId":  "fuzz/" + t.Name,
			"level":   "error",
			"message": map[string]any{"text": c.text + "\n\nFailing input:\n" + c.input},
			"locations": []any{map[string]any{"physicalLocation": map[string]any{
				"artifactLocation": map[string]any{"uri": filepath.ToSlash(rel)},
				"region":           map[string]any{"startLine": t.Line},
			}}},
			"partialFingerprints": map[string]any{"input": c.inputName},
		})
	}
	return json.Marshal(map[string]any{
		"version": "2.1.0",
		"$schema": "https://json.schemastore.org/sarif-2.1.0.json",
		"runs":    []any{map[string]any{"tool": map[string]any{"driver": map[string]any{"name": "bash check deep"}}, "results": results}},
	})
}
