package ladder_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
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
	out := w.trip(cases.TripInput{TaskID: "t-spent", Reason: factoryd.CapReached, Kind: casekinds.CaseSessionCap})
	c := w.caseByID(out.CaseID)
	if out.Rung != 3 || c.Status != cases.CaseAtHuman || strings.Contains(c.Problem, "not judged") {
		t.Fatalf("outcome %+v, case %s %q; want at the human with no mark in the problem", out, c.Status, c.Problem)
	}
	if calls := w.gw.asked(); len(calls) != 0 {
		t.Fatalf("%d model calls, want none: the budget is spent", len(calls))
	}
	if !slices.ContainsFunc(w.steps(c.ID), func(s cases.CaseStep) bool {
		return s.Rung == 0 && s.Actor == kernel.FactoryDecider && strings.HasPrefix(s.Found, "not judged, judgment budget spent") && s.Outcome == cases.StepHandedUp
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
