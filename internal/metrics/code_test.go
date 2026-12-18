package metrics_test

import (
	"context"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
)

// The window is Sep 28 to Oct 11, the one before it Sep 14 to Sep 27; the weeks run from Aug 24, so
// Sep 20 is week 3, Oct 2 and Oct 3 week 5, Oct 8 week 6.
//
//	kp Sep 20, k1 Oct 2 (reverted Oct 3), k2 Oct 8: merged as cp, c1, c2
//	cp a/x.go +5/-0; c1 a/x.go +10/-0; c2 a/x.go +3/-1 and b/y.go +4/-0
//	ledger kp 1, k1 2, k2 4; one failed checks run of k2
//
// Churn: x 10+4 = 14, y 4. Length: x 5+10+2 = 17, y 4, so hotspots 14*17 = 238 and 4*4 = 16.
// Directories: k1 a, k2 a (tie 4 and 4). Defects per 100 cards: 1 revert over 2 cards = 50; prev 0 over 1 = 0;
// week 5 holds k1 and its revert, 1 over 1 = 100. Median cost: (2+4)/2 = 3, prev 1. Failed runs per card 1/2.
// Growth per week: weeks 5, 10, 6, so 6 against 10. Cost by directory needs three cards, so none.
func TestProjectMetricsCarriesTheCodeNumbers(t *testing.T) {
	s := factorydtest.Store(t, "metrics-code")
	put(t, s, card{id: "kp", repo: "sf/code", created: utc(9, 19, 8, 0), finished: utc(9, 20, 15, 0), mergeCommit: "cp"})
	put(t, s, card{id: "k1", repo: "sf/code", created: utc(9, 30, 8, 0), finished: utc(10, 2, 9, 0), mergeCommit: "c1"})
	put(t, s, card{id: "k2", repo: "sf/code", created: utc(10, 7, 8, 0), finished: utc(10, 8, 9, 0), mergeCommit: "c2"})
	exec(t, s, `UPDATE tasks SET reverted_at = $2 WHERE id = $1`, "k1", utc(10, 3, 10, 0))
	ledgerRow(t, s, "kp", "2026-09-20", "model", "big", 1)
	ledgerRow(t, s, "k1", "2026-10-02", "model", "big", 2)
	ledgerRow(t, s, "k2", "2026-10-08", "model", "big", 4)
	exec(t, s, `INSERT INTO events (at, repository, task_id, kind, actor, via, detail) VALUES ($1, 'sf/code', 'k2', 'checks', 'factoryd', 'factoryd', '{"state":"failure"}')`, utc(10, 8, 8, 0))
	_, err := codehealth.NewStore(s.DB()).AddChanges(context.Background(), "sf/code", []codehealth.Change{
		{Commit: "cp", CommittedAt: utc(9, 20, 15, 0), Path: "a/x.go", Added: 5},
		{Commit: "c1", CommittedAt: utc(10, 2, 9, 0), Path: "a/x.go", Added: 10},
		{Commit: "c2", CommittedAt: utc(10, 8, 9, 0), Path: "a/x.go", Added: 3, Deleted: 1},
		{Commit: "c2", CommittedAt: utc(10, 8, 9, 0), Path: "b/y.go", Added: 4},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := reportOf(t, s, "sf/code").Code
	same(t, "code", got, metrics.Code{
		Has:           true,
		Churn:         []codehealth.Entry{{Name: "a/x.go", Value: 14}, {Name: "b/y.go", Value: 4}},
		Hotspots:      []codehealth.Entry{{Name: "a/x.go", Value: 238}, {Name: "b/y.go", Value: 16}},
		AlertsReverts: []codehealth.Entry{{Name: "a", Value: 1}},
		DefectsPer100: metrics.Figure{Value: 50, Prev: 0, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 0, 0, 100, 0}},
		CostMedian:    metrics.Figure{Value: 3, Prev: 1, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 1, 0, 2, 4}},
		FailedByDir:   []codehealth.Entry{{Name: "a", Value: 1}},
		FailedPerCard: metrics.Figure{Value: 0.5, Prev: 0, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 0, 0, 0, 1}},
		Growth:        metrics.Figure{Value: 6, Prev: 10, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 5, 0, 10, 6}},
	})
	if empty := reportOf(t, s, "sf/other").Code; empty.Has || empty.Churn != nil || empty.Growth.Has {
		t.Errorf("a project without changes has code numbers: %+v", empty)
	}
}
