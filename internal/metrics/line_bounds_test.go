package metrics_test

import (
	"context"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A card counts once however many heads crossed; the bound is the reading's own, never today's policy.
func TestACardAboveItsBoundCountsOnceAndPolicyChangesNothing(t *testing.T) {
	s := pgStore(t, dReset)
	from, to := dWindow()
	dCard(t, s, "t-escape", "sf/dc1", "", 51)
	if id := dBound(t, s, "t-escape", "sf/dc1", "h1", factoryd.GateMerge, 300, 281, 20, dDay(1)); id == 0 {
		t.Fatal("the first reading recorded no row")
	}
	if id := dBound(t, s, "t-escape", "sf/dc1", "h1", factoryd.GateMerge, 300, 281, 20, dDay(1)); id != 0 {
		t.Fatalf("the retried head recorded %d, want 0: one head, one row", id)
	}
	dBound(t, s, "t-escape", "sf/dc1", "h2", factoryd.GateMerge, 300, 150, 150, dDay(2)) // 300 lines at bound 300: not over
	dBound(t, s, "t-escape", "sf/dc1", "h3", factoryd.GateMerge, 300, 400, 50, to.AddDate(0, 0, -1))
	dBound(t, s, "t-escape", "sf/dc1", "h0", factoryd.GateMerge, 300, 400, 50, dDay(-1)) // previous window
	dBound(t, s, "t-escape", "sf/dc1", "h4", factoryd.GateMerge, 300, 400, 50, dEnd())   // exactly the exclusive end
	dCard(t, s, "t-within", "sf/dc1", "", 52)
	dBound(t, s, "t-within", "sf/dc1", "w1", factoryd.GateMerge, 300, 100, 100, dDay(3))
	dCard(t, s, "t-review", "sf/dc1", "", 53)
	dBound(t, s, "t-review", "sf/dc1", "r1", factoryd.GateReview, 300, 400, 50, dDay(4)) // another gate
	dCard(t, s, "t-afar", "sf/other1", "", 54)
	dBound(t, s, "t-afar", "sf/other1", "o1", factoryd.GateMerge, 300, 400, 50, dDay(5)) // another repository

	r := dMetrics(t, s, "sf/dc1")
	// window: t-escape crossed (h1 Sep 29, h3 Oct 10): one card. Previous window: h0 on Sep 27.
	// Buckets: h0 -> 4 (Sep 21..27), h1 -> 5, h3 -> 6.
	want := factoryd.Figure{Value: 1, Prev: 1, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 0, 1, 1, 1}}
	if got := r.DivideConquer.GateAboveBound; got != want {
		t.Fatalf("gate above bound = %+v, want %+v", got, want)
	}
	// readings in the window at the merge gate: h1, h2, h3 (t-escape), w1 (t-within) = 4, all complete
	if got, want := r.DivideConquer.GateBoundCoverage, (factoryd.GateBoundCoverage{Readings: 4, Measured: 4}); got != want {
		t.Fatalf("gate bound coverage = %+v, want %+v", got, want)
	}
	if _, _, err := policy.Record(context.Background(), s.DB(), "dc-line-bounds", policy.Tree{Document: policy.Document{Risk: policy.Risk{LargeLines: 50}}}); err != nil {
		t.Fatal(err)
	}
	again, err := s.ProjectMetrics(context.Background(), "sf/dc1", from, to)
	if err != nil {
		t.Fatal(err)
	}
	if again.DivideConquer.GateAboveBound != want {
		t.Fatalf("gate above bound after a policy change = %+v, want %+v", again.DivideConquer.GateAboveBound, want)
	}
	if got, want := again.DivideConquer.GateBoundCoverage, (factoryd.GateBoundCoverage{Readings: 4, Measured: 4}); got != want {
		t.Fatalf("gate bound coverage after a policy change = %+v, want %+v", got, want)
	}
}

