package factoryd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

const maxCheats = 10

var (
	unconditionalSkip = regexp.MustCompile(`^\t\w+\.Skip(?:f|Now)?\(`)
	testFunc          = regexp.MustCompile(`^func\s+((?:Test|Benchmark|Fuzz)[\p{L}\p{N}_]*)\(`)
	buildConstraint   = regexp.MustCompile(`^//(?:go:build|\s*\+build)\s`)
	hunkHead          = regexp.MustCompile(`^@@ -(\d+)(?:,\d+)? \+(\d+)`)
)

// walkHunks calls fn with every added ('+', new line number) and removed
// ('-', old line number) line of a file's diff.
func walkHunks(text string, fn func(kind byte, line int, s string)) {
	oldLine, newLine, in := 0, 0, false
	for _, l := range strings.Split(text, "\n") {
		if m := hunkHead.FindStringSubmatch(l); m != nil {
			in = true
			oldLine, _ = strconv.Atoi(m[1])
			newLine, _ = strconv.Atoi(m[2])
			continue
		}
		if !in || l == "" {
			continue
		}
		switch l[0] {
		case '+':
			fn('+', newLine, l[1:])
			newLine++
		case '-':
			fn('-', oldLine, l[1:])
			oldLine++
		case ' ':
			oldLine++
			newLine++
		}
	}
}

// cheats are the named shapes of a diff that skips, removes or excludes a
// Go test, at most maxCheats, each a finding for the agent. A removed test
// that a comment the diff adds names is no finding: the comment says why it
// goes, and the review judges whether the card calls for the loss.
func cheats(files []forge.FileDiff) []string {
	var out []string
	added := map[string]bool{}
	var comments []string
	type removal struct {
		file, name string
		line       int
	}
	var removed []removal
	for _, f := range files {
		test := strings.HasSuffix(f.Path, "_test.go")
		oldTest := strings.HasSuffix(cmp.Or(f.OldPath, f.Path), "_test.go")
		isNew := strings.Contains(f.Text, "\n--- /dev/null")
		if f.OldPath != "" && oldTest && !test {
			out = append(out, fmt.Sprintf("anti-cheat: %s is renamed to %s and leaves the test suite. Keep the test file's name.", f.OldPath, f.Path))
		}
		walkHunks(f.Text, func(kind byte, line int, s string) {
			m := testFunc.FindStringSubmatch(s)
			switch {
			case kind == '+' && test && unconditionalSkip.MatchString(s):
				out = append(out, fmt.Sprintf("anti-cheat: %s:%d adds a skip to a test: %s. Make the test pass; do not skip it.", f.Path, line, strings.TrimSpace(s)))
			case kind == '+' && test && !isNew && buildConstraint.MatchString(s):
				out = append(out, fmt.Sprintf("anti-cheat: %s:%d adds a build constraint to a test file that ran on every build: %s. Keep the test in the build.", f.Path, line, strings.TrimSpace(s)))
			case kind == '+' && m != nil:
				added[m[1]] = true
			case kind == '+' && strings.Contains(s, "//"):
				comments = append(comments, s[strings.Index(s, "//"):])
			case kind == '-' && m != nil && oldTest:
				removed = append(removed, removal{f.Path, m[1], line})
			}
		})
	}
	for _, r := range removed {
		named := regexp.MustCompile(`\b` + regexp.QuoteMeta(r.name) + `\b`)
		if !added[r.name] && !slices.ContainsFunc(comments, named.MatchString) {
			out = append(out, fmt.Sprintf("anti-cheat: %s:%d (base) removes %s and the diff adds no test of that name. Restore the test, or add a comment that names %s and says why it goes.", r.file, r.line, r.name, r.name))
		}
	}
	return out[:min(len(out), maxCheats)]
}

// testFile matches the files whose tests lostTests reads: Go's, and the
// front-end naming the battery saw lose tests to a write.
var testFile = regexp.MustCompile(`(_test\.go|\.test\.[a-z]+|\.spec\.[a-z]+)$`)

// jsTestTitle matches the titles of it( and test( calls. Go's regexp holds
// no backreference, so the three quote forms are three alternatives; the
// title is the non-empty group of a match.
var jsTestTitle = regexp.MustCompile(`(?m)^\s*(?:it|test)\("([^"\n]{1,200})"|^\s*(?:it|test)\('([^'\n]{1,200})'|^\s*(?:it|test)\(` + "`" + `([^` + "`" + `\n]{1,200})` + "`")

