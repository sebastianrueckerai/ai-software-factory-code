package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func has(es []Entry, metric, path string, value float64) bool {
	return slices.ContainsFunc(es, func(e Entry) bool { return e.Metric == metric && e.Path == path && e.Value == value })
}

func count(es []Entry, metric string) int {
	n := 0
	for _, e := range es {
		if e.Metric == metric {
			n++
		}
	}
	return n
}

// Three files in two directories, by hand:
//   - code_lines: "." 150+100+50 = 300, a 250, b 50.
//   - comment_ratio: "." 38/300*100 = 12.67 so 12.7; a 36/250*100 = 14.4;
//     b has under 200 code lines, so none.
//   - complexity: "." 4+0+6 = 10, files a/x.go 4 and b/z.go 6; a/y.go has 0.
//   - complexity_concentration: 3 files, 5% of 3 rounds up to 1 file: 6/10 = 0.6.
func TestSccEntries(t *testing.T) {
	raw := `[{"Name":"Go","Files":[
		{"Location":"a/x.go","Code":150,"Comment":30,"Complexity":4},
		{"Location":"a/y.go","Code":100,"Comment":6,"Complexity":0}]},
		{"Name":"Shell","Files":[{"Location":"b/z.go","Code":50,"Comment":2,"Complexity":6}]}]`
	es, err := sccEntries([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []Entry{
		{"code_lines", ".", 300, "lines", ""},
		{"code_lines", "a", 250, "lines", ""},
		{"code_lines", "b", 50, "lines", ""},
		{"comment_ratio", ".", 12.7, "comment lines per 100 code lines", "lower"},
		{"comment_ratio", "a", 14.4, "comment lines per 100 code lines", "lower"},
		{"complexity", ".", 10, "branch points", "lower"},
		{"complexity", "a/x.go", 4, "branch points", "lower"},
		{"complexity", "b/z.go", 6, "branch points", "lower"},
		{"complexity_concentration", ".", 0.6, "share", "lower"},
	} {
		if !slices.Contains(es, w) {
			t.Errorf("entries lack %+v", w)
		}
	}
	if len(es) != 9 {
		t.Errorf("%d entries, want the 9 above: %+v", len(es), es)
	}
}

func TestSccEntriesRefuseOtherOutput(t *testing.T) {
	if _, err := sccEntries([]byte("not json")); err == nil {
		t.Error("no error for output that is no JSON")
	}
}

// Files of complexity 1..n, one line of code each. The top 5% is ceil(n/20)
// files: n=1 gives 1 file (5/5 = 1); n=20 gives 1 file, 20/210 = 0.0952;
// n=21 gives 2 files, (21+20)/231 = 0.1775. A file without code does not count
// and adds no file, and no complexity gives no share.
func TestConcentration(t *testing.T) {
	series := func(n int) []sccFile {
		var fs []sccFile
		for i := 1; i <= n; i++ {
			fs = append(fs, sccFile{Location: fmt.Sprint(i), Code: 1, Complexity: i})
		}
		return fs
	}
	for _, tt := range []struct {
		files []sccFile
		want  float64
	}{
		{[]sccFile{{Code: 1, Complexity: 5}}, 1},
		{series(20), 0.0952},
		{series(21), 0.1775},
		{append(series(20), sccFile{Code: 0, Complexity: 1000}), 0.0952},
	} {
		if got, ok := concentration(tt.files); !ok || got != tt.want {
			t.Errorf("concentration of %d files = %v, %v; want %v", len(tt.files), got, ok, tt.want)
		}
	}
	if _, ok := concentration([]sccFile{{Code: 3}}); ok {
		t.Error("a share of a total of 0")
	}
}

// By hand: a/x.go holds 1-10 and 8-20, which join to 1-20: 20 lines. a/y.go
// holds 5-14: 10 lines. b/z.go holds 1-13: 13 lines, and 1-3 twice, which
// counts once. Files have 100, 100 and 200 lines: a 30/200 = 0.15,
// b 13/200 = 0.065. c/w.go (50 lines) shares 1-3 with b/z.go: c 3/50 = 0.06,
// and "." 46/450 = 0.1022.
func TestDuplicationEntries(t *testing.T) {
	plumbing := `a/x.go:1-10: duplicate of a/y.go:5-14
a/x.go:8-20: duplicate of b/z.go:1-13
a/y.go:5-14: duplicate of a/x.go:1-10
b/z.go:1-13: duplicate of a/x.go:8-20
b/z.go:1-3: duplicate of c/w.go:1-3
`
	es, err := duplicationEntries(plumbing, map[string]int{"a/x.go": 100, "a/y.go": 100, "b/z.go": 200, "c/w.go": 50})
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []Entry{
		{"duplication_share", ".", 0.1022, "share", "lower"},
		{"duplication_share", "a", 0.15, "share", "lower"},
		{"duplication_share", "b", 0.065, "share", "lower"},
		{"duplication_share", "c", 0.06, "share", "lower"},
	} {
		if !slices.Contains(es, w) {
			t.Errorf("entries lack %+v, have %+v", w, es)
		}
	}
	if len(es) != 4 {
		t.Errorf("%d entries, want 4", len(es))
	}
}

func TestDuplicationEntriesWithoutClones(t *testing.T) {
	es, err := duplicationEntries("", map[string]int{"a/x.go": 10, "b/y.go": 10})
	if err != nil || len(es) != 1 || es[0].Path != "." || es[0].Value != 0 {
		t.Errorf("= %+v, %v; want one entry for . of 0", es, err)
	}
	if _, err := duplicationEntries("garbage\n", nil); err == nil {
		t.Error("no error for a line that is no clone")
	}
}

func TestSuppressionCount(t *testing.T) {
	src := strings.Join([]string{"x := 1 //" + "nolint", "plain", "# " + "noqa", "a // b " + "eslint-disable-next-line", "#" + "nosec and //" + "nolint"}, "\n")
	if got := suppressionCount(src); got != 4 {
		t.Errorf("suppressionCount = %d, want 4 lines with a marker", got)
	}
}

// measure.go holds the marker list and no suppression, so the list does not
// count itself; main.go holds the one suppression of the call of scc.
func TestProgramDoesNotCountItself(t *testing.T) {
	for f, want := range map[string]int{"measure.go": 0, "main.go": 1} {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if n := suppressionCount(string(src)); n != want {
			t.Errorf("%s holds %d lines with a marker, want %d", f, n, want)
		}
	}
}

// Dirs: file a/b/c.go counts for a/b, a and ".". A file at the root counts for ".".
func TestSuppressionEntries(t *testing.T) {
	es := suppressionEntries(map[string]int{"a/b/c.go": 2, "a/d.go": 1, "e.go": 0, "f/g.go": 0})
	want := []Entry{{"suppressions", ".", 3, "lines", "lower"}, {"suppressions", "a", 3, "lines", "lower"}, {"suppressions", "a/b", 2, "lines", "lower"}}
	slices.SortFunc(es, func(a, b Entry) int { return strings.Compare(a.Path, b.Path) })
	if !slices.Equal(es, want) {
		t.Errorf("= %+v, want %+v", es, want)
	}
}

func TestMeasured(t *testing.T) {
	for p, want := range map[string]bool{
		"a/b.go": true, "x.py": true, "a_test.go": false, "web/a.test.ts": false, "web/a.test.js": false,
		"t/foo_test.py": false, "t/test_foo.py": false, "test_foo.py": false, "t/testy.py": true,
		"a/testdata/x.go": false, "testdata/x.go": false, "vendor/x.go": false, "web/node_modules/x.js": false,
		"web/app.min.js": false, "web/app.js": true,
	} {
		if got := measured(p); got != want {
			t.Errorf("measured(%q) = %v, want %v", p, got, want)
		}
	}
}

// Five thousand and three entries, three of them per-file complexity with the
// values 5, 1 and 3, and a "." one: the cap drops 1, 3 and 5 only as far as the
// excess of 3 needs, so all three go and "." stays.
func TestFinishCapsPerFileComplexity(t *testing.T) {
	es := []Entry{{"complexity", ".", 9, "u", "lower"}, {"complexity", "x", 5, "u", "lower"}, {"complexity", "y", 1, "u", "lower"}, {"complexity", "z", 3, "u", "lower"}}
	for i := 0; i < maxEntries-1; i++ {
		es = append(es, Entry{"code_lines", fmt.Sprint(i), 1, "u", ""})
	}
	if len(es) != maxEntries+3 {
		t.Fatal(len(es))
	}
	out, dropped, err := finish(es)
	if err != nil || dropped != 3 || len(out) != maxEntries || !has(out, "complexity", ".", 9) || count(out, "complexity") != 1 {
		t.Errorf("dropped %d, %d entries, %v; want 3 dropped, %d entries, only the . complexity", dropped, len(out), err, maxEntries)
	}
	// 2 over the cap: the two lowest, y (1) and z (3), go, x (5) stays.
	out, dropped, err = finish(es[:maxEntries+2])
	if err != nil || dropped != 2 || !has(out, "complexity", "x", 5) || has(out, "complexity", "y", 1) {
		t.Errorf("dropped %d, %v; want y and z dropped, x kept", dropped, err)
	}
}

func TestFinishRefusesWhatCapCannotFix(t *testing.T) {
	var es []Entry
	for i := 0; i <= maxEntries; i++ {
		es = append(es, Entry{"code_lines", fmt.Sprint(i), 1, "u", ""})
	}
	if _, _, err := finish(es); err == nil {
		t.Error("no error for too many entries without per-file complexity")
	}
}

func TestFinishValidates(t *testing.T) {
	good := Entry{"m", "p", 1, "u", "lower"}
	for name, es := range map[string][]Entry{
		"no metric": {{"", "p", 1, "u", ""}},
		"no path":   {{"m", "", 1, "u", ""}},
		"NaN":       {{"m", "p", math.NaN(), "u", ""}},
		"Inf":       {{"m", "p", math.Inf(1), "u", ""}},
		"better":    {{"m", "p", 1, "u", "sideways"}},
		"duplicate": {good, good},
	} {
		if _, _, err := finish(es); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	out, _, err := finish([]Entry{{"b", "a", 1, "u", "higher"}, {"a", "z", 1, "u", ""}, {"a", "b", 1, "u", ""}})
	if err != nil || out[0].Path != "b" || out[1].Path != "z" || out[2].Metric != "b" {
		t.Errorf("= %+v, %v; want sorted by metric then path", out, err)
	}
}

// Runs the program on a tiny repository with the pinned tools, which need the
// module proxy.
//
// By hand: a/a.go has 7 code lines, 1 comment line and one branch point;
// b/b.go has 2 code lines, one suppression and no branch point; the test file
// is left out. So code_lines "." 9, a 7, b 2; comment_ratio 1/9*100 = 11.1; complexity "." 1 and a/a.go 1; with two files with code,
// one file is the top 5% and holds all complexity: concentration 1.
func TestProgramOnATinyRepository(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{sccModule, duplModule} {
		if out, err := exec.Command("go", "list", "-m", m).CombinedOutput(); err != nil {
			t.Skipf("the module proxy does not answer for %s: %v\n%s", m, err, out)
		}
	}
	es := measureRepository(t, root, map[string]string{
		"a/a.go":      "package a\n\n// F is one.\nfunc F(x int) int {\n\tif x > 1 {\n\t\treturn 1 // c\n\t}\n\treturn 2\n}\n",
		"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) {\n\tif F(1) != 2 {\n\t\tt.Fatal()\n\t}\n}\n",
		"b/b.go":      "package b\n\nvar X = 1 //" + "nolint\n",
	})
	for _, w := range []Entry{
		{"code_lines", ".", 9, "lines", ""},
		{"code_lines", "a", 7, "lines", ""},
		{"code_lines", "b", 2, "lines", ""},
		{"comment_ratio", ".", 11.1, "comment lines per 100 code lines", "lower"},
		{"complexity", ".", 1, "branch points", "lower"},
		{"complexity", "a/a.go", 1, "branch points", "lower"},
		{"complexity_concentration", ".", 1, "share", "lower"},
		{"suppressions", ".", 1, "lines", "lower"},
		{"suppressions", "b", 1, "lines", "lower"},
		{"duplication_share", ".", 0, "share", "lower"},
	} {
		if !slices.Contains(es, w) {
			t.Errorf("entries lack %+v", w)
		}
	}
	if count(es, "function_length_p95") != 1 {
		t.Error("codemap's entries are not in the list")
	}
}

// measureRepository builds the program and codemap from root, writes files
// into a new git repository, stages them and returns the program's list.
func measureRepository(t *testing.T, root string, files map[string]string) []Entry {
	t.Helper()
	bin := t.TempDir()
	for name, pkg := range map[string]string{"measure": "./scripts/measure", "codemap": "./cmd/codemap"} {
		cmd := exec.Command("go", "build", "-o", filepath.Join(bin, name), pkg)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go build %s: %v\n%s", pkg, err, out)
		}
	}
	repo := t.TempDir()
	for p, src := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(repo, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, p), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	cmd := exec.Command(filepath.Join(bin, "measure"))
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	stdout, err := cmd.Output()
	if err != nil {
		t.Fatalf("measure: %v\n%s", err, err.(*exec.ExitError).Stderr)
	}
	var es []Entry
	if err := json.Unmarshal(stdout, &es); err != nil {
		t.Fatalf("standard output is no list: %v\n%s", err, stdout)
	}
	return es
}

// A repository that tracks no file gets the row of "." of each count at 0:
// code_lines, complexity and suppressions here, long_functions and
// unused_candidates from codemap. scc and dupl do not run.
func TestProgramOnARepositoryWithNoFileCountsZeroAtTheRoot(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	es := measureRepository(t, root, nil)
	want := []Entry{
		{"code_lines", ".", 0, "lines", ""},
		{"complexity", ".", 0, "branch points", "lower"},
		{"long_functions", ".", 0, "functions", "lower"},
		{"suppressions", ".", 0, "lines", "lower"},
		{"unused_candidates", ".", 0, "declarations", "lower"},
	}
	if !slices.Equal(es, want) {
		t.Errorf("entries %+v, want %+v", es, want)
	}
}
