package metrics_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
)

// seedPlans files the plans of sf/dc9 (and one of sf/other9); days count from Sep 28, the window's start.
// Closures: plan-1 day 7 (2 rounds), plan-2 day 8 (1 round, closed again day 11), plan-3 day -8 (2 rounds,
// closed again day 8), plan-5 day 9 (2), plan-6 day 9 (2), plan-7 day 11 (none named), plan-8 day -10 (3),
// plan-10 day 9 (2). plan-4 and plan-9 never close.
func seedPlans(t *testing.T, s *factoryd.PGStore) {
	t.Helper()
	const r = "sf/dc9"
	dPlan(t, s, "t-plan-1", r, 201)
	dFiling(t, s, "t-plan-1", r, 1, "", 101, "a1", map[string]any{"round": 1}, dDay(1))
	dFiling(t, s, "t-plan-1", r, 1, "", 102, "a2", map[string]any{"round": 1}, dDay(1))
	dFiling(t, s, "t-plan-1", r, 2, kernel.ReplanPerson, 0, "", map[string]any{"kept": 1, "dropped": 1, "by": "the planner", "comment": "drop the tail"}, dDay(4))
	dPlanRevision(t, s, "t-plan-1", 1, 1, dDay(1))
	dPlanRevision(t, s, "t-plan-1", 2, 2, dDay(4))
	dRawReplan(t, s, "t-plan-1", r, 201, map[string]any{"revision": 2, "origin": kernel.ReplanPerson, "kept": 1}, dDay(2))
	dClosed(t, s, "t-plan-1", r, dDay(7))

	dPlan(t, s, "t-plan-2", r, 202)
	dFiling(t, s, "t-plan-2", r, 1, "", 111, "b1", map[string]any{"round": 1}, dDay(5))
	dFiling(t, s, "t-plan-2", r, 1, "", 112, "b2", map[string]any{"round": 1}, dDay(5))
	dFiling(t, s, "t-plan-2", r, 2, "", 111, "b1", map[string]any{"round": 2}, dDay(9))
	dPlanRevision(t, s, "t-plan-2", 1, 1, dDay(-8))
	dPlanRevision(t, s, "t-plan-2", 2, 5, dDay(11))
	dClosed(t, s, "t-plan-2", r, dDay(8))

	dPlan(t, s, "t-plan-3", r, 203)
	dFiling(t, s, "t-plan-3", r, 1, "", 121, "e1", map[string]any{"round": 1}, dDay(-13))
	dFiling(t, s, "t-plan-3", r, 1, "", 122, "e2", map[string]any{"round": 1}, dDay(-13))
	dFiling(t, s, "t-plan-3", r, 2, kernel.ReplanRound, 0, "", map[string]any{"round": 2, "cards": []int64{123}}, dDay(-12))
	dFiling(t, s, "t-plan-3", r, 2, kernel.ReplanRound, 123, "e3", map[string]any{"round": 2}, dDay(-12))
	dFiling(t, s, "t-plan-3", r, 3, kernel.ReplanCut, 0, "", map[string]any{"kept": 2, "dropped": 1, "added": 2}, dDay(5))
	dFiling(t, s, "t-plan-3", r, 3, kernel.ReplanCut, 124, "e4", map[string]any{"round": 2}, dDay(5))
	dFiling(t, s, "t-plan-3", r, 3, kernel.ReplanCut, 125, "e5", map[string]any{"round": 2}, dDay(5))
	dClosed(t, s, "t-plan-3", r, dDay(-8))
	dClosed(t, s, "t-plan-3", r, dDay(8))
	// e6: first filed day -12 in round 1, refiled day 6 in round 2
	dFiling(t, s, "t-plan-3", r, 1, "", 126, "e6", map[string]any{"round": 1}, dDay(-12))
	dFiling(t, s, "t-plan-3", r, 3, kernel.ReplanCut, 126, "e6", map[string]any{"round": 2}, dDay(6))

	dPlan(t, s, "t-plan-4", r, 204)
	dFiling(t, s, "t-plan-4", r, 1, "", 131, "f1", map[string]any{"round": 1}, dDay(-11))
	dFiling(t, s, "t-plan-4", r, 2, kernel.ReplanRound, 0, "", map[string]any{"round": 2, "cards": []int64{132}}, dDay(8))
	dFiling(t, s, "t-plan-4", r, 2, kernel.ReplanRound, 132, "f2", map[string]any{"round": 2}, dDay(8))
	dRawReplan(t, s, "t-plan-4", r, 204, map[string]any{"revision": 3, "kept": 1}, dDay(7))
	dFiling(t, s, "t-plan-4", r, 2, kernel.ReplanRound, 135, "j2", map[string]any{"round": 4}, dDay(-18))

	dPlan(t, s, "t-plan-5", r, 205)
	dFiling(t, s, "t-plan-5", r, 2, kernel.ReplanPerson, 142, "h1", nil, dDay(8))
	dRawReplan(t, s, "t-plan-5", r, 205, map[string]any{"revision": 2, "origin": kernel.ReplanPerson, "round": 2}, dDay(8))
	dClosed(t, s, "t-plan-5", r, dDay(9))

	dPlan(t, s, "t-plan-6", r, 206)
	dRawReplan(t, s, "t-plan-6", r, 206, map[string]any{"revision": 3, "origin": kernel.ReplanCut, "round": 2}, dDay(8))
	dClosed(t, s, "t-plan-6", r, dDay(9))

	dPlan(t, s, "t-plan-7", r, 207)
	dFiling(t, s, "t-plan-7", r, 1, "", 143, "i1", nil, dDay(10))
	dClosed(t, s, "t-plan-7", r, dDay(11))

	dPlan(t, s, "t-plan-8", r, 208)
	dFiling(t, s, "t-plan-8", r, 2, kernel.ReplanCut, 144, "j1", map[string]any{"round": 3}, dDay(-12))
	dClosed(t, s, "t-plan-8", r, dDay(-10))

	// plan-9: a legacy person replan on day 11, the canonical row exactly at the window's exclusive end
	dPlan(t, s, "t-plan-9", r, 209)
	dRawReplan(t, s, "t-plan-9", r, 209, map[string]any{"revision": 2, "origin": kernel.ReplanPerson, "round": 2}, dDay(11))
	dFiling(t, s, "t-plan-9", r, 2, kernel.ReplanPerson, 0, "", map[string]any{"kept": 1}, dEnd())

	// plan-10: a legacy cut replan of round 2 on day 7; another repository's canonical row of the same revision on day 6
	dPlan(t, s, "t-plan-10", r, 210)
	dRawReplan(t, s, "t-plan-10", r, 210, map[string]any{"revision": 2, "origin": kernel.ReplanCut, "round": 2}, dDay(7))
	if id := dRecord(t, s, kernel.Event{Repository: "sf/other9", TaskID: "t-plan-10", IssueNumber: 260,
		Kind: kernel.EventPlanReplanned, Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd,
		Detail:      map[string]any{"revision": 2, "origin": kernel.ReplanRound},
		IdentityKey: metrics.IdentityKey(kernel.EventPlanReplanned, "t-plan-10", "2")}, dDay(6)); id == 0 {
		t.Fatal("the other repository's row recorded nothing")
	}
	dClosed(t, s, "t-plan-10", r, dDay(9))

	dPlan(t, s, "t-plan-far", "sf/other9", 251)
	dFiling(t, s, "t-plan-far", "sf/other9", 1, "", 151, "g1", map[string]any{"round": 1}, dDay(6))
	dFiling(t, s, "t-plan-far", "sf/other9", 2, kernel.ReplanPerson, 0, "", map[string]any{"kept": 1}, dDay(6))
	dClosed(t, s, "t-plan-far", "sf/other9", dDay(6))
}

func dFigure(v, prev float64, weeks [7]float64) metrics.Figure {
	return metrics.Figure{Value: v, Prev: prev, Has: true, PrevHas: true, Weeks: weeks}
}

func dNamed(name string, v, prev float64, weeks [7]float64) metrics.NamedFigure {
	return metrics.NamedFigure{Name: name, Figure: dFigure(v, prev, weeks)}
}
