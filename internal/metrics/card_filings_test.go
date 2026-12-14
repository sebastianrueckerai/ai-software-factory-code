package metrics_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
)

var wantCardsByRound = []metrics.NamedFigure{
	dNamed("1", 4, 4, [7]float64{0, 0, 0, 4, 0, 4, 0}),
	dNamed("2", 3, 1, [7]float64{0, 0, 0, 1, 0, 2, 1}),
	dNamed("3", 0, 1, [7]float64{0, 0, 0, 1, 0, 0, 0}),
	dNamed("4", 0, 0, [7]float64{0, 0, 1, 0, 0, 0, 0}),
	dNamed("unknown", 2, 0, [7]float64{0, 0, 0, 0, 0, 0, 2}),
}

// A card key's original filing counts once, at its own instant and round; a roundless filing is the unknown bucket.
func TestCardFilingsCountOnceByTheirOriginalRound(t *testing.T) {
	s := pgStore(t, dReset)
	seedPlans(t, s)
	d := dMetrics(t, s, "sf/dc9").DivideConquer
	// window first-round: a1, a2, b1, b2 (b1's day-9 refile adds nothing); previous: e1, e2, e6 (its day-6
	// round-2 refile adds nothing), f1. Later rounds: window e4, e5, f2; previous e3, j1; j2 (round 4, day -18)
	// sits in bucket 2 of the spark alone.
	if want := dFigure(4, 4, [7]float64{0, 0, 0, 4, 0, 4, 0}); d.CardsFirstRound != want {
		t.Fatalf("cards first round = %+v, want %+v", d.CardsFirstRound, want)
	}
	if want := dFigure(3, 2, [7]float64{0, 0, 1, 2, 0, 2, 1}); d.CardsLaterRounds != want {
		t.Fatalf("cards later rounds = %+v, want %+v", d.CardsLaterRounds, want)
	}
	if !slices.Equal(d.CardsByRound, wantCardsByRound) {
		t.Fatalf("cards by round = %+v, want %+v", d.CardsByRound, wantCardsByRound)
	}
}
