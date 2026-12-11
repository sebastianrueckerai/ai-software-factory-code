package routines_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// A run is begun once per due time: a second start of the same due — a
// retry after the end, a racing trigger — returns the first's result and
// files, writes and pokes nothing.
func TestARunIsBegunOncePerDue(t *testing.T) {
	w := newWorld(t, bumpAsHuman(t), nil)
	w.templatePass()
	in := factoryd.RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: at}
	first, err := w.r.RoutineRun(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	second, err := w.r.RoutineRun(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if first.Outcome != "filed" || second != first {
		t.Fatalf("the first run %+v, the second %+v, want the first's result again", first, second)
	}
	if cards := w.taskRows(); len(cards) != 1 {
		t.Fatalf("%d cards, want the one", len(cards))
	}
	if runs := w.runs(codeProject, "weekly-bump"); len(runs) != 1 {
		t.Fatalf("%d run rows, want the one", len(runs))
	}
	if ev := w.events(); len(ev) != 1 {
		t.Fatalf("%d run events, want the one", len(ev))
	}
}

// An attempt whose task row is lost leaves the run open with no card, and
// the retry files the one card.
func TestARetryFilesTheCardTheLostAttemptLeft(t *testing.T) {
	w := newWorld(t, bumpAsHuman(t), nil)
	w.failFirstTaskInsert()
	in := factoryd.RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: at}
	if _, err := w.r.RoutineRun(t.Context(), in); err == nil {
		t.Fatal("the lost task row raised nothing")
	}
	if runs := w.runs(codeProject, "weekly-bump"); len(runs) != 1 || runs[0].Outcome != "" || !runs[0].Ended.IsZero() {
		t.Fatalf("the run %+v, want it open with no outcome", runs)
	}
	w.stopFailingTaskInsert()
	res, err := w.r.RoutineRun(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	card := w.oneCard()
	if res.Outcome != "filed" || res.TaskID != card.ID {
		t.Fatalf("the retry %+v, want the one card filed", res)
	}
	if runs := w.runs(codeProject, "weekly-bump"); len(runs) != 1 || runs[0].TaskID != card.ID {
		t.Fatalf("the runs %+v, want the one run with the card", runs)
	}
}

// A run of a routine the tree no longer holds ends gone and writes no run.
func TestARunOfARoutineGoneEndsGone(t *testing.T) {
	w := newWorld(t, bumpAsHuman(t), nil)
	res, err := w.run(codeProject, "nightly", "cron", at)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != "gone" || res.Note != "the routine is no longer in the configuration" {
		t.Fatalf("the run %+v, want it gone", res)
	}
	if cards := w.taskRows(); len(cards) != 0 || len(w.runs(codeProject, "nightly")) != 0 {
		t.Fatalf("cards %+v, want none, and no run row", cards)
	}
}
