package routines_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The fixture tree's bump is due Mondays 06:00 in Berlin; the tests run
// days later, at the Monday 05:40 before it.
func missedDue(t *testing.T) time.Time {
	t.Helper()
	return time.Date(2026, 10, 5, 6, 0, 0, 0, berlin)
}

// A cron run that begins long after its due files as if on time under
// file-once, and ends skipped naming the missed time under missed: skip.
func TestAMissedRunSkipsOrFiles(t *testing.T) {
	due := missedDue(t)

	w := newWorld(t, bumpAsHuman(t), nil)
	if res, err := w.run(codeProject, "weekly-bump", "cron", due); err != nil || res.Outcome != "filed" {
		t.Fatalf("file-once: %+v %v, want it filed", res, err)
	}

	tr := bumpAsHuman(t)
	bump, _ := tr.Routine(codeProject, "weekly-bump")
	bump.Missed = policy.MissedSkip
	w = newWorld(t, withRoutines(tr, codeProject, bump, mustRoutine(t, tr, codeProject, "audit")), nil)
	res, err := w.run(codeProject, "weekly-bump", "cron", due)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != "skipped" || res.Note != "missed: the factory was down at Mon 06:00" {
		t.Fatalf("missed: skip: %+v, want it skipped with the missed time", res)
	}
	if runs := w.runs(codeProject, "weekly-bump"); len(runs) != 1 || runs[0].Outcome != "skipped" || runs[0].Ended.IsZero() {
		t.Fatalf("the run's row %+v, want it skipped and ended", runs)
	}
	if cards := w.taskRows(); len(cards) != 0 {
		t.Fatalf("cards %+v, want none", cards)
	}
	// on time it files
	if res, err := w.run(codeProject, "weekly-bump", "cron", time.Now()); err != nil || res.Outcome != "filed" {
		t.Fatalf("on time: %+v %v, want it filed", res, err)
	}
}
