package codehealth_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
)

var (
	winFrom = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	winTo   = time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
)

func at(month time.Month, d int) time.Time { return time.Date(2026, month, d, 10, 0, 0, 0, time.UTC) }

func must(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// history seeds sf/code (window Dec 1 to Dec 28). Changes, each as added/deleted:
//
//	c0 Nov 20  a/x.go 100/0, README.md 10/0           (before the window)
//	c1 Dec 2   a/x.go 10/2, b/y.go 5/1
//	c2 Dec 5   a/x.go 4/4, b/y.go 20/0, c/z.go 3/3
//	c3 Dec 9   a/x.go 1/1, b/y.go 2/2
//	c4 Dec 12  a/x.go 6/0, b/y.go 1/0
//	c5 Dec 15  a/x.go 2/2, b/y.go 3/1
//	c6 Dec 20  a/x.go, b/y.go and 49 files of e/, all 0/0: 51 files, a bulk commit
//
// Cards k0 to k5 merged as c0 to c5, each finished on its commit's day:
//
//	k0 Nov 20, reverted Dec 3, alert fp0 (raised Nov 10)   directory a (x.go 100 against README 10)
//	k1 Dec 2   a 12 lines, b 6                                directory a
//	k2 Dec 5   a 8, b 20, c 6                                 directory b, fixes fp1 (alert Dec 3)
//	k3 Dec 9   a 2, b 4                                       directory b, fixes fp2 (alert Dec 1)
//	k4 Dec 12  a 6, b 1                                       directory a, reverted Dec 20
//	k5 Dec 15  a 4, b 4                                       directory a (tie, first name), reverted Dec 28
//
// sf/other has its own change of a/x.go, which no query of sf/code may count.
func history(t *testing.T) *codehealth.Store {
	s, db := store(t)
	ctx := context.Background()
	rows := []codehealth.Change{
		{Commit: "c0", CommittedAt: at(11, 20), Path: "a/x.go", Added: 100}, {Commit: "c0", CommittedAt: at(11, 20), Path: "README.md", Added: 10},
		{Commit: "c1", CommittedAt: at(12, 2), Path: "a/x.go", Added: 10, Deleted: 2}, {Commit: "c1", CommittedAt: at(12, 2), Path: "b/y.go", Added: 5, Deleted: 1},
		{Commit: "c2", CommittedAt: at(12, 5), Path: "a/x.go", Added: 4, Deleted: 4}, {Commit: "c2", CommittedAt: at(12, 5), Path: "b/y.go", Added: 20},
		{Commit: "c2", CommittedAt: at(12, 5), Path: "c/z.go", Added: 3, Deleted: 3},
		{Commit: "c3", CommittedAt: at(12, 9), Path: "a/x.go", Added: 1, Deleted: 1}, {Commit: "c3", CommittedAt: at(12, 9), Path: "b/y.go", Added: 2, Deleted: 2},
		{Commit: "c4", CommittedAt: at(12, 12), Path: "a/x.go", Added: 6}, {Commit: "c4", CommittedAt: at(12, 12), Path: "b/y.go", Added: 1},
		{Commit: "c5", CommittedAt: at(12, 15), Path: "a/x.go", Added: 2, Deleted: 2}, {Commit: "c5", CommittedAt: at(12, 15), Path: "b/y.go", Added: 3, Deleted: 1},
		{Commit: "c6", CommittedAt: at(12, 20), Path: "a/x.go"}, {Commit: "c6", CommittedAt: at(12, 20), Path: "b/y.go"},
	}
	for i := range 49 {
		rows = append(rows, codehealth.Change{Commit: "c6", CommittedAt: at(12, 20), Path: fmt.Sprintf("e/f%d.go", i)})
	}
	if _, err := s.AddChanges(ctx, "sf/code", rows); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddChanges(ctx, "sf/other", []codehealth.Change{{Commit: "o1", CommittedAt: at(12, 3), Path: "a/x.go", Added: 999}}); err != nil {
		t.Fatal(err)
	}
	card := func(id, commit string, finished time.Time, reverted any, fp string) {
		must(t, db, `INSERT INTO tasks (id, repository, kind, source, status, track, objective, budget_eur, created_at, finished_at, merge_commit, reverted_at, alert_fingerprint)
			VALUES ($1, 'sf/code', 'agent', 'webhook', 'done', 'direct', 'work', 1, $3, $3, $2, $4, $5)`, id, commit, finished, reverted, fp)
	}
	card("k0", "c0", at(11, 20), at(12, 3), "fp0")
	card("k1", "c1", at(12, 2), nil, "")
	card("k2", "c2", at(12, 5), nil, "fp1")
	card("k3", "c3", at(12, 9), nil, "fp2")
	card("k4", "c4", at(12, 12), at(12, 20), "")
	card("k5", "c5", at(12, 15), at(12, 28), "")
	alert := func(fp string, raised time.Time) {
		must(t, db, `INSERT INTO alerts (kind, source, task_id, fingerprint, raised_at) VALUES ('alert', 'x', 'k0', $1, $2)`, fp, raised)
	}
	alert("fp0", at(11, 10))
	alert("fp1", at(12, 3))
	alert("fp2", at(12, 1))
	for task, eur := range map[string]float64{"k1": 1, "k2": 4, "k3": 6, "k4": 3, "k5": 2} {
		must(t, db, `INSERT INTO ledger (task_id, day, kind, ref, eur, created_at) VALUES ($1, '2026-12-10', 'model', 'big', $2, $3)`, task, eur, at(12, 10))
	}
	check := func(task, state string, when time.Time) {
		must(t, db, `INSERT INTO events (at, repository, task_id, kind, actor, via, detail) VALUES ($3, 'sf/code', $1, 'checks', 'factoryd', 'factoryd', jsonb_build_object('state', $2::text))`, task, state, when)
	}
	check("k1", "failure", at(12, 2))
	check("k1", "failure", at(12, 3))
	check("k1", "success", at(12, 4))
	check("k2", "failure", at(12, 5))
	check("k4", "failure", at(12, 12))
	check("k0", "failure", at(11, 20))
	return s
}

func got[T any](t *testing.T, name string, v T, err error, want T) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if !reflect.DeepEqual(v, want) {
		t.Errorf("%s = %+v, want %+v", name, v, want)
	}
}

