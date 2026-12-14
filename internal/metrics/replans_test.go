package metrics_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
)

var wantReplansByOrigin = []metrics.NamedCount{{Name: "cut", Count: 3}, {Name: "person", Count: 3}, {Name: "round", Count: 1}, {Name: "unknown", Count: 1}}

var wantReplanSpans = []metrics.NamedFigure{
	dNamed("cut", 3, 0, [7]float64{0, 0, 0, 0, 0, 1, 2}),
	dNamed("person", 3, 0, [7]float64{0, 0, 0, 0, 0, 1, 2}),
	dNamed("round", 1, 1, [7]float64{0, 0, 0, 1, 0, 0, 1}),
	dNamed("unknown", 1, 0, [7]float64{0, 0, 0, 0, 0, 0, 1}),
}

// One replan per plan revision, at its original row, named by the canonical revision-level row the span saw.
func TestReplansCountOncePerRevisionByTheOriginTheSpanSaw(t *testing.T) {
	s := pgStore(t, dReset)
	seedPlans(t, s)
	d := dMetrics(t, s, "sf/dc9").DivideConquer
	// person: plan-1 (legacy row day 2, named by its canonical row), plan-5 (legacy day 8; its card row suppresses nothing),
	// plan-9 (legacy day 11; the canonical row exactly at the window's end suppresses nothing).
	// cut: plan-3 revision 3 (three rows, one replan, day 5), plan-6 (day 8), plan-10 (day 7; another repository's row neither wins nor suppresses).
	// round: plan-4 revision 2 (day 8) and, in the previous window, plan-3 revision 2 (day -12). unknown: plan-4's legacy revision 3 (day 7).
	if !slices.Equal(d.ReplansByOrigin, wantReplansByOrigin) {
		t.Fatalf("replans by origin = %+v, want %+v", d.ReplansByOrigin, wantReplansByOrigin)
	}
	if !slices.Equal(d.ReplansByOriginSpans, wantReplanSpans) {
		t.Fatalf("replans by origin spans = %+v, want %+v", d.ReplansByOriginSpans, wantReplanSpans)
	}
}
