package routines_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// While the routine's last card is open a hold routine files nothing and
// ends held naming the card — a bump whose card ended while its loop still
// tries the units alone names that — a file routine files anyway, and an
// ended card frees the next run.
func TestAHoldRoutineHoldsWhileItsCardIsOpen(t *testing.T) {
	due := func(n int) time.Time { return at.Add(time.Duration(n) * time.Hour) }

	// the last run's card open: held, naming the card, nothing filed
	w := newWorld(t, bumpAsHuman(t), nil)
	if _, err := w.run(codeProject, "weekly-bump", "cron", due(0)); err != nil {
		t.Fatal(err)
	}
	card := w.oneCard()
	res, err := w.run(codeProject, "weekly-bump", "cron", due(1))
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != "held" || res.TaskID != "" {
		t.Fatalf("the next run %+v, want it held with no card", res)
	}
	if runs := w.runs(codeProject, "weekly-bump"); len(runs) != 2 || runs[1].Outcome != "held" || runs[1].Ended.IsZero() {
		t.Fatalf("the run rows %+v, want run 2 held and ended", runs)
	}
	if w.oneCard().ID != card.ID {
		t.Fatal("the held run filed a card")
	}

	// the card ends: the run after files
	w.closeCards()
	if res, err := w.run(codeProject, "weekly-bump", "cron", due(2)); err != nil || res.Outcome != "filed" || res.TaskID == "" {
		t.Fatalf("the run after the card ended %+v (%v), want a card", res, err)
	}

	// a routine that files over its open card files
	tr := bumpAsHuman(t)
	bump, _ := tr.Routine(codeProject, "weekly-bump")
	bump.WhileOpen = policy.WhileOpenFile
	w = newWorld(t, withRoutines(tr, codeProject, bump, mustRoutine(t, tr, codeProject, "audit")), nil)
	if _, err := w.run(codeProject, "weekly-bump", "cron", due(0)); err != nil {
		t.Fatal(err)
	}
	if res, err := w.run(codeProject, "weekly-bump", "cron", due(1)); err != nil || res.Outcome != "filed" {
		t.Fatalf("a file routine under an open card: %+v %v, want a second card", res, err)
	}
	if cards := w.taskRows(); len(cards) != 2 {
		t.Fatalf("%d cards, want both runs' cards", len(cards))
	}
}