// Window churn: x 12+8+2+6+4 = 32, y 6+20+4+1+4 = 35, z 6; README and c0 lie before the window, c6 has no lines.
func TestChurnIsAddedPlusDeletedPerFileInTheWindow(t *testing.T) {
	v, err := history(t).Churn(context.Background(), "sf/code", winFrom, winTo)
	got(t, "churn", v, err, []codehealth.Entry{{Name: "b/y.go", Value: 35}, {Name: "a/x.go", Value: 32}, {Name: "c/z.go", Value: 6}})
}

// Length today: x 100+8+0+0+6+0 = 114, y 4+20+0+1+2 = 27, z 0 (drops out). x 32*114 = 3648, y 35*27 = 945.
func TestHotspotsMultiplyChurnByTheLengthToday(t *testing.T) {
	v, err := history(t).Hotspots(context.Background(), "sf/code", winFrom, winTo)
	got(t, "hotspots", v, err, []codehealth.Entry{{Name: "a/x.go", Value: 3648}, {Name: "b/y.go", Value: 945}})
}

// old.go gets 100 lines on Dec 1, is renamed to mid.go on Dec 3 and then to new.go on Dec 5 without change, and
// new.go gets 10 on Dec 7. All four rows lie in the window and belong to new.go: churn 100+0+0+10 = 110, length
// 110, value 110*110 = 12100. The old names are no files of their own.
func TestHotspotsLengthFollowsRenames(t *testing.T) {
	s, _ := store(t)
	ctx := context.Background()
	if _, err := s.AddChanges(ctx, "sf/code", []codehealth.Change{
		{Commit: "r1", CommittedAt: at(12, 1), Path: "old.go", Added: 100},
		{Commit: "r2", CommittedAt: at(12, 3), Path: "mid.go", PreviousPath: "old.go"},
		{Commit: "r3", CommittedAt: at(12, 5), Path: "new.go", PreviousPath: "mid.go"},
		{Commit: "r4", CommittedAt: at(12, 7), Path: "new.go", Added: 10},
	}); err != nil {
		t.Fatal(err)
	}
	v, err := s.Hotspots(ctx, "sf/code", winFrom, winTo)
	got(t, "hotspots", v, err, []codehealth.Entry{{Name: "new.go", Value: 12100}})
}

