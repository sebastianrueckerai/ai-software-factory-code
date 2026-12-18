package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// write makes a module at a new directory from files.
func write(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	files["go.mod"] = "module example.com/f\n\ngo 1.22\n"
	for name, content := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const okTest = `package b

import "testing"

func TestPlain(t *testing.T) {}

func FuzzOK(f *testing.F) {
	f.Add("a")
	f.Fuzz(func(t *testing.T, s string) {})
}
`

// A test file's FuzzOK is found and TestPlain is not; FuzzOK is the 7th line of its file.
func TestDiscoverFindsFuzzFunctionsOfTestFilesWithTheirLines(t *testing.T) {
	dir := write(t, map[string]string{"b/b.go": "package b\n", "b/b_test.go": okTest})
	got, err := discover(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := fuzzTest{Name: "FuzzOK", Pkg: "example.com/f/b", Dir: filepath.Join(dir, "b"), File: "b_test.go", Line: 7}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("discover = %+v, want %+v", got, want)
	}
}

// 480 s over 4 tests is 120 each; over 100 tests the minimum of 10 holds;
// no test leaves the whole time to the one that would come.
func TestShareGivesEachTestAnEqualPartWithAMinimum(t *testing.T) {
	for _, c := range []struct{ total, n, want int }{{480, 4, 120}, {480, 100, 10}, {480, 0, 480}, {5, 1, 10}} {
		if got := share(c.total, c.n); got != c.want {
			t.Errorf("share(%d, %d) = %d, want %d", c.total, c.n, got, c.want)
		}
	}
}

type doc struct {
	Version string
	Runs    []struct {
		Results []struct {
			RuleID    string
			Message   struct{ Text string }
			Locations []struct {
				PhysicalLocation struct {
					ArtifactLocation struct{ URI string }
					Region           struct{ StartLine int }
				}
			}
			PartialFingerprints map[string]string
		}
	}
}

func runDoc(t *testing.T, dir string) doc {
	t.Helper()
	t.Chdir(dir)
	raw, err := run(".", 1, 0, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	var d doc
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatalf("%v in %s", err, raw)
	}
	return d
}

// Fuzz tests that pass give one run with an empty list of results, the
// JSON's [] and not null.
func TestRunWithPassingFuzzTestsPrintsAnEmptyResultsList(t *testing.T) {
	dir := write(t, map[string]string{"b/b.go": "package b\n", "b/b_test.go": okTest})
	raw, err := run(dir, 1, 0, io.Discard)
	if err != nil || !strings.Contains(string(raw), `"results":[]`) || !strings.Contains(string(raw), `"version":"2.1.0"`) {
		t.Fatalf("run = %s, %v", raw, err)
	}
}

const crashTest = `package a_test

import (
	"testing"

	"example.com/f/a"
)

func FuzzLong(f *testing.F) {
	f.Add("a")
	f.Fuzz(func(t *testing.T, s string) { a.Long(s) })
}
`

// A string past 5 bytes panics; the fuzz engine finds one from the seed "a".
// The result names the rule, the test file and FuzzLong's line (9) and keeps
// the panic's words and the corpus file's content. It has no fingerprint:
// the rule and the file are its identity, since the engine finds another
// input in each run. The file is gone from the tree after the run. The
// directory is the working directory, as `bash check deep` runs it.
func TestRunTurnsACrashIntoOneResult(t *testing.T) {
	dir := write(t, map[string]string{"a/a.go": "package a\n\nfunc Long(s string) {\n\tif len(s) > 5 {\n\t\tpanic(\"too long\")\n\t}\n}\n", "a/a_test.go": crashTest})
	d := runDoc(t, dir)
	if d.Version != "2.1.0" || len(d.Runs) != 1 || len(d.Runs[0].Results) != 1 {
		t.Fatalf("document %+v, want one run with one result", d)
	}
	r := d.Runs[0].Results[0]
	loc := r.Locations[0].PhysicalLocation
	if r.RuleID != "fuzz/FuzzLong" || loc.ArtifactLocation.URI != "a/a_test.go" || loc.Region.StartLine != 9 {
		t.Errorf("result %q at %s:%d, want fuzz/FuzzLong at a/a_test.go:9", r.RuleID, loc.ArtifactLocation.URI, loc.Region.StartLine)
	}
	for _, want := range []string{"--- FAIL: FuzzLong", "panic: too long", "Failing input:\ngo test fuzz v1\nstring("} {
		if !strings.Contains(r.Message.Text, want) {
			t.Errorf("message lacks %q:\n%s", want, r.Message.Text)
		}
	}
	if failure, _, _ := strings.Cut(r.Message.Text, "\n\nFailing input:\n"); strings.Count(failure, "\n")+1 > failureLines {
		t.Errorf("the failure has %d lines, want at most %d", strings.Count(failure, "\n")+1, failureLines)
	}
	if len(r.PartialFingerprints) != 0 {
		t.Errorf("fingerprints %v, want none", r.PartialFingerprints)
	}
	if left, _ := os.ReadDir(filepath.Join(dir, "a/testdata/fuzz/FuzzLong")); len(left) != 0 {
		t.Errorf("the failing input stays in the tree: %v", left)
	}
}

const seedTest = `package c

import "testing"

func FuzzSeed(f *testing.F) {
	f.Add("toolong")
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 5 {
			t.Fatal("too long")
		}
	})
}
`

// A fuzz test that fails on its seed writes no input and is a finding all
// the same: its failure with no input. A fuzz test that does not build is
// no finding: the run goes on with the other tests, prints its document
// and fails, naming the test. 20 seconds give both tests their 10.
func TestRunReportsASeedFailureAndGoesOnPastATestThatDoesNotBuild(t *testing.T) {
	dir := write(t, map[string]string{
		"b/b.go": "package b\n", "b/b_test.go": "package b\n\nimport \"testing\"\n\nfunc FuzzBad(f *testing.F) { undefined() }\n",
		"c/c.go": "package c\n", "c/c_test.go": seedTest,
	})
	raw, err := run(dir, 20, 0, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "FuzzBad") {
		t.Errorf("error %v, want one that names FuzzBad", err)
	}
	var d doc
	if err := json.Unmarshal(raw, &d); err != nil || len(d.Runs) != 1 || len(d.Runs[0].Results) != 1 {
		t.Fatalf("document %s, %v, want one run with one result", raw, err)
	}
	r := d.Runs[0].Results[0]
	if r.RuleID != "fuzz/FuzzSeed" || !strings.Contains(r.Message.Text, "--- FAIL: FuzzSeed") || !strings.Contains(r.Message.Text, "too long") ||
		strings.Contains(r.Message.Text, "Failing input") {
		t.Errorf("result %s: %s", r.RuleID, r.Message.Text)
	}
}

// With 30 seconds and 10 each, 3 of 5 tests run in a week, the next 3 in
// the next week, round the list: week 0 runs 0 1 2, week 1 runs 3 4 0,
// week 2 runs 1 2 3. Tests that fit run all.
func TestPickRunsAShareOfTheTestsEachWeekInTurn(t *testing.T) {
	tests := []fuzzTest{{Name: "F0"}, {Name: "F1"}, {Name: "F2"}, {Name: "F3"}, {Name: "F4"}}
	for _, c := range []struct {
		total, week int
		want        string
	}{{30, 0, "F0 F1 F2"}, {30, 1, "F3 F4 F0"}, {30, 2, "F1 F2 F3"}, {50, 7, "F0 F1 F2 F3 F4"}, {5, 3, "F3"}} {
		var names []string
		for _, ft := range pick(tests, c.total, c.week) {
			names = append(names, ft.Name)
		}
		if got := strings.Join(names, " "); got != c.want {
			t.Errorf("pick(5 tests, %d, week %d) = %s, want %s", c.total, c.week, got, c.want)
		}
	}
}

func TestCutKeepsWholeCharacters(t *testing.T) {
	if got := cut("aé", 2); got != "a" {
		t.Errorf("cut = %q, want a", got)
	}
}
