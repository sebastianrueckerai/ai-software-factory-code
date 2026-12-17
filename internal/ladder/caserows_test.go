package ladder_test

import (
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
)

// A case opens once on its key: the same key again reads the standing case,
// even when two trips race on it.
func TestACaseOpensOnceOnItsKey(t *testing.T) {
	w := newWorld(t)
	ctx := w.t.Context()
	w.task("t-cap", "waiting-agent")
	capped := factoryd.Case{TaskID: "t-cap", Repository: demoRepo, Kind: casekinds.CaseSessionCap,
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
		Kind: casekinds.CaseGateStop, StateKey: "session cap", Problem: "the gate stopped the card"})
	if err != nil || !opened || other.ID == a.ID {
		t.Fatalf("OpenCase of another kind = %d, %v, %v; want a second case", other.ID, opened, err)
	}
	// the race: two trips on a new key open one case between them
	racing := factoryd.Case{TaskID: "t-cap", Repository: demoRepo, Kind: casekinds.CaseSessionCap, StateKey: "raced", Problem: "the same stop"}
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

// A card gets its limit of rung 1 steps over all its cases and not one more, also when several
// check-ins ask for the last one at once: one gets it, the others are at the limit, and none fails.
func TestACardGetsItsRung1LimitAndNotOneMore(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	const limit = 3
	w.task("t-r1", "running")
	first := w.openCase(casekinds.CaseOther, "t-r1", "the first stop")
	second, _, err := w.pg.OpenCase(ctx, factoryd.Case{TaskID: "t-r1", Repository: demoRepo, Kind: casekinds.CaseGateStop, StateKey: "gate", Problem: "the second stop"})
	if err != nil {
		t.Fatal(err)
	}
	due := time.Now().Add(time.Hour)
	step := func(c factoryd.Case) factoryd.CaseStep {
		return factoryd.CaseStep{CaseID: c.ID, Rung: 1, Actor: kernel.CheckinDecider, Outcome: factoryd.StepInProgress, DueAt: &due}
	}
	for _, c := range []factoryd.Case{first, second} {
		if id, atLimit, err := w.pg.StartRung1Step(ctx, "t-r1", limit, step(c)); err != nil || atLimit || id == 0 {
			t.Fatalf("step %d of %d = %d, %v, %v; want it written", c.ID, limit, id, atLimit, err)
		}
	}
	const racers = 6
	var mu sync.Mutex
	var wg sync.WaitGroup
	got, refused := 0, 0
	for range racers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, atLimit, err := w.pg.StartRung1Step(ctx, "t-r1", limit, step(second))
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err != nil:
				t.Errorf("a racing step failed: %v", err)
			case atLimit && id == 0:
				refused++
			case !atLimit && id != 0:
				got++
			default:
				t.Errorf("a racing step = %d, at limit %v", id, atLimit)
			}
		}()
	}
	wg.Wait()
	if got != 1 || refused != racers-1 {
		t.Fatalf("the race wrote %d steps and refused %d, want 1 and %d", got, refused, racers-1)
	}
	rung1 := 0
	for _, c := range []factoryd.Case{first, second} {
		for _, s := range w.steps(c.ID) {
			if s.Rung == 1 {
				rung1++
			}
		}
	}
	if rung1 != limit {
		t.Fatalf("the card holds %d rung 1 steps, want its limit %d", rung1, limit)
	}
}