// A name given away and used again (window Dec 1 to Dec 28):
//
//	g1 Nov 10  a.go 10/0                 (before the window)
//	g2 Nov 20  a.go renamed to b.go 0/0  (before the window)
//	g3 Dec 3   a.go 7/0                  a new a.go
//	g4 Dec 6   b.go 3/1
//	g5 Dec 9   a.go 2/2
//
// The rename follows a.go only into g1, older than it. b.go: length 10+0+2 = 12, churn 4 (g4). a.go: length
// 7+0 = 7, churn 7+4 = 11. Hotspots a.go 11*7 = 77, b.go 4*12 = 48.
//
// Then g6 Dec 12 renames the new a.go to c.go 0/0. g1 still goes to b.go, the earliest rename of a.go after
// it, and g3, g5 go to c.go: c.go length 7, churn 11, hotspot 77; b.go stays 12, 4 and 48; a.go is no file.
func TestANameGivenAwayAndUsedAgainIsANewFileFromItsNewestCreation(t *testing.T) {
	s, _ := store(t)
	ctx := context.Background()
	add := func(rows ...codehealth.Change) {
		t.Helper()
		if _, err := s.AddChanges(ctx, "sf/code", rows); err != nil {
			t.Fatal(err)
		}
	}
	length := func(path string, want int) {
		t.Helper()
		n, err := s.Length(ctx, "sf/code", path)
		got(t, "length of "+path, n, err, want)
	}
	add(codehealth.Change{Commit: "g1", CommittedAt: at(11, 10), Path: "a.go", Added: 10},
		codehealth.Change{Commit: "g2", CommittedAt: at(11, 20), Path: "b.go", PreviousPath: "a.go"},
		codehealth.Change{Commit: "g3", CommittedAt: at(12, 3), Path: "a.go", Added: 7},
		codehealth.Change{Commit: "g4", CommittedAt: at(12, 6), Path: "b.go", Added: 3, Deleted: 1},
		codehealth.Change{Commit: "g5", CommittedAt: at(12, 9), Path: "a.go", Added: 2, Deleted: 2})
	length("a.go", 7)
	length("b.go", 12)
	v, err := s.Churn(ctx, "sf/code", winFrom, winTo)
	got(t, "churn", v, err, []codehealth.Entry{{Name: "a.go", Value: 11}, {Name: "b.go", Value: 4}})
	v, err = s.Hotspots(ctx, "sf/code", winFrom, winTo)
	got(t, "hotspots", v, err, []codehealth.Entry{{Name: "a.go", Value: 77}, {Name: "b.go", Value: 48}})

	add(codehealth.Change{Commit: "g6", CommittedAt: at(12, 12), Path: "c.go", PreviousPath: "a.go"})
	length("a.go", 0)
	length("b.go", 12)
	length("c.go", 7)
	v, err = s.Churn(ctx, "sf/code", winFrom, winTo)
	got(t, "churn after g6", v, err, []codehealth.Entry{{Name: "c.go", Value: 11}, {Name: "b.go", Value: 4}})
	v, err = s.Hotspots(ctx, "sf/code", winFrom, winTo)
	got(t, "hotspots after g6", v, err, []codehealth.Entry{{Name: "c.go", Value: 77}, {Name: "b.go", Value: 48}})
}

