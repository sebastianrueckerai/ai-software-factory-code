package ladder_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// The wake row agrees with what DueCases returns: a case whose bound is past
// is due oldest first, a case at the human keeps its own wake, a resolved or
// withdrawn case wakes nothing, and the hand-up clears the wake.
func TestTheWakeRowAgreesWithTheDueCases(t *testing.T) {
	w := newWorld(t)
	ctx := w.t.Context()
	now := time.Now().UTC().Truncate(time.Millisecond)
	at := func(d time.Duration) *time.Time { v := now.Add(d); return &v }
	w.task("t-wake", "waiting-agent")
	openKind := func(kind factoryd.CaseKind, key, status string) factoryd.Case {
		c, _, err := w.pg.OpenCase(ctx, factoryd.Case{TaskID: "t-wake", Repository: demoRepo,
			Kind: kind, StateKey: key, Problem: key})
		if err != nil {
			t.Fatal(err)
		}
		if status == factoryd.CaseAtHuman {
			// the month cap passes the door on its kind alone
			if err := w.pg.ToHuman(ctx, c.ID); err != nil {
				t.Fatal(err)
			}
			c = w.caseByID(c.ID)
		}
		return c
	}
	open := func(key, status string) factoryd.Case { return openKind(factoryd.CaseMonitorFlag, key, status) }
	wake := func(c factoryd.Case, rung int, on []string, when *time.Time) {
		if err := w.pg.SetCaseWake(ctx, c.ID, rung, on, when); err != nil {
			t.Fatal(err)
		}
	}
	due, later, never, done := open("due", ""), open("later", ""), open("never", ""), open("done", "")
	earlier := openKind(factoryd.CaseFactoryMonthCap, "earlier", factoryd.CaseAtHuman)
	gone := open("gone", "")
	if never.OwnerRung != 0 || never.NextWakeAt != nil || len(never.WakeOn) != 0 {
		t.Fatalf("a new case is rung %d, wake %v on %v; want rung 0, no wake, no events", never.OwnerRung, never.NextWakeAt, never.WakeOn)
	}
	wake(due, 0, []string{"card_moved", "case_answered"}, at(-time.Minute))
	wake(later, 0, nil, at(time.Hour))
	wake(done, 0, nil, at(-2*time.Minute))
	wake(earlier, 3, nil, at(-3*time.Minute))
	wake(gone, 0, nil, at(-4*time.Minute))
	if err := w.pg.ResolveCase(ctx, done.ID, factoryd.CaseResolution{By: factoryd.FactoryDecider, Rung: 0, Action: "wait"}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.WithdrawCase(ctx, gone.ID, "card ended"); err != nil {
		t.Fatal(err)
	}
	got, err := w.pg.DueCases(ctx, now, 10)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(caseIDs(got), []int64{earlier.ID, due.ID}) {
		t.Fatalf("DueCases = %v, want %d then %d", caseIDs(got), earlier.ID, due.ID)
	}
	if c := got[1]; c.OwnerRung != 0 || !slices.Equal(c.WakeOn, []string{"card_moved", "case_answered"}) ||
		c.NextWakeAt == nil || !c.NextWakeAt.Equal(now.Add(-time.Minute)) {
		t.Fatalf("the due case is rung %d on %v at %v", c.OwnerRung, c.WakeOn, c.NextWakeAt)
	}
	if got, err := w.pg.DueCases(ctx, now, 1); err != nil || !slices.Equal(caseIDs(got), []int64{earlier.ID}) {
		t.Fatalf("DueCases limit 1 = %v, %v; want %d alone", caseIDs(got), err, earlier.ID)
	}
	// the hand-up clears the wake
	wake(due, 3, nil, nil)
	if got, err := w.pg.DueCases(ctx, now, 10); err != nil || !slices.Equal(caseIDs(got), []int64{earlier.ID}) {
		t.Fatalf("DueCases after the clear = %v, %v; want %d alone", caseIDs(got), err, earlier.ID)
	}
	if c := w.caseByID(due.ID); c.OwnerRung != 3 || c.NextWakeAt != nil || len(c.WakeOn) != 0 {
		t.Fatalf("the cleared case is rung %d, wake %v on %v", c.OwnerRung, c.NextWakeAt, c.WakeOn)
	}
	if err := w.pg.SetCaseWake(ctx, done.ID, 0, nil, at(time.Minute)); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("SetCaseWake on a resolved case = %v, want not found", err)
	}
	if err := w.pg.SetCaseWake(ctx, gone.ID, 0, nil, at(time.Minute)); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("SetCaseWake on a withdrawn case = %v, want not found", err)
	}
}

// caseIDs are the cases' ids.
func caseIDs(cs []factoryd.Case) []int64 {
	out := make([]int64, len(cs))
	for i, c := range cs {
		out[i] = c.ID
	}
	return out
}

// A rung step past its bound expires once, and its case hands to the human;
// the second sweep finds nothing.
func TestAStepPastItsBoundExpiresOnce(t *testing.T) {
	w := newWorld(t)
	ctx := w.t.Context()
	now := time.Now()
	w.task("t-bound", "waiting-agent")
	c := w.openCase(factoryd.CaseFactoryMonthCap, "t-bound", "a stop with a bound")
	past, err := w.pg.AppendCaseStep(ctx, factoryd.CaseStep{CaseID: c.ID, Rung: 1, Actor: "agent",
		Found: "waiting on checks", DueAt: &now})
	if err != nil {
		t.Fatal(err)
	}
	expired, err := w.pg.ExpireSteps(ctx, now.Add(time.Minute))
	if err != nil || len(expired) != 1 || expired[0].ID != past {
		t.Fatalf("ExpireSteps = %v, %v; want the past step", expired, err)
	}
	if again, err := w.pg.ExpireSteps(ctx, now.Add(2*time.Minute)); err != nil || len(again) != 0 {
		t.Fatalf("the second sweep = %v, %v; want none", again, err)
	}
	// the expired steps climb the case, and the climb is once
	if err := w.r.ClimbExpired(ctx, expired); err != nil {
		t.Fatal(err)
	}
	if got := w.caseByID(c.ID); got.Status != factoryd.CaseAtHuman || got.OwnerRung != 3 {
		t.Fatalf("the case is %s at rung %d, want it at the human", got.Status, got.OwnerRung)
	}
}
