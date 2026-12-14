package ladder_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A chat task with no money left sends a case to the human unjudged: no conversation
// runs, the case's step says the judgment budget is spent, and the agent's view of the
// face says so while the ask does not.
func TestASpentJudgmentBudgetFacesTheHumanUnjudged(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	chat, err := w.r.JudgmentTask(ctx, kernel.Task{Repository: demoRepo})
	if err != nil {
		t.Fatal(err)
	}
	w.exec(`UPDATE tasks SET spent_eur = budget_eur WHERE id = $1`, chat.ID)
	w.task("t-spent", "running")
	out := w.trip(factoryd.TripInput{TaskID: "t-spent", Reason: factoryd.CapReached, Kind: factoryd.CaseSessionCap})
	c := w.caseByID(out.CaseID)
	if out.Rung != 3 || c.Status != factoryd.CaseAtHuman || strings.Contains(c.Problem, "not judged") {
		t.Fatalf("outcome %+v, case %s %q; want at the human with no mark in the problem", out, c.Status, c.Problem)
	}
	if calls := w.gw.asked(); len(calls) != 0 {
		t.Fatalf("%d model calls, want none: the budget is spent", len(calls))
	}
	if !slices.ContainsFunc(w.steps(c.ID), func(s factoryd.CaseStep) bool {
		return s.Rung == 0 && s.Actor == factoryd.FactoryDecider && strings.HasPrefix(s.Found, "not judged, judgment budget spent") && s.Outcome == factoryd.StepHandedUp
	}) {
		t.Fatalf("steps %+v, want rung 0's hand-up naming the spent judgment budget", w.steps(c.ID))
	}
	face := w.faceOf(c)
	ask, _ := face["ask"].(string)
	info, _ := face["info"].(string)
	if strings.Contains(ask, "not judged") || !strings.Contains(info, "The factory agent did not judge it: the judgment budget is spent. The project's judgment budget has") {
		t.Fatalf("ask %q, info %q; want the factory's line in the agent's view and none in the ask", ask, info)
	}
}

// A card whose rung 1 steps reached the per-card count runs no rung 1 conversation: the
// case goes to rung 2 with rung 0's step naming the count.
func TestACardAtItsRung1CountGoesToRung2WithNoRung1Conversation(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	w.task("t-count", "running")
	for i := range 2 {
		c := w.humanCase(
			"t-count", factoryd.CaseOther, "old"+string(rune('a'+i)))
		for range 3 {
			now := time.Now()
			if _, err := w.pg.AppendCaseStep(ctx, factoryd.CaseStep{CaseID: c.ID, Rung: 1, Actor: factoryd.CheckinDecider, Outcome: factoryd.StepHandedUp, EndedAt: &now}); err != nil {
				t.Fatal(err)
			}
		}
	}
	out := w.trip(factoryd.TripInput{TaskID: "t-count", Reason: factoryd.CapReached, Kind: factoryd.CaseSessionCap})
	if out.Rung != 2 {
		t.Fatalf("outcome %+v, want rung 2", out)
	}
	if !slices.ContainsFunc(w.steps(out.CaseID), func(s factoryd.CaseStep) bool {
		return s.Rung == 0 && s.Found == "rung 1 reached its per-card count of 6 on this card"
	}) {
		t.Fatalf("steps %+v, want rung 0's step naming the count", w.steps(out.CaseID))
	}
	for _, s := range w.steps(out.CaseID) {
		if s.Rung == 1 {
			t.Fatalf("a rung 1 step %+v ran past the card's count", s)
		}
	}
}