// A rename inside the window (Dec 1 to Dec 28):
//
//	h1 Nov 25  x/a.go 100/0                         (before the window)
//	h2 Dec 2   x/a.go 20/20, y/c.go 1/0
//	h3 Dec 4   x/a.go renamed to x/b.go 0/0, y/c.go 1/0
//	h4 Dec 8   x/b.go 5/1, y/c.go 1/0
//	h5 Dec 10  x/b.go 1/0, y/c.go 1/0
//	h6 Dec 12  x/b.go 1/0, y/c.go 1/0
//
// Every row of x/a.go is older than the rename and belongs to x/b.go. Churn x/b.go 40+0+6+1+1 = 48, y/c.go 5.
// Length x/b.go 100+0+0+4+1+1 = 106, y/c.go 5. Hotspots x/b.go 48*106 = 5088, y/c.go 5*5 = 25. x/b.go and
// y/c.go share h2 to h6, 5 commits of the 5 each has: share 1. The tool counts 5 changes in 5 commits for
// x/b.go and has no file x/a.go.
func TestARenameInTheWindowCarriesTheChurnToTheNewName(t *testing.T) {
	s, _ := store(t)
	ctx := context.Background()
	if _, err := s.AddChanges(ctx, "sf/code", []codehealth.Change{
		{Commit: "h1", CommittedAt: at(11, 25), Path: "x/a.go", Added: 100},
		{Commit: "h2", CommittedAt: at(12, 2), Path: "x/a.go", Added: 20, Deleted: 20}, {Commit: "h2", CommittedAt: at(12, 2), Path: "y/c.go", Added: 1},
		{Commit: "h3", CommittedAt: at(12, 4), Path: "x/b.go", PreviousPath: "x/a.go"}, {Commit: "h3", CommittedAt: at(12, 4), Path: "y/c.go", Added: 1},
		{Commit: "h4", CommittedAt: at(12, 8), Path: "x/b.go", Added: 5, Deleted: 1}, {Commit: "h4", CommittedAt: at(12, 8), Path: "y/c.go", Added: 1},
		{Commit: "h5", CommittedAt: at(12, 10), Path: "x/b.go", Added: 1}, {Commit: "h5", CommittedAt: at(12, 10), Path: "y/c.go", Added: 1},
		{Commit: "h6", CommittedAt: at(12, 12), Path: "x/b.go", Added: 1}, {Commit: "h6", CommittedAt: at(12, 12), Path: "y/c.go", Added: 1},
	}); err != nil {
		t.Fatal(err)
	}
	v, err := s.Churn(ctx, "sf/code", winFrom, winTo)
	got(t, "churn", v, err, []codehealth.Entry{{Name: "x/b.go", Value: 48}, {Name: "y/c.go", Value: 5}})
	v, err = s.Hotspots(ctx, "sf/code", winFrom, winTo)
	got(t, "hotspots", v, err, []codehealth.Entry{{Name: "x/b.go", Value: 5088}, {Name: "y/c.go", Value: 25}})
	p, err := s.Together(ctx, "sf/code", winFrom, winTo)
	got(t, "together", p, err, []codehealth.Pair{{A: "x/b.go", B: "y/c.go", Shared: 5, Share: 1}})
	text, err := s.Stats(ctx, "sf/code", "x/b.go", false, winTo)
	if first, _, _ := strings.Cut(text, "\n"); err != nil || first != "x/b.go: 5 changes in 5 commits in 28 days, length 106 lines" {
		t.Errorf("stats of x/b.go: %q, %v", first, err)
	}
	if _, err := s.Stats(ctx, "sf/code", "x/a.go", false, winTo); !errors.As(err, new(codehealth.Refusal)) {
		t.Errorf("stats of x/a.go: %v, want a refusal", err)
	}
}

// x and y share c1 to c5 (5 commits; c6 has 51 files and is left out), x has 5 commits and y 5: share 1.
// x and z, y and z share c2 only.
func TestTogetherPairsFilesOfDifferentDirectoriesWithFiveSharedCommits(t *testing.T) {
	v, err := history(t).Together(context.Background(), "sf/code", winFrom, winTo)
	got(t, "together", v, err, []codehealth.Pair{{A: "a/x.go", B: "b/y.go", Shared: 5, Share: 1}})
}

// Alerts fixed in the window: fp1 by k2 (b), fp2 by k3 (b); fp0 was fixed by k0 on Nov 20. Reverts in the window:
// k0 (a), k4 (a), k5 (a). a 3, b 2.
func TestAlertsRevertsCountInTheDirectoryOfTheCard(t *testing.T) {
	v, err := history(t).AlertsReverts(context.Background(), "sf/code", winFrom, winTo)
	got(t, "alerts and reverts", v, err, []codehealth.Entry{{Name: "a", Value: 3}, {Name: "b", Value: 2}})
	tot, err := history(t).Totals(context.Background(), "sf/code", winFrom, winTo)
	if err != nil || tot.Cards != 5 || tot.Defects != 5 {
		t.Errorf("totals %+v, %v: want 5 cards and 5 defects", tot, err)
	}
}

