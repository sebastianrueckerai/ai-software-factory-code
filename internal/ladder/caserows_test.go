package ladder_test

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// A case opens once on its key: the same key again reads the standing case,
// even when two trips race on it.
func TestACaseOpensOnceOnItsKey(t *testing.T) {
	w := newWorld(t)
	ctx := w.t.Context()
	w.task("t-cap", "waiting-agent")
	capped := cases.Case{TaskID: "t-cap", Repository: demoRepo, Kind: casekinds.CaseSessionCap,
		StateKey: "session cap", Problem: "the session cap stopped the card", Facts: map[string]any{"session": "s-1"},
		Money: &cases.CaseMoney{Kind: "session", BudgetEUR: 2.5, SpentEUR: 2.5}}
	a, opened, err := w.pg.OpenCase(ctx, capped)
	if err != nil || !opened || a.ID == 0 {
		t.Fatalf("OpenCase = %d, %v, %v; want a new case", a.ID, opened, err)
	}
	if a.Status != cases.CaseOpen || a.OwnerRung != 0 || a.OpenedAt.IsZero() {
		t.Fatalf("the new case %+v, want it open at rung 0 with its opening time", a)
	}
	again := capped
	again.Problem = "another wording"
	got, opened, err := w.pg.OpenCase(ctx, again)
	if err != nil || opened || got.ID != a.ID || got.Problem != capped.Problem {
		t.Fatalf("OpenCase again = %d, %v, %v; want the standing case %d unchanged", got.ID, opened, err, a.ID)
	}
	// a key with a different kind is another case
	other, opened, err := w.pg.OpenCase(ctx, cases.Case{TaskID: "t-cap", Repository: demoRepo,
		Kind: casekinds.CaseGateStop, StateKey: "session cap", Problem: "the gate stopped the card"})
	if err != nil || !opened || other.ID == a.ID {
		t.Fatalf("OpenCase of another kind = %d, %v, %v; want a second case", other.ID, opened, err)
	}
	// the race: two trips on a new key open one case between them
	racing := cases.Case{TaskID: "t-cap", Repository: demoRepo, Kind: casekinds.CaseSessionCap, StateKey: "raced", Problem: "the same stop"}
	var raced [2]cases.Case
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
func (w *world) openCases(taskID string) []cases.Case {
	w.t.Helper()
	cs, err := w.pg.OpenCasesOf(w.t.Context(), taskID)
	if err != nil {
		w.t.Fatal(err)
	}
	return cs
}

// caseByID is the live case id.
func (w *world) caseByID(id int64) cases.Case {
	w.t.Helper()
	c, err := w.pg.CaseByID(w.t.Context(), id)
	if err != nil {
		w.t.Fatal(err)
	}
	return c
}

// A card gets its limit of rung 1 steps over all its cases and not one more, also when several
// check-ins ask for the last one at once: one gets it, the others are at the limit, and none fails.
// The first two steps end handed up before the next starts, as one judgment runs on a card at a time.
func TestACardGetsItsRung1LimitAndNotOneMore(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	const limit = 3
	w.task("t-r1", "running")
	first := w.openCase(casekinds.CaseOther, "t-r1", "the first stop")
	second, _, err := w.pg.OpenCase(ctx, cases.Case{TaskID: "t-r1", Repository: demoRepo, Kind: casekinds.CaseGateStop, StateKey: "gate", Problem: "the second stop"})
	if err != nil {
		t.Fatal(err)
	}
	due := time.Now().Add(time.Hour)
	step := func(c cases.Case) cases.CaseStep {
		return cases.CaseStep{CaseID: c.ID, Rung: 1, Actor: kernel.CheckinDecider, Outcome: cases.StepInProgress, DueAt: &due}
	}
	for _, c := range []cases.Case{first, second} {
		id, atLimit, err := w.pg.StartCardRung(ctx, "t-r1", limit, step(c))
		if err != nil || atLimit || id == 0 {
			t.Fatalf("step %d of %d = %d, %v, %v; want it written", c.ID, limit, id, atLimit, err)
		}
		if err := w.pg.EndCaseStep(ctx, cases.CaseStep{ID: id, Outcome: cases.StepHandedUp}); err != nil {
			t.Fatal(err)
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
			id, atLimit, err := w.pg.StartCardRung(ctx, "t-r1", limit, step(second))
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
	for _, c := range []cases.Case{first, second} {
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

// One judgment runs on a card at a time: while a step of rung 1 or 2 is in progress on one of its cases,
// a step on another case of the card is refused with that step, also when the two ask at once, and once
// the step has ended the other case's step starts.
func TestACardHoldsOneRungStepAtATime(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	w.task("t-one", "running")
	capped := w.openCase(casekinds.CaseSessionCap, "t-one", "the session cap")
	flag, _, err := w.pg.OpenCase(ctx, cases.Case{TaskID: "t-one", Repository: demoRepo, Kind: casekinds.CaseMonitorFlag, StateKey: "grant_bought_nothing|session 2", Problem: "Monitor flag: grant_bought_nothing"})
	if err != nil {
		t.Fatal(err)
	}
	due := time.Now().Add(time.Hour)
	step := func(c cases.Case, rung int) cases.CaseStep {
		return cases.CaseStep{CaseID: c.ID, Rung: rung, Actor: kernel.CheckinDecider, Outcome: cases.StepInProgress, DueAt: &due}
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var started []int64
	var held []factoryd.ErrCardRungHeld
	for _, c := range []cases.Case{capped, flag} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, _, err := w.pg.StartCardRung(ctx, "t-one", 6, step(c, 1))
			mu.Lock()
			defer mu.Unlock()
			var h factoryd.ErrCardRungHeld
			switch {
			case errors.As(err, &h):
				held = append(held, h)
			case err != nil:
				t.Errorf("case %d's step: %v", c.ID, err)
			default:
				started = append(started, id)
			}
		}()
	}
	wg.Wait()
	if len(started) != 1 || len(held) != 1 || held[0].Step.ID != started[0] || held[0].Step.Rung != 1 {
		t.Fatalf("started %v, held %+v; want one step started and the other case held by it", started, held)
	}
	waiting := flag
	if held[0].Step.CaseID == flag.ID {
		waiting = capped
	}
	if err := w.pg.EndCaseStep(ctx, cases.CaseStep{ID: started[0], Outcome: cases.StepHandedUp}); err != nil {
		t.Fatal(err)
	}
	two, _, err := w.pg.StartCardRung(ctx, "t-one", 0, step(cases.Case{ID: held[0].Step.CaseID}, 2))
	if err != nil {
		t.Fatalf("rung 2 on the case whose rung 1 ended: %v", err)
	}
	var h factoryd.ErrCardRungHeld
	if _, _, err := w.pg.StartCardRung(ctx, "t-one", 6, step(waiting, 1)); !errors.As(err, &h) || h.Step.ID != two || h.Step.Rung != 2 {
		t.Fatalf("rung 1 on case %d while rung 2 works on the other = %v, want held by step %d", waiting.ID, err, two)
	}
	if err := w.pg.EndCaseStep(ctx, cases.CaseStep{ID: two, Outcome: cases.StepHandedUp}); err != nil {
		t.Fatal(err)
	}
	if id, atLimit, err := w.pg.StartCardRung(ctx, "t-one", 6, step(waiting, 1)); err != nil || atLimit || id == 0 {
		t.Fatalf("rung 1 on case %d once the card's rungs ended = %d, %v, %v; want it written", waiting.ID, id, atLimit, err)
	}
}

// A note of rung 2 is a step that stays in progress with no rung working: once rung 2's own step on a
// case ended, the note it left there holds no other case of the card, and rung 1 starts on one.
func TestARungTwoNoteHoldsNoOtherCaseOfItsCard(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	w.task("t-note", "running")
	noted := w.openCase(casekinds.CaseSessionCap, "t-note", "the session cap")
	other, _, err := w.pg.OpenCase(ctx, cases.Case{TaskID: "t-note", Repository: demoRepo, Kind: casekinds.CaseAgentTimeCap, StateKey: "agent time", Problem: "the agent time cap"})
	if err != nil {
		t.Fatal(err)
	}
	due := time.Now().Add(time.Hour)
	own, err := w.pg.StartRungStep(ctx, cases.CaseStep{CaseID: noted.ID, Rung: 2, Actor: kernel.ChatUser, Outcome: cases.StepInProgress, DueAt: &due})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.pg.AppendCaseStep(ctx, cases.CaseStep{CaseID: noted.ID, Rung: 2, Actor: kernel.ChatUser, Decision: cases.ActNote, Outcome: cases.StepInProgress}); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.EndCaseStep(ctx, cases.CaseStep{ID: own, Outcome: cases.StepHandedUp}); err != nil {
		t.Fatal(err)
	}
	if id, atLimit, err := w.pg.StartCardRung(ctx, "t-note", 6, cases.CaseStep{CaseID: other.ID, Rung: 1, Actor: kernel.CheckinDecider, Outcome: cases.StepInProgress, DueAt: &due}); err != nil || atLimit || id == 0 {
		t.Fatalf("rung 1 on case %d beside the note of case %d = %d, %v, %v; want it written", other.ID, noted.ID, id, atLimit, err)
	}
}

// Rung 1's step whose case was withdrawn under its conversation keeps what the conversation
// spent: the end of the step refuses as the step ended, and its cost stands on it.
func TestARung1StepEndedUnderItsConversationKeepsItsCost(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	w.task("t-w1", "running")
	c := w.openCase(casekinds.CaseSessionCap, "t-w1", "at the session cap")
	due := time.Now().Add(time.Hour)
	id, _, err := w.pg.StartCardRung(ctx, "t-w1", 3, cases.CaseStep{CaseID: c.ID, Rung: 1, Actor: kernel.CheckinDecider, Outcome: cases.StepInProgress, DueAt: &due})
	if err != nil || id == 0 {
		t.Fatalf("the step = %d, %v", id, err)
	}
	if err := w.pg.WithdrawCase(ctx, c.ID, "a writer's comment moved the plan on"); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.EndCaseStep(ctx, cases.CaseStep{ID: id, Outcome: cases.StepHandedUp, CostEUR: 0.36}); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the end of the withdrawn case's step = %v, want ErrNotFound", err)
	}
	steps, err := w.pg.CaseSteps(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(steps, func(s cases.CaseStep) bool { return s.ID == id })
	if i < 0 || steps[i].Outcome != cases.StepWithdrawn || steps[i].CostEUR != 0.36 {
		t.Fatalf("the step = %+v, want it withdrawn at 0.36 EUR", steps)
	}
}
