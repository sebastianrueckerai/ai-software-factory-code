package metrics_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

var wantPlansByRounds = []factoryd.NamedCount{{Name: "1", Count: 1}, {Name: "2", Count: 4}, {Name: "unknown", Count: 1}}

// bucket 3 holds days -14..-8, bucket 6 days 7..13.
var wantPlanSpans = []factoryd.NamedFigure{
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

func TestThePlansOfAnEarlierWindowAnswerTheSameRounds(t *testing.T) {
	s := pgStore(t, dReset)
	seedPlans(t, s)
	from, to := dWindow()
	rp, err := s.ProjectMetrics(context.Background(), "sf/dc9", from.AddDate(0, 0, -14), to.AddDate(0, 0, -14))
	if err != nil {
		t.Fatal(err)
	}
	// plan-3 closed day -8 with two rounds, plan-8 day -10 with three
	want := []factoryd.NamedCount{{Name: "2", Count: 1}, {Name: "3", Count: 1}}
	if !slices.Equal(rp.DivideConquer.PlansByRounds, want) {
		t.Fatalf("previous plans by rounds = %+v, want %+v", rp.DivideConquer.PlansByRounds, want)
	}
	// a one-week report over days 1..7: plan-1 closes inside (day 7), plan-2's day 8 stays outside
	rw, err := s.ProjectMetrics(context.Background(), "sf/dc9", dDay(1), dDay(7))
	if err != nil {
		t.Fatal(err)
	}
	if want := []factoryd.NamedCount{{Name: "2", Count: 1}}; !slices.Equal(rw.DivideConquer.PlansByRounds, want) {
		t.Fatalf("weekly plans by rounds = %+v, want %+v", rw.DivideConquer.PlansByRounds, want)
	}
}

func TestAnotherProjectsPlanAnswersItsOwnReportAlone(t *testing.T) {
	s := pgStore(t, dReset)
	seedPlans(t, s)
	d := dMetrics(t, s, "sf/other9").DivideConquer
	if want := []factoryd.NamedCount{{Name: "1", Count: 1}}; !slices.Equal(d.PlansByRounds, want) {
		t.Fatalf("sf/other9 plans by rounds = %+v, want %+v", d.PlansByRounds, want)
	}
	if d.CardsFirstRound.Value != 1 {
		t.Fatalf("sf/other9 first-round filings = %v, want 1", d.CardsFirstRound.Value)
	}
	if want := []factoryd.NamedCount{{Name: "person", Count: 1}}; !slices.Equal(d.ReplansByOrigin, want) {
		t.Fatalf("sf/other9 replans = %+v, want %+v", d.ReplansByOrigin, want)
	}
}

// A canonical row recorded after a plan's closure and the window never rewrites the answers read before it.
func TestALateReplacementAfterTheClosureRewritesNoEarlierRounds(t *testing.T) {
	s := pgStore(t, dReset)
	seedPlans(t, s)
	before := dMetrics(t, s, "sf/dc9").DivideConquer
	dFiling(t, s, "t-plan-6", "sf/dc9", 3, factoryd.ReplanRound, 0, "", map[string]any{"round": 9, "cards": []int64{}}, dDay(16))
	again := dMetrics(t, s, "sf/dc9").DivideConquer
	if !slices.Equal(again.PlansByRounds, wantPlansByRounds) || !slices.Equal(again.PlansByRoundsSpans, wantPlanSpans) {
		t.Fatalf("after the late row: %+v %+v, want the older answers", again.PlansByRounds, again.PlansByRoundsSpans)
	}
	if !slices.Equal(again.ReplansByOrigin, before.ReplansByOrigin) || !slices.Equal(again.ReplansByOriginSpans, before.ReplansByOriginSpans) ||
		again.CardsFirstRound != before.CardsFirstRound || again.CardsLaterRounds != before.CardsLaterRounds ||
		!slices.Equal(again.CardsByRound, before.CardsByRound) {
		t.Fatalf("after the late row the replans or filings moved: %+v", again)
	}
}