// Directory a holds k1, k4, k5 at 1, 3, 2: median 2. Directory b holds two cards and stays out.
// Project: 1, 2, 3, 4, 6 has median 3.
func TestCostIsTheMedianOfTheCardsPerDirectoryWithThreeCards(t *testing.T) {
	s := history(t)
	v, err := s.CostByDir(context.Background(), "sf/code", winFrom, winTo)
	got(t, "cost", v, err, []codehealth.Entry{{Name: "a", Value: 2, Cards: 3}})
	tot, err := s.Totals(context.Background(), "sf/code", winFrom, winTo)
	if err != nil || !tot.HasCost || tot.MedianCost != 3 {
		t.Errorf("totals %+v, %v: want median 3", tot, err)
	}
}

// Failures of cards merged in the window: k1 2 and k4 1 in a, k2 1 in b; k0's failure is outside. Total 4.
func TestFailedChecksCountInTheDirectoryOfTheCard(t *testing.T) {
	s := history(t)
	v, err := s.FailedChecksByDir(context.Background(), "sf/code", winFrom, winTo)
	got(t, "failed checks", v, err, []codehealth.Entry{{Name: "a", Value: 3}, {Name: "b", Value: 1}})
	tot, err := s.Totals(context.Background(), "sf/code", winFrom, winTo)
	if err != nil || tot.Failed != 4 {
		t.Errorf("totals %+v, %v: want 4 failed", tot, err)
	}
}

// Dec 1 to Dec 8: c1 (10-2)+(5-1) = 12 and c2 0+20+0 = 20, so 32. The whole window adds c3 0, c4 7, c5 2: 41.
func TestGrowthSumsAddedLessDeleted(t *testing.T) {
	s := history(t)
	v, err := s.Growth(context.Background(), "sf/code", winFrom, at(12, 8))
	got(t, "growth to Dec 8", v, err, 32.0)
	v, err = s.Growth(context.Background(), "sf/code", winFrom, winTo)
	got(t, "growth", v, err, 41.0)
}

func TestAProjectWithoutChangesAnswersNothing(t *testing.T) {
	s, _ := store(t)
	ctx := context.Background()
	if has, err := s.HasChanges(ctx, "sf/code"); err != nil || has {
		t.Fatalf("has %v, %v", has, err)
	}
	for name, f := range map[string]func() (any, error){
		"churn":   func() (any, error) { return s.Churn(ctx, "sf/code", winFrom, winTo) },
		"hot":     func() (any, error) { return s.Hotspots(ctx, "sf/code", winFrom, winTo) },
		"coupled": func() (any, error) { return s.Together(ctx, "sf/code", winFrom, winTo) },
		"alerts":  func() (any, error) { return s.AlertsReverts(ctx, "sf/code", winFrom, winTo) },
		"cost":    func() (any, error) { return s.CostByDir(ctx, "sf/code", winFrom, winTo) },
		"failed":  func() (any, error) { return s.FailedChecksByDir(ctx, "sf/code", winFrom, winTo) },
	} {
		if v, err := f(); err != nil || !reflect.ValueOf(v).IsNil() {
			t.Errorf("%s = %v, %v", name, v, err)
		}
	}
	if g, err := s.Growth(ctx, "sf/code", winFrom, winTo); err != nil || g != 0 {
		t.Errorf("growth %v, %v", g, err)
	}
	if tot, err := s.Totals(ctx, "sf/code", winFrom, winTo); err != nil || tot != (codehealth.Totals{}) {
		t.Errorf("totals %+v, %v", tot, err)
	}
}

