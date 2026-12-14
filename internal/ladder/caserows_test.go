package ladder_test

import (
	"context"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A case opens once on its key: the same key again reads the standing case,
// even when two trips race on it.
func TestACaseOpensOnceOnItsKey(t *testing.T) {
	w := newWorld(t)
	ctx := w.t.Context()
	w.task("t-cap", "waiting-agent")
	capped := factoryd.Case{TaskID: "t-cap", Repository: demoRepo, Kind: factoryd.CaseSessionCap,
		StateKey: "session cap", Problem: "the session cap stopped the card", Facts: map[string]any{"session": "s-1"},
		Money: &factoryd.CaseMoney{Kind: "session", BudgetEUR: 2.5, SpentEUR: 2.5}}
	a, opened, err := w.pg.OpenCase(ctx, capped)
	if err != nil || !opened || a.ID == 0 {
		t.Fatalf("OpenCase = %d, %v, %v; want a new case", a.ID, opened, err)
	}
	if a.Status != factoryd.CaseOpen || a.OwnerRung != 0 || a.OpenedAt.IsZero() {
		t.Fatalf("the new case %+v, want it open at rung 0 with its opening time", a)
	}
	again := capped
	again.Problem = "another wording"
	got, opened, err := w.pg.OpenCase(ctx, again)
	if err != nil || opened || got.ID != a.ID || got.Problem != capped.Problem {
		t.Fatalf("OpenCase again = %d, %v, %v; want the standing case %d unchanged", got.ID, opened, err, a.ID)
	}
	// a key with a different kind is another case
	other, opened, err := w.pg.OpenCase(ctx, factoryd.Case{TaskID: "t-cap", Repository: demoRepo,
		Kind: factoryd.CaseGateStop, StateKey: "session cap", Problem: "the gate stopped the card"})
	if err != nil || !opened || other.ID == a.ID {
		t.Fatalf("OpenCase of another kind = %d, %v, %v; want a second case", other.ID, opened, err)
	}
	// the race: both trips take the one case
	var first, second factoryd.Case
	var wg sync.WaitGroup
	race := func(out *factoryd.Case) {
		defer wg.Done()
		c, opened, err := w.pg.OpenCase(ctx, capped)
		if err != nil {
			t.Errorf("the raced OpenCase: %v", err)
			return
		}
		*out = c
		_ = opened
	}
	wg.Add(2)
	go race(&first)
	go race(&second)
	wg.Wait()
	if first.ID != second.ID || first.ID != a.ID {
		t.Fatalf("the race opened %d and %d, want the standing %d", first.ID, second.ID, a.ID)
	}
	if n := len(w.openCases("t-cap")); n != 2 {
		t.Fatalf("%d live cases on the card, want the two kinds", n)
	}
}

// openCases are the card's live cases.
func (w *world) openCases(taskID string) []factoryd.Case {
	w.t.Helper()
	cs, err := w.pg.OpenCasesOf(w.t.Context(), taskID)
	if err != nil {
		w.t.Fatal(err)
	}
	return cs
}

// Steps append in order, end typed, and the rung's cost lands on the newest
// step of its rung; ToHuman is the one writer of at_human.
func TestCaseStepsCostsAndTheHandToTheHuman(t *testing.T) {
	w := newWorld(t)
	ctx := w.t.Context()
	w.task("t-stuck", "waiting-agent")
	c := w.openCase(factoryd.CaseOther, "t-stuck", "a stop with no row")
	s1, err := w.pg.AppendCaseStep(ctx, factoryd.CaseStep{CaseID: c.ID, Rung: 0, Actor: kernel.FactoryDecider, Found: "session over", Did: []factoryd.CaseAction{{Action: "wait"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.pg.EndCaseStep(ctx, factoryd.CaseStep{ID: s1, Outcome: "resolved", Decision: "wait on a human", CostEUR: 0.5}); err != nil {
		t.Fatal(err)
	}
	// a second step on rung 1, cost added while it runs
	s2, err := w.pg.AppendCaseStep(ctx, factoryd.CaseStep{CaseID: c.ID, Rung: 1, Actor: "agent", Found: "gate red"})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.pg.EndCaseStep(ctx, factoryd.CaseStep{ID: s2, Outcome: "handed_up"}); err != nil {
		t.Fatal(err)
	}
	// the turn's spend lands once the turn that ended it is over
	if err := w.pg.AddRungCost(ctx, c.ID, 1, 0.75); err != nil {
		t.Fatal(err)
	}
	steps, err := w.pg.CaseSteps(ctx, c.ID)
	if err != nil || len(steps) != 2 {
		t.Fatalf("CaseSteps = %v, %v; want the two in order", steps, err)
	}
	if steps[0].ID != s1 || steps[1].ID != s2 {
		t.Fatalf("the steps are %d, %d; want %d then %d", steps[0].ID, steps[1].ID, s1, s2)
	}
	if steps[0].Outcome != "resolved" || steps[0].Decision != "wait on a human" || steps[0].CostEUR != 0.5 {
		t.Fatalf("the first step %+v, want its outcome, decision and cost", steps[0])
	}
	if steps[1].CostEUR != 0.75 {
		t.Fatalf("the rung 1 step's cost is %v, want the rung's 0.75", steps[1].CostEUR)
	}
	// a step no longer in progress ends nowhere
	if err := w.pg.EndCaseStep(ctx, factoryd.CaseStep{ID: s1, Outcome: "again"}); err == nil {
		t.Fatal("an ended step ended again")
	}
	// ToHuman hands the case to the face
	if err := w.pg.ToHuman(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	got := w.caseByID(c.ID)
	if got.Status != factoryd.CaseAtHuman || got.OwnerRung != 3 {
		t.Fatalf("the case is %s at rung %d, want it at the human, rung 3", got.Status, got.OwnerRung)
	}
	if err := w.pg.ToHuman(ctx, 999); err == nil {
		t.Fatal("a dead case moved to the human")
	}
}

// caseByID is the live case id.
func (w *world) caseByID(id int64) factoryd.Case {
	w.t.Helper()
	c, err := w.pg.CaseByID(w.t.Context(), id)
	if err != nil {
		w.t.Fatal(err)
	}
	return c
}

// The newest ask of a task is the case a human reads.
func TestTheNewestAskOfATaskIsTheCaseItReads(t *testing.T) {
	w := newWorld(t)
	ctx := w.t.Context()
	w.task("t-ask", "waiting-agent")
	first := w.openCase(factoryd.CaseHumanCard, "t-ask", "first ask")
	second, _, err := w.pg.OpenCase(ctx, factoryd.Case{TaskID: "t-ask", Repository: demoRepo,
		Kind: factoryd.CaseHumanCard, StateKey: "second", Problem: "the newer ask"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := w.pg.NewestAskCase(ctx, "t-ask")
	if err != nil || got.ID != second.ID {
		t.Fatalf("NewestAskCase = %d, %v; want the newer case %d", got.ID, err, second.ID)
	}
	if err := w.pg.ResolveCase(ctx, second.ID, factoryd.CaseResolution{By: kernel.FactoryDecider, Rung: 0, Action: "wait"}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	got, err = w.pg.NewestAskCase(ctx, "t-ask")
	if err != nil || got.ID != first.ID {
		t.Fatalf("NewestAskCase = %d, %v; want the standing ask %d once the newer resolved", got.ID, err, first.ID)
	}
	_ = context.Background
}
