package ladder_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func caseIDsOf(cs []factoryd.Case) []int64 {
	var out []int64
	for _, c := range cs {
		out = append(out, c.ID)
	}
	return out
}

// The editor reads the cases at the human that lack words for their newest
// ask: not a case still climbing, one whose edit stands, one marked terminal
// or one that ended, and a case asked again is read again; each repository
// gives the editor a share, so a crowded one leaves room for the rest.
func TestTheEditorReadsTheCasesWhoseNewestAskHasNoWords(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	n := 0
	mk := func(kind factoryd.CaseKind, status string) int64 {
		n++
		id := "t-ed-" + string(rune('a'+n))
		w.card(id, "waiting-human")
		c := w.openCase(kind, id, id)
		if status == factoryd.CaseAtHuman {
			c = w.humanCase(id, kind, id)
		}
		return c.ID
	}
	askOf := func(id int64) time.Time {
		t.Helper()
		c := w.caseByID(id)
		w.record(c.TaskID, kernel.EventQuestionAsked, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{"case_id": id})
		a, err := w.pg.CaseAskOf(ctx, c)
		if err != nil || a.At.IsZero() {
			t.Fatalf("the ask of case %d = %+v, %v", id, a, err)
		}
		return a.At
	}
	fresh, open := mk(factoryd.CaseOther, factoryd.CaseAtHuman), mk(factoryd.CaseOther, factoryd.CaseOpen)
	terminal, edited, answered, stale := mk(factoryd.CaseOther, factoryd.CaseAtHuman), mk(factoryd.CaseOther, factoryd.CaseAtHuman),
		mk(factoryd.CaseOther, factoryd.CaseAtHuman), mk(factoryd.CaseOther, factoryd.CaseAtHuman)
	if err := w.pg.SetCaseEditError(ctx, terminal, factoryd.EditTerminal+"no edit"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{edited, stale} {
		if err := w.pg.SetCaseEdit(ctx, id, factoryd.CardEdit{Headline: "h", Summary: "s", AskAt: askOf(id)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.pg.ResolveCase(ctx, answered, factoryd.CaseResolution{By: "sebastian", Rung: 3, Action: factoryd.ActContinue}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	got, err := w.pg.UneditedCases(ctx, 10)
	if want := []int64{fresh}; err != nil || !slices.Equal(caseIDsOf(got), want) {
		t.Fatalf("UneditedCases = %v, %v; want %v (not the open %d, the terminal %d, the edited %d, the stale %d or the resolved %d)",
			caseIDsOf(got), err, want, open, terminal, edited, stale, answered)
	}
	time.Sleep(10 * time.Millisecond)
	askOf(stale)
	got, err = w.pg.UneditedCases(ctx, 10)
	if want := []int64{fresh, stale}; err != nil || !slices.Equal(caseIDsOf(got), want) {
		t.Fatalf("UneditedCases after a newer ask = %v, %v; want %v", caseIDsOf(got), err, want)
	}

	w.exec(`UPDATE cases SET repository = 'sf/crowded' WHERE id = ANY($1)`, []int64{fresh, stale})
	extra := mk(factoryd.CaseOther, factoryd.CaseAtHuman)
	w.exec(`UPDATE cases SET repository = 'sf/crowded' WHERE id = $1`, extra)
	got, err = w.pg.UneditedCases(ctx, 2)
	if want := []int64{fresh, stale}; err != nil || !slices.Equal(caseIDsOf(got), want) {
		t.Fatalf("UneditedCases(2) = %v, %v; want %v (the crowded repository's third %d waits for the next pass)", caseIDsOf(got), err, want, extra)
	}
}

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
	if _, err := w.pg.AppendCaseStep(ctx, factoryd.CaseStep{CaseID: other.ID, Rung: 2, Actor: factoryd.ChatUser, Outcome: factoryd.StepHandedUp}); err != nil {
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
