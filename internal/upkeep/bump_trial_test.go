package upkeep_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// mainShort is the first 7 characters of main's head.
func (b *bumpRig) bumpMainShort() string { return b.fj.Branch(bumpRepo, "main")[:7] }

// A bump card records its red checks once, and its run reads them from a
// card that ended; the factory's close of a card closes its issue as a
// recorded close of the factory, and a card that ended closes nothing.
func TestABumpCardsRedChecksAndItsClose(t *testing.T) {
	b := newBumpRig(t, bumpMoved)
	ctx := t.Context()
	res, err := b.run()
	if err != nil {
		t.Fatal(err)
	}
	id := res.TaskID
	open, err := b.runner.BumpCard(ctx, id)
	if err != nil || kernel.Final(open.Status) || open.Red || open.SpentEUR != 0 {
		t.Fatalf("an open card reads %+v %v", open, err)
	}
	for range 2 {
		if err := b.runner.BumpRed(ctx, id, bumpRed); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(bumpEvents(t, b, id, kernel.EventBumpRed)); n != 1 {
		t.Errorf("%d bump_red events, want one", n)
	}
	if red, err := b.runner.BumpCard(ctx, id); err != nil || red.Red {
		t.Errorf("the open card reads %+v %v: its red is read once it ended", red, err)
	}
	const why = "No decision came. The factory closes this card."
	if err := b.runner.BumpClose(ctx, id, why); err != nil {
		t.Fatal(err)
	}
	if is := b.fj.Issue(bumpRepo, 2); is.State != "closed" || len(is.Comments) != 1 || is.Comments[0].Body != why {
		t.Errorf("issue #2 %+v, want it closed with the comment", is)
	}
	closes := func() int {
		events, err := b.store.IntakeEvents(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return len(slices.DeleteFunc(events, func(e kernel.IntakeEvent) bool { return e.Kind != cases.IntakeFactoryClosed }))
	}
	if n := closes(); n != 1 {
		t.Errorf("%d recorded closes of the factory, want one", n)
	}
	bumpSetCard(t, b, id, "closed", 0.25)
	if c, err := b.runner.BumpCard(ctx, id); err != nil || c.Status != "closed" || c.SpentEUR != 0.25 || !c.Red || !slices.Equal(c.Checks, bumpRed) {
		t.Errorf("the closed card reads %+v %v", c, err)
	}
	// a card that failed after its red keeps its checks: its run goes on
	bumpSetCard(t, b, id, "failed", 0.25)
	if c, err := b.runner.BumpCard(ctx, id); err != nil || !c.Red || !slices.Equal(c.Checks, bumpRed) || c.Status != "failed" {
		t.Errorf("the failed card reads %+v %v", c, err)
	}
	if err := b.runner.BumpClose(ctx, id, why); err != nil || closes() != 1 || len(b.fj.Issue(bumpRepo, 2).Comments) != 1 {
		t.Errorf("a close of an ended card: %v, %d closes, comments %v", err, closes(), b.fj.Issue(bumpRepo, 2).Comments)
	}
}

// A bump run whose loop failed ends failed: no card ends it.
func TestAFailedBumpLoopEndsItsRun(t *testing.T) {
	b := newBumpRig(t, bumpMoved)
	if _, err := b.run(); err != nil {
		t.Fatal(err)
	}
	in := activityio.RoutineRunInput{Project: bumpProject, Routine: "weekly-bump", Trigger: "cron", Due: bumpDue}
	if err := b.runner.RoutineRunFailed(t.Context(), in, "the bump card's read: forgejo 502"); err != nil {
		t.Fatal(err)
	}
	if runs := bumpRuns(t, b); len(runs) != 1 || runs[0].Ended.IsZero() || runs[0].Outcome != "failed" || runs[0].Note != "the bump card's read: forgejo 502" {
		t.Errorf("runs %+v: want it failed with the words", runs)
	}
}