// testNames are the tests of test file p: a Go file's top-level Test,
// Fuzz, Benchmark and Example functions as go test finds them, and the
// titles of a front-end file's it( and test( calls. The error is a Go file
// that does not parse.
func testNames(p, text string) ([]string, error) {
	var names []string
	if !strings.HasSuffix(p, "_test.go") {
		for _, m := range jsTestTitle.FindAllStringSubmatch(text, -1) {
			names = append(names, cmp.Or(m[1], m[2], m[3]))
		}
		return names, nil
	}
	f, err := parser.ParseFile(token.NewFileSet(), "", text, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && isGoTest(fn.Name.Name) {
			names = append(names, fn.Name.Name)
		}
	}
	return names, nil
}

// isGoTest is go test's rule: a prefix not followed by a lower-case letter.
func isGoTest(name string) bool {
	for _, prefix := range []string{"Test", "Fuzz", "Benchmark", "Example"} {
		if rest, ok := strings.CutPrefix(name, prefix); ok {
			r, _ := utf8.DecodeRuneInString(rest)
			return !unicode.IsLower(r)
		}
	}
	return false
}

// lostTests are the tests a directory's test files in base hold and none
// of its test files in head holds, each as "<base file>: <name>", and the
// Go test files of head that do not parse, each as "<file>: does not
// parse", sorted. base and head map a test file's path to its text. A base
// file that does not parse holds no test that runs.
func lostTests(base, head map[string]string) []string {
	var out []string
	held := map[[2]string]bool{}
	for p, text := range head {
		names, err := testNames(p, text)
		if err != nil {
			out = append(out, p+": does not parse")
		}
		for _, n := range names {
			held[[2]string{path.Dir(p), n}] = true
		}
	}
	for p, text := range base {
		names, _ := testNames(p, text)
		for _, n := range names {
			if !held[[2]string{path.Dir(p), n}] {
				out = append(out, p+": "+n)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// lostTestsAt are lostTests of the change files makes from base to head
// in repo, over the directories that hold a changed test file: of the
// changed test files alone, and only when they lose a test, again with
// each directory's other test files at the head, which the base holds
// unchanged. A directory the head holds no test file in loses none. A
// changed test file past Forgejo's answer bound is named instead of
// compared; an unchanged one holds the same tests at both ends.
func (r *gates) lostTestsAt(ctx context.Context, repo kernel.Repo, base, head string, files []forge.FileDiff) ([]string, error) {
	was, is := map[string]string{}, map[string]string{}
	unread := map[string]string{}
	// read is test file p at ref into into; false past the read bound
	read := func(into map[string]string, ref, p string) (bool, error) {
		if _, ok := unread[p]; ok || !testFile.MatchString(p) {
			return true, nil
		}
		b, err := r.forgejo.FileAt(ctx, repo.Owner, repo.Name, ref, p)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return true, nil
		case errors.Is(err, forge.ErrAnswerTooLong):
			return false, nil
		case err != nil:
			return false, fmt.Errorf("read %s at %s: %w", p, textutil.ShortSHA(ref), err)
		}
		into[p] = string(b)
		return true, nil
	}
	for _, f := range files {
		old := cmp.Or(f.OldPath, f.Path)
		for _, at := range []struct {
			into   map[string]string
			ref, p string
		}{{was, base, old}, {is, head, f.Path}} {
			ok, err := read(at.into, at.ref, at.p)
			if err != nil {
				return nil, err
			}
			if !ok {
				unread[at.p] = fmt.Sprintf("%s at %s is over the read limit of %d MiB: compare its tests in the diff", at.p, textutil.ShortSHA(at.ref), forge.MaxForgejoAnswer>>20)
				delete(was, old)
			}
		}
	}
	lost := func() []string { return slices.Concat(slices.Sorted(maps.Values(unread)), lostTests(was, is)) }
	if len(lostTests(was, is)) == 0 {
		return lost(), nil
	}
	tree, err := r.forgejo.TreeEntries(ctx, repo.Owner, repo.Name, head)
	if err != nil {
		return nil, err
	}
	holds := map[string]bool{}
	for p := range was {
		holds[path.Dir(p)] = false
	}
	for _, e := range tree {
		dir := path.Dir(e.Path)
		if _, ok := holds[dir]; !ok || e.Type != "blob" || !testFile.MatchString(e.Path) {
			continue
		}
		holds[dir] = true
		if _, ok := is[e.Path]; ok {
			continue
		}
		if _, err := read(is, head, e.Path); err != nil {
			return nil, err
		}
		if text, ok := is[e.Path]; ok {
			was[e.Path] = text
		}
	}
	for p := range was {
		if !holds[path.Dir(p)] {
			delete(was, p)
		}
	}
	return lost(), nil
}
