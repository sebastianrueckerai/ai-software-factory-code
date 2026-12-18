package codehealth_test

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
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

// old.go gets 100 lines, is renamed to mid.go and then to new.go without change, and new.go gets 10: the length
// 110 follows the renames, churn of new.go is 10, and the old names are no files of their own.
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
	got(t, "hotspots", v, err, []codehealth.Entry{{Name: "new.go", Value: 1100}})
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
