package ladder_test

import (
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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

// caseByID is the live case id.
func (w *world) caseByID(id int64) factoryd.Case {
	w.t.Helper()
	c, err := w.pg.CaseByID(w.t.Context(), id)
	if err != nil {
		w.t.Fatal(err)
	}
	return c
}
