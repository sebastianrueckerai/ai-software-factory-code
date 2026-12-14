package metrics_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// Cuts are the CutFact rows, once each; a group closes when its plan closes, read at each span's own end.
func TestCutsCountOnceAndAGroupCountsClosedOnlyAtTheSpansEnd(t *testing.T) {
	s := pgStore(t, dReset)
	const repo = "sf/dc8"
	dPlan(t, s, "t-cut-a", repo, 301)
	dPlanChild(t, s, "t-cut-a1", "t-cut-a", repo, 311)
	dPlanChild(t, s, "t-cut-a2", "t-cut-a", repo, 312)
	dPlan(t, s, "t-cut-b", repo, 302)
	dPlanChild(t, s, "t-cut-b1", "t-cut-b", repo, 321)
	cut := factoryd.CutFact{Plan: "t-cut-a", Card: "t-cut-a1", Issue: 311, Group: "t-cut-a", Revision: 2,
		Into: []int64{313, 314}, Session: 3, Spent: 4.5}
	if id := dRecord(t, s, cut.Event(repo, 311), dDay(2)); id == 0 {
		t.Fatal("the cut recorded no row")
	}
	if id := dRecord(t, s, cut.Event(repo, 311), dDay(2)); id != 0 {
		t.Fatalf("the retried cut recorded %d, want 0", id)
	}
	// the replan that applied it, a console ask and a legacy replan of origin cut: asks, never cuts
	dFiling(t, s, "t-cut-a", repo, 2, factoryd.ReplanCut, 0, "", map[string]any{"kept": 1, "dropped": 1, "added": 2}, dDay(2))
	dRecord(t, s, kernel.Event{Repository: repo, TaskID: "t-cut-a1", IssueNumber: 311, Kind: factoryd.EventCardReplanned,
		Actor: "someone", Via: factoryd.ViaFactoryd, Detail: map[string]any{"into": []int64{313, 314}}}, dDay(3))
	dRawReplan(t, s, "t-cut-a", repo, 301, map[string]any{"revision": 9, "origin": factoryd.ReplanCut}, dDay(3))
	// the second cut of the same group (Oct 6), the group closes Oct 8
	dRecord(t, s, factoryd.CutFact{Plan: "t-cut-a", Card: "t-cut-a2", Issue: 312, Group: "t-cut-a", Revision: 3,
		Into: []int64{315}, Session: 4, Spent: 1}.Event(repo, 312), dDay(8))
	dClosed(t, s, "t-cut-a", repo, dDay(10))
	// the previous window's cut (Sep 20), its group closed only Oct 13
	dRecord(t, s, factoryd.CutFact{Plan: "t-cut-b", Card: "t-cut-b1", Issue: 321, Group: "t-cut-b", Revision: 2,
		Into: []int64{322}, Session: 2, Spent: 1}.Event(repo, 321), dDay(-8))
	dClosed(t, s, "t-cut-b", repo, dEnd().AddDate(0, 0, 1))
	// another project's cut and closure
	dPlan(t, s, "t-cut-far", "sf/other8", 391)
	dPlanChild(t, s, "t-cut-far1", "t-cut-far", "sf/other8", 392)
	dRecord(t, s, factoryd.CutFact{Plan: "t-cut-far", Card: "t-cut-far1", Issue: 392, Group: "t-cut-far", Revision: 2,
		Into: []int64{393}, Session: 1, Spent: 1}.Event("sf/other8", 392), dDay(4))
	dClosed(t, s, "t-cut-far", "sf/other8", dDay(5))

	r := dMetrics(t, s, repo)
	d := r.DivideConquer
	// window cuts: a1 (Sep 30, bucket 5), a2 (Oct 6, bucket 6); previous: b1 (Sep 20, bucket 3)
	if want := (factoryd.Figure{Value: 2, Prev: 1, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 1, 0, 1, 1}}); d.Cuts != want {
		t.Fatalf("cuts = %+v, want %+v", d.Cuts, want)
	}
	// group a closed Oct 8: before the window's end, after bucket 5's end (Oct 5) -> bucket 6 only; group b closes after the end
	if want := (factoryd.Figure{Value: 1, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 0, 0, 0, 1}}); d.CutGroupsClosed != want {
		t.Fatalf("cut groups closed = %+v, want %+v", d.CutGroupsClosed, want)
	}
	o := dMetrics(t, s, "sf/other8").DivideConquer
	// the far cut Oct 2 and its group closed Oct 3: both in bucket 5, closed before bucket 5's end
	if want := (factoryd.Figure{Value: 1, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 0, 0, 1, 0}}); o.Cuts != want || o.CutGroupsClosed != want {
		t.Fatalf("sf/other8 cuts %+v groups %+v, want %+v", o.Cuts, o.CutGroupsClosed, want)
	}
	// a repository no cut covers reads a measured zero
	e := dMetrics(t, s, "sf/dc-none8").DivideConquer
	if e.Cuts != (factoryd.Figure{Has: true, PrevHas: true}) || e.CutGroupsClosed != (factoryd.Figure{Has: true, PrevHas: true}) {
		t.Fatalf("without cuts: %+v %+v, want measured zeros", e.Cuts, e.CutGroupsClosed)
	}
	// closures arriving later rewrite no older answer
	dClosed(t, s, "t-cut-a", repo, dEnd().AddDate(0, 0, 4))
	dClosed(t, s, "t-cut-b", repo, dEnd().AddDate(0, 0, 3))
	again := dMetrics(t, s, repo).DivideConquer
	if again.Cuts != d.Cuts || again.CutGroupsClosed != d.CutGroupsClosed {
		t.Fatalf("after later closures: %+v %+v, want %+v %+v", again.Cuts, again.CutGroupsClosed, d.Cuts, d.CutGroupsClosed)
	}
}
