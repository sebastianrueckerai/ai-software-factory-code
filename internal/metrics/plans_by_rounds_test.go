package metrics_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
)

var wantPlansByRounds = []metrics.NamedCount{{Name: "1", Count: 1}, {Name: "2", Count: 4}, {Name: "unknown", Count: 1}}

// bucket 3 holds days -14..-8, bucket 6 days 7..13.
var wantPlanSpans = []metrics.NamedFigure{
	dNamed("1", 1, 0, [7]float64{0, 0, 0, 0, 0, 0, 1}),
	dNamed("2", 4, 1, [7]float64{0, 0, 0, 1, 0, 0, 4}),
	dNamed("3", 0, 1, [7]float64{0, 0, 0, 1, 0, 0, 0}),
	dNamed("unknown", 1, 0, [7]float64{0, 0, 0, 0, 0, 0, 1}),
}

// A plan closes once, at its first plan_closed; its rounds are the maximum explicit round as of that closure.
func TestPlansCountByTheRoundsTheyRanToTheirFirstClosure(t *testing.T) {
	s := pgStore(t, dReset)
	seedPlans(t, s)
	d := dMetrics(t, s, "sf/dc9").DivideConquer
	// closed in the window: plan-2 one round; plan-1, 5, 6, 10 two; plan-7 none named. plan-3 closed before it
	// (its second close on day 8 adds nothing), plan-4 and plan-9 never closed, the other repository's row of
	// plan-10 and plan-2's round-5 revision after its closure move no round.
	if !slices.Equal(d.PlansByRounds, wantPlansByRounds) {
		t.Fatalf("plans by rounds = %+v, want %+v", d.PlansByRounds, wantPlansByRounds)
	}
	if !slices.Equal(d.PlansByRoundsSpans, wantPlanSpans) {
		t.Fatalf("plans by rounds spans = %+v, want %+v", d.PlansByRoundsSpans, wantPlanSpans)
	}
}
