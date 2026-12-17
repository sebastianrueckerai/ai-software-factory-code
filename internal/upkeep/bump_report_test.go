package upkeep_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

var (
	bumpKit  = upkeep.Move{Group: "buildkit", From: "v0.34.2", To: "v0.35.1"}
	bumpPG   = upkeep.Move{Group: "postgresql", From: "18.1", To: "18.2"}
	bumpPy   = upkeep.Move{Group: "python", From: "3.14.0", To: "3.14.1"}
	bumpRust = upkeep.Move{Group: "rust", From: "1.92.0", To: "1.93.0"}
	bumpLint = upkeep.Move{Group: "golangci-lint", From: "v2.6.0", To: "v2.7.0"}
	bumpRed  = []activityio.FailedCheck{{Name: "pr / test (pull_request)", Tail: "--- FAIL: TestX"}}
)

// A report with a group by each end of the run's note: the note, the
// outcome and the drops of the run's record. Only a dropped group is
// remembered, and a run that merged a trial is done.
func TestTheBumpReportEndsTheRunOnceWithItsNoteAndDrops(t *testing.T) {
	b := newBumpRig(t, bumpMoved)
	res, err := b.run()
	if err != nil {
		t.Fatal(err)
	}
	rep := upkeep.BumpReport{Run: 1, Card: res.Bump.Card, End: upkeep.BumpCard{Status: "closed", Red: true, Checks: bumpRed}, SpentEUR: 0.5,
		Tried: []upkeep.BumpTried{
			{Move: bumpKit, Issue: 72, PR: 2401, End: "merged", Card: upkeep.BumpCard{Status: "done"}},
			{Move: bumpGoMove, Issue: 73, PR: 2402, End: "dropped", Card: upkeep.BumpCard{Status: "closed", Red: true, Checks: bumpRed}},
			{Move: bumpNodeMove, Issue: 74, PR: 2403, End: "no decision", Card: upkeep.BumpCard{Status: "closed", Closed: true}},
			{Move: bumpPG, Issue: 75, PR: 2404, End: "ended", Card: upkeep.BumpCard{Status: "closed"}},
			{Move: bumpPy, End: "nothing", Why: "on main m2 no pin moved"},
			{Move: bumpLint, Issue: 76, PR: 2405, End: "main red", Card: upkeep.BumpCard{Status: "closed", Red: true, Checks: []activityio.FailedCheck{{Name: "lint", OnMain: true}}}},
			{Move: bumpRust, End: "not tried", Why: "main is red, so the run tried no further unit"},
		}}
	in := activityio.RoutineRunInput{Project: bumpProject, Routine: "weekly-bump"}
	for range 2 {
		if err := b.runner.BumpReport(t.Context(), in, rep); err != nil {
			t.Fatal(err)
		}
	}
	note := "the checks of #1 failed after one re-run, so each unit was tried alone: merged: buildkit v0.34.2 → v0.35.1; dropped: go 1.26.10 → 1.26.11; " +
		"main turned red: golangci-lint v2.6.0 → v2.7.0; no decision: node v24.22.2 → v24.22.3; ended with no merge: postgresql 18.1 → 18.2; " +
		"nothing to move: python 3.14.0 → 3.14.1; not tried: rust 1.92.0 → 1.93.0"
	runs := bumpRuns(t, b)
	if len(runs) != 1 || runs[0].Ended.IsZero() || runs[0].Outcome != "done" || runs[0].Note != note || runs[0].TaskID != res.TaskID || runs[0].CostEUR != 0.5 {
		t.Errorf("runs %+v: want one ended done with the report's note, card and spend", runs)
	}
	drops, err := b.store.BumpDrops(t.Context(), bumpProject, "weekly-bump")
	if err != nil || len(drops) != 1 || drops[0].Move != bumpGoMove || drops[0].PR != 2402 || !slices.Equal(drops[0].Checks, bumpRed) {
		t.Errorf("drops %+v %v: want go's alone, a group with no decision is no drop", drops, err)
	}
	ran := bumpEvents(t, b, res.TaskID, kernel.EventRoutineRan)
	const title = "Update the fixed versions of outside software every week"
	// the filing's event pokes nobody; the report's one carries the report, once
	if len(ran) != 2 || ran[1].Detail["poke"] != nil || ran[0].Detail["poke"] != rep.Text(title) || ran[0].Detail["outcome"] != "done" {
		t.Errorf("routine_ran %+v: want the filing's and one report, its poke the text", ran)
	}
}

// A move reads as its group and versions; a line of no group, whose key is
// its pin, reads without the version twice.
