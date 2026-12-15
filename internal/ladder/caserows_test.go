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
	// the race: two trips on a new key open one case between them
	racing := factoryd.Case{TaskID: "t-cap", Repository: demoRepo, Kind: factoryd.CaseSessionCap, StateKey: "raced", Problem: "the same stop"}
	var raced [2]factoryd.Case
	var opens [2]bool
	var wg sync.WaitGroup
	for i := range raced {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var err error
			if raced[i], opens[i], err = w.pg.OpenCase(ctx, racing); err != nil {
				t.Errorf("the raced OpenCase: %v", err)
			}
		}()
	}
	wg.Wait()
	if raced[0].ID == 0 || raced[0].ID != raced[1].ID || opens[0] == opens[1] {
		t.Fatalf("the race gave cases %d and %d, opened %v; want one case, opened by one trip", raced[0].ID, raced[1].ID, opens)
	}
	if n := len(w.openCases("t-cap")); n != 3 {
		t.Fatalf("%d live cases on the card, want the three keys", n)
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