func TestARepositoryNoReadingCoversReadsUnknownNotZero(t *testing.T) {
	s := pgStore(t, dReset)
	r := dMetrics(t, s, "sf/dc-none1")
	if r.DivideConquer.GateAboveBound != (factoryd.Figure{}) {
		t.Fatalf("gate above bound without evidence = %+v, want unknown", r.DivideConquer.GateAboveBound)
	}
	if r.DivideConquer.GateBoundCoverage != (factoryd.GateBoundCoverage{}) {
		t.Fatalf("gate bound coverage without evidence = %+v, want none", r.DivideConquer.GateBoundCoverage)
	}
	if !r.DivideConquer.CoveredFrom.IsZero() {
		t.Fatalf("covered from = %v, want zero", r.DivideConquer.CoveredFrom)
	}
}

// A reading measures its card only when complete; each hole is named in the coverage.
func TestAnIncompleteReadingMeasuresNothingAndNamesItsHole(t *testing.T) {
	s := pgStore(t, dReset)
	if _, _, err := policy.Record(context.Background(), s.DB(), "dc-line-evidence", policy.Tree{Document: policy.Document{Risk: policy.Risk{LargeLines: 50}}}); err != nil {
		t.Fatal(err)
	}
	dCard(t, s, "t-nobound", "sf/dc6", "", 91)
	dRawGate(t, s, "t-nobound", "sf/dc6", "h1", true,
		map[string]any{"gate": factoryd.GateMerge, "head": "h1", "decision": "auto", "insertions": 400, "deletions": 20}, dDay(1))
	dCard(t, s, "t-nolines", "sf/dc6", "", 92)
	dRawGate(t, s, "t-nolines", "sf/dc6", "h1", true,
		map[string]any{"gate": factoryd.GateMerge, "head": "h1", "decision": "auto", "bound": 300}, dDay(2))
	dCard(t, s, "t-legacy", "sf/dc6", "", 95)
	dRawGate(t, s, "t-legacy", "sf/dc6", "h1", false,
		map[string]any{"gate": factoryd.GateMerge, "head": "h1", "decision": "auto", "bound": 300, "insertions": 400, "deletions": 20}, dDay(5))
	dCard(t, s, "t-zero", "sf/dc6", "", 96)
	dBound(t, s, "t-zero", "sf/dc6", "z1", factoryd.GateMerge, 300, 150, 150, dDay(6))
	dCard(t, s, "u-nobound", "sf/dc-unknown6", "", 97)
	dRawGate(t, s, "u-nobound", "sf/dc-unknown6", "h1", true,
		map[string]any{"gate": factoryd.GateMerge, "head": "h1", "decision": "auto", "insertions": 400, "deletions": 20}, dDay(1))

	r := dMetrics(t, s, "sf/dc6")
	// the one complete reading is 300 lines at bound 300: a measured zero; the three holes escape nothing
	if got := r.DivideConquer.GateAboveBound; got != (factoryd.Figure{Has: true}) {
		t.Fatalf("gate above bound = %+v, want a measured zero", got)
	}
	if got, want := r.DivideConquer.GateBoundCoverage, (factoryd.GateBoundCoverage{Readings: 4, Measured: 1, MissingBound: 1, MissingLines: 1, Identityless: 1}); got != want {
		t.Fatalf("gate bound coverage = %+v, want %+v", got, want)
	}
	u := dMetrics(t, s, "sf/dc-unknown6")
	if u.DivideConquer.GateAboveBound != (factoryd.Figure{}) {
		t.Fatalf("gate above bound on holes alone = %+v, want unknown", u.DivideConquer.GateAboveBound)
	}
	if got, want := u.DivideConquer.GateBoundCoverage, (factoryd.GateBoundCoverage{Readings: 1, MissingBound: 1}); got != want {
		t.Fatalf("gate bound coverage on holes alone = %+v, want %+v", got, want)
	}
}