// The newest measurement (c6, Dec 22) gives b/y.go complexity 200, a/x.go none, c/z.go 50 (no length left, so
// it drops out) and the directory a 9999 (no file); an older one (c1, Dec 3) gave a/x.go 1000, which is not
// read. y: churn 35 * 200 = 7000; x has no row and keeps churn 32 * length 114 = 3648. The order flips.
func TestHotspotsUseTheComplexityOfTheNewestMeasurementWhereAFileHasOne(t *testing.T) {
	s := history(t)
	ctx := context.Background()
	for _, m := range []struct {
		commit string
		when   time.Time
		rows   []codehealth.Number
	}{
		{"c1", at(12, 3), []codehealth.Number{{Metric: codehealth.ComplexityMetric, Path: "a/x.go", Value: 1000}}},
		{"c6", at(12, 22), []codehealth.Number{
			{Metric: codehealth.ComplexityMetric, Path: "b/y.go", Value: 200}, {Metric: codehealth.ComplexityMetric, Path: "c/z.go", Value: 50},
			{Metric: codehealth.ComplexityMetric, Path: "a", Value: 9999}, {Metric: "other", Path: "a/x.go", Value: 5000}}},
	} {
		if err := s.AddNumbers(ctx, "sf/code", m.commit, m.when, m.rows); err != nil {
			t.Fatal(err)
		}
	}
	v, err := s.Hotspots(ctx, "sf/code", winFrom, winTo)
	got(t, "hotspots", v, err, []codehealth.Entry{{Name: "b/y.go", Value: 7000}, {Name: "a/x.go", Value: 3648}})
}

// m1 (Dec 1) measured complexity 10 and coverage 0.5, m2 (Dec 15, 10:00) 14 and 0.6, and the newest m3
// (Dec 22) 12 and 0.7 and the file a.go's complexity 3, which is no project row. The ends: Dec 1 00:00 is before
// every measurement (none), Dec 8 holds m1, Dec 15 10:00 holds m2 (at or before), Dec 22 00:00 still m2,
// Dec 29 and the two after hold m3. Another repository's numbers count for nothing.
func TestNumbersAreTheRootRowsOfTheNewestMeasurementWithTheirLastValueAtEachEnd(t *testing.T) {
	s, _ := store(t)
	ctx := context.Background()
	put := func(repo, commit string, when time.Time, rows ...codehealth.Number) {
		t.Helper()
		if err := s.AddNumbers(ctx, repo, commit, when, rows); err != nil {
			t.Fatal(err)
		}
	}
	put("sf/code", "m1", at(12, 1), codehealth.Number{Metric: "complexity", Path: ".", Value: 10, Better: "lower"}, codehealth.Number{Metric: "coverage", Path: ".", Value: 0.5, Unit: "share", Better: "higher"})
	put("sf/code", "m2", at(12, 15), codehealth.Number{Metric: "complexity", Path: ".", Value: 14, Better: "lower"}, codehealth.Number{Metric: "coverage", Path: ".", Value: 0.6, Unit: "share", Better: "higher"})
	put("sf/code", "m3", at(12, 22), codehealth.Number{Metric: "complexity", Path: ".", Value: 12, Better: "lower"}, codehealth.Number{Metric: "coverage", Path: ".", Value: 0.7, Unit: "share", Better: "higher"},
		codehealth.Number{Metric: "complexity", Path: "a.go", Value: 3})
	put("sf/other", "o1", at(12, 30), codehealth.Number{Metric: "size", Path: ".", Value: 1})
	f := func(v float64) *float64 { return &v }
	ends := [7]time.Time{time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC), at(12, 15),
		time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC), time.Date(2027, 1, 5, 0, 0, 0, 0, time.UTC), time.Date(2027, 1, 12, 0, 0, 0, 0, time.UTC)}
	v, err := s.Numbers(ctx, "sf/code", ends)
	got(t, "numbers", v, err, []codehealth.Series{
		{Metric: "complexity", Value: 12, Better: "lower", Weeks: [7]*float64{nil, f(10), f(14), f(14), f(12), f(12), f(12)}},
		{Metric: "coverage", Value: 0.7, Unit: "share", Better: "higher", Weeks: [7]*float64{nil, f(0.5), f(0.6), f(0.6), f(0.7), f(0.7), f(0.7)}},
	})
	none, err := s.Numbers(ctx, "sf/none", ends)
	if err != nil || len(none) != 0 {
		t.Errorf("a repository without measurements: %+v, %v", none, err)
	}
}
