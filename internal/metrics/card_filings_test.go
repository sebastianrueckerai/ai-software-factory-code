package metrics_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

var wantCardsByRound = []factoryd.NamedFigure{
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

func TestTheFilingsOfAnEarlierWindowCarryItsOwnFirstAndLaterRounds(t *testing.T) {
	s := pgStore(t, dReset)
	seedPlans(t, s)
	from, to := dWindow()
	rp, err := s.ProjectMetrics(context.Background(), "sf/dc9", from.AddDate(0, 0, -14), to.AddDate(0, 0, -14))
	if err != nil {
		t.Fatal(err)
	}
	if rp.DivideConquer.CardsFirstRound.Value != 4 || rp.DivideConquer.CardsLaterRounds.Value != 2 {
		t.Fatalf("previous filings = %v / %v, want 4 first and 2 later",
			rp.DivideConquer.CardsFirstRound.Value, rp.DivideConquer.CardsLaterRounds.Value)
	}
	rw, err := s.ProjectMetrics(context.Background(), "sf/dc9", dDay(1), dDay(7))
	if err != nil {
		t.Fatal(err)
	}
	// days 1..7: first a1, a2 (day 1), b1, b2 (day 5); later e4, e5 (day 5); f2 on day 8 is outside
	if rw.DivideConquer.CardsFirstRound.Value != 4 || rw.DivideConquer.CardsLaterRounds.Value != 2 {
		t.Fatalf("weekly filings = %v / %v, want 4 first and 2 later",
			rw.DivideConquer.CardsFirstRound.Value, rw.DivideConquer.CardsLaterRounds.Value)
	}
}
