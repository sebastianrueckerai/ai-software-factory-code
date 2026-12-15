package ladder_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// ToHuman refuses a case no rung 1 or 2 judged and says the case climbs
// first; a case rung 2 handed up, a judgment budget's case and a case the
// provider kept from every rung pass, each at the human with no wake.
func TestTheDoorMovesOnlyAClimbedExceptedOrUnjudgedCase(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	w.task("t-door", "waiting-human")
	due := time.Now().UTC().Truncate(time.Millisecond)
	open := func(kind factoryd.CaseKind, key string) factoryd.Case {
		t.Helper()
		c, opened, err := w.pg.OpenCase(ctx, factoryd.Case{TaskID: "t-door", Repository: demoRepo, Kind: kind, StateKey: key, Problem: key, NextWakeAt: &due})
		if err != nil || !opened {
			t.Fatalf("OpenCase %s = %v, %v", key, opened, err)
		}
		return c
	}
	atHuman := func(name string, id int64) {
		t.Helper()
		if c := w.caseByID(id); c.Status != factoryd.CaseAtHuman || c.OwnerRung != 3 || c.NextWakeAt != nil {
			t.Fatalf("%s = %+v, want it at the human on rung 3 with no wake", name, c)
		}
	}
	other := open(factoryd.CaseOther, "other")
	if _, err := w.pg.AppendCaseStep(ctx, factoryd.CaseStep{CaseID: other.ID, Rung: 0, Actor: kernel.FactoryDecider, Found: "no resolver fits", Outcome: factoryd.StepHandedUp}); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.ToHuman(ctx, other.ID); err == nil || err.Error() == "" {
		t.Fatalf("ToHuman of a case rung 0 alone judged = %v, want a refusal", err)
	}
	if c := w.caseByID(other.ID); c.Status != factoryd.CaseOpen || c.OwnerRung != 0 || c.NextWakeAt == nil {
		t.Fatalf("the refused case = %+v, want it open on rung 0, still due", c)
	}
	if _, err := w.pg.AppendCaseStep(ctx, factoryd.CaseStep{CaseID: other.ID, Rung: 2, Actor: kernel.ChatUser, Outcome: factoryd.StepHandedUp}); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.ToHuman(ctx, other.ID); err != nil {
		t.Fatalf("ToHuman after rung 2's hand-up = %v", err)
	}
	atHuman("the case rung 2 handed up", other.ID)

	budget := open(factoryd.CaseJudgmentBudget, "budget")
	if err := w.pg.ToHuman(ctx, budget.ID); err != nil {
		t.Fatalf("ToHuman of the judgment budget's case = %v", err)
	}
	atHuman("the judgment budget's case", budget.ID)

	refused := open(factoryd.CaseOther, "refused")
	if _, err := w.pg.AppendCaseStep(ctx, factoryd.CaseStep{CaseID: refused.ID, Rung: 0, Actor: kernel.FactoryDecider,
		Found: "not judged: the model provider refused: the model refused the call (400)", Outcome: factoryd.StepHandedUp}); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.ToHuman(ctx, refused.ID); err != nil {
		t.Fatalf("ToHuman of a case the provider kept from every rung = %v", err)
	}
	atHuman("the case no rung could judge", refused.ID)
}
