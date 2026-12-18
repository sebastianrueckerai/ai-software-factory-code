package metrics_test

import (
	"context"
	"testing"
	"time"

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
// Growth per week: weeks 5, 10, 6, so 6 against 10. Refusals in the window: structure/a by k1 and k2, structure/b by k2 (kp's, Sep 20, is before it). Cost by directory needs three cards, so none.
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
	for _, r := range []struct {
		task  string
		at    time.Time
		rules []string
	}{{"k1", utc(10, 2, 8, 0), []string{"structure/a"}}, {"k2", utc(10, 8, 8, 0), []string{"structure/a", "structure/b"}}, {"kp", utc(9, 20, 8, 0), []string{"structure/b"}}} {
		var rs []codehealth.StructureRefusal
		for _, rule := range r.rules {
			rs = append(rs, codehealth.StructureRefusal{Rule: rule, Text: rule + ": x"})
		}
		if err := codehealth.NewStore(s.DB()).AddRefusals(context.Background(), r.task, "sf/code", "session", "", r.at, rs); err != nil {
			t.Fatal(err)
		}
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
		Refusals:      []codehealth.RuleCount{{Rule: "structure/a", Cards: 2, Refusals: 2}, {Rule: "structure/b", Cards: 1, Refusals: 1}},
		FailedPerCard: metrics.Figure{Value: 0.5, Prev: 0, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 0, 0, 0, 1}},
		Growth:        metrics.Figure{Value: 6, Prev: 10, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 5, 0, 10, 6}},
	})
	if empty := reportOf(t, s, "sf/other").Code; empty.Has || empty.Churn != nil || empty.Growth.Has {
		t.Errorf("a project without changes has code numbers: %+v", empty)
	}
}

// The window is Sep 28 to Oct 11, so the week ends are Aug 31, Sep 7, 14, 21, 28, Oct 5 and Oct 12, and the move
// is against the Sep 14 end. m1 (Sep 10) measured complexity 10 and coverage 0.5, m2 (Oct 3, the newest) 14
// and 0.6, and a.go's complexity 3, which is no project row. Weeks of complexity: none, none, 10, 10, 10, 14, 14.
func TestProjectMetricsCarriesTheMeasuredNumbers(t *testing.T) {
	s := factorydtest.Store(t, "metrics-numbers")
	ctx := context.Background()
	h := codehealth.NewStore(s.DB())
	if _, err := h.AddChanges(ctx, "sf/code", []codehealth.Change{{Commit: "c1", CommittedAt: utc(9, 10, 9, 0), Path: "a.go", Added: 1}}); err != nil {
		t.Fatal(err)
	}
	if got := reportOf(t, s, "sf/code").Code.Numbers; got != nil {
		t.Errorf("a project without measurements has numbers: %+v", got)
	}
	n := func(metric, path string, v float64, unit string) codehealth.Number {
		return codehealth.Number{Metric: metric, Path: path, Value: v, Unit: unit, Better: "lower"}
	}
	for _, m := range []struct {
		commit string
		at     time.Time
		rows   []codehealth.Number
	}{
		{"c1", utc(9, 10, 10, 0), []codehealth.Number{n("complexity", ".", 10, ""), n("coverage", ".", 0.5, "share")}},
		{"c2", utc(10, 3, 10, 0), []codehealth.Number{n("complexity", ".", 14, ""), n("coverage", ".", 0.6, "share"), n("complexity", "a.go", 3, "")}},
	} {
		if err := h.AddNumbers(ctx, "sf/code", m.commit, m.at, m.rows); err != nil {
			t.Fatal(err)
		}
	}
	f := func(v float64) *float64 { return &v }
	same(t, "numbers", reportOf(t, s, "sf/code").Code.Numbers, []codehealth.Series{
		{Metric: "complexity", Value: 14, Better: "lower", Prev: f(10), Weeks: [7]*float64{nil, nil, f(10), f(10), f(10), f(14), f(14)}},
		{Metric: "coverage", Value: 0.6, Unit: "share", Better: "lower", Prev: f(0.5), Weeks: [7]*float64{nil, nil, f(0.5), f(0.5), f(0.5), f(0.6), f(0.6)}},
	})
}
