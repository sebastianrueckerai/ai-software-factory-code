package codehealth_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
)

// Now is Dec 29, so the 28 days are Dec 1 to Dec 28 of the history's window.
func stats(t *testing.T, s *codehealth.Store, repo, path string, detail bool) (string, error) {
	t.Helper()
	return s.Stats(context.Background(), repo, path, detail, winTo)
}

func wantStats(t *testing.T, s *codehealth.Store, path string, detail bool, want string) {
	t.Helper()
	v, err := stats(t, s, "sf/code", path, detail)
	if err != nil {
		t.Fatalf("%q: %v", path, err)
	}
	if v != want {
		t.Errorf("%q detail %v:\n%s\nwant:\n%s", path, detail, v, want)
	}
}

// x has rows in c1 to c6: 6 changes in 6 commits, length 114. It is hotspot 1 of 2 (3648 and 945), shares 5 of 5
// commits with y, and its directory a has 3 alerts and reverts (rank 1), median cost 2 against the project's 3,
// and 3 failed checks (rank 1).
func TestStatsOfAFileThatStandsOutInEveryNumber(t *testing.T) {
	wantStats(t, history(t), "a/x.go", false, `a/x.go: 6 changes in 6 commits in 28 days, length 114 lines
hotspot rank 1 of 2
changes together with b/y.go in 5 of 5 commits
alerts and reverts: 3 in this directory (rank 1)
cost: median 2.00 EUR per card in this directory, project median 3.00 EUR
failed checks: 3 in this directory (rank 1)
detail: true gives every number`)
}

// Directory b holds y alone: 6 changes in 6 commits. Its alerts and reverts are 2 (rank 2 of a, b), its failed
// checks 1 (rank 2); it has two cards, too few for a cost. A trailing slash names the same directory.
func TestStatsOfADirectoryNamesTheTwoNumbersItStandsOutIn(t *testing.T) {
	want := `b: 6 changes in 6 commits in 28 days
alerts and reverts: 2 in this directory (rank 2)
failed checks: 1 in this directory (rank 2)
detail: true gives every number`
	s := history(t)
	wantStats(t, s, "b", false, want)
	wantStats(t, s, "b/", false, want)
}

// z has one change in c2, length 3 - 3 = 0, so it is no hotspot; its directory c holds no card's main change.
func TestStatsOfAFileThatStandsOutNowhere(t *testing.T) {
	s := history(t)
	wantStats(t, s, "c/z.go", false, `c/z.go: 1 changes in 1 commits in 28 days, length 0 lines
nothing stands out here
detail: true gives every number`)
	wantStats(t, s, "c/z.go", true, `c/z.go: 1 changes in 1 commits in 28 days, length 0 lines
hotspot: none in 28 days
changes together: none
alerts and reverts: 0 in this directory
cost: fewer than 3 cards in this directory, project median 3.00 EUR
failed checks: 0 in this directory`)
}

// The whole repository: 2 + 3 + 2 + 2 + 2 + 51 = 62 rows in 6 commits of the window.
func TestStatsOfTheWholeRepository(t *testing.T) {
	s := history(t)
	for _, p := range []string{".", ""} {
		wantStats(t, s, p, false, `.: 62 changes in 6 commits in 28 days
nothing stands out here
detail: true gives every number`)
	}
}

// Detail gives every number with its rank, then the rows of the newest commit with numbers for this path: c5's,
// not c4's, and not those of another path. The hotspot of a/x.go reads c5's complexity: 32 * 12.5 = 400, below
// b/y.go's 35 * 27 = 945.
func TestStatsDetailGivesEveryNumberAndTheStoredMeasurements(t *testing.T) {
	s := history(t)
	ctx := context.Background()
	add := func(commit string, n ...codehealth.Number) {
		if err := s.AddNumbers(ctx, "sf/code", commit, at(12, 15), n); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AddNumbers(ctx, "sf/code", "c4", at(12, 12), []codehealth.Number{{Metric: "complexity", Path: "a/x.go", Value: 99}}); err != nil {
		t.Fatal(err)
	}
	add("c5", codehealth.Number{Metric: "lines", Path: "a/x.go", Value: 114, Unit: "lines"}, codehealth.Number{Metric: "complexity", Path: "a/x.go", Value: 12.5},
		codehealth.Number{Metric: "lines", Path: "b/y.go", Value: 27, Unit: "lines"})
	wantStats(t, s, "a/x.go", true, `a/x.go: 6 changes in 6 commits in 28 days, length 114 lines
hotspot rank 2 of 2: 400
changes together with b/y.go in 5 of 5 commits
alerts and reverts: 3 in this directory (rank 1 of 2)
cost: median 2.00 EUR per card in this directory (rank 1 of 1), project median 3.00 EUR
failed checks: 3 in this directory (rank 1 of 2)
complexity: 12.5
lines: 114 lines`)
}

func TestStatsDetailStopsAtSixtyLines(t *testing.T) {
	s := history(t)
	var n []codehealth.Number
	for i := range 70 {
		n = append(n, codehealth.Number{Metric: fmt.Sprintf("m%02d", i), Path: "a/x.go", Value: float64(i), Unit: "u"})
	}
	if err := s.AddNumbers(context.Background(), "sf/code", "c5", at(12, 15), n); err != nil {
		t.Fatal(err)
	}
	v, _ := stats(t, s, "sf/code", "a/x.go", true)
	lines := strings.Split(v, "\n")
	// 6 lines of numbers and 70 measurements make 76: the first 60, then the count of the rest
	if len(lines) != 61 || lines[59] != "m53: 53 u" || lines[60] != "16 more lines left out" {
		t.Errorf("%d lines, line 60 %q, last %q", len(lines), lines[59], lines[len(lines)-1])
	}
	v, _ = stats(t, s, "sf/code", "a/x.go", false)
	if n := len(strings.Split(v, "\n")); n > 12 {
		t.Errorf("summary has %d lines", n)
	}
}

func TestStatsRefusesAPathWithNoHistoryAndARepositoryWithNone(t *testing.T) {
	s := history(t)
	_, err := stats(t, s, "sf/code", "nope/", false)
	want := `no file or directory "nope" in the stored history of sf/code (main up to 2026-12-20). Give a path relative to the repository root.`
	var r codehealth.Refusal
	if !errors.As(err, &r) || err.Error() != want {
		t.Errorf("unknown path: %v", err)
	}
	_, err = stats(t, s, "sf/empty", "a", false)
	want = `no history is stored for sf/empty yet: the code review routine has not run.`
	if !errors.As(err, &r) || err.Error() != want {
		t.Errorf("no history: %v", err)
	}
}
