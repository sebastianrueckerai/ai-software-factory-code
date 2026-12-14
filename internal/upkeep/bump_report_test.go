package upkeep_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

var (
	bumpKit  = factoryd.Move{Group: "buildkit", From: "v0.34.2", To: "v0.35.1"}
	bumpPG   = factoryd.Move{Group: "postgresql", From: "18.1", To: "18.2"}
	bumpPy   = factoryd.Move{Group: "python", From: "3.14.0", To: "3.14.1"}
	bumpRust = factoryd.Move{Group: "rust", From: "1.92.0", To: "1.93.0"}
	bumpLint = factoryd.Move{Group: "golangci-lint", From: "v2.6.0", To: "v2.7.0"}
	bumpRed  = []factoryd.FailedCheck{{Name: "pr / test (pull_request)", Tail: "--- FAIL: TestX"}}
	bumpAll  = factoryd.BumpFiled{TaskID: "t-c", Issue: 71, PR: 2400, Moves: []factoryd.Move{bumpKit, bumpGoMove, bumpNodeMove, bumpPG, bumpPy, bumpRust, bumpLint}}
)

// The report of a run whose combined pull request stayed red names each
// group by how its own card ended, or why it was not tried, then the spend
// against the budget.
func TestTheBumpReportNamesEveryEnd(t *testing.T) {
	rep := factoryd.BumpReport{Run: 12, Card: bumpAll, End: factoryd.BumpCard{Status: "closed", Red: true, Checks: bumpRed}, SpentEUR: 1.25, BudgetEUR: 5,
		Tried: []factoryd.BumpTried{
			{Move: bumpKit, Issue: 72, PR: 2401, End: "merged", Card: factoryd.BumpCard{Status: "done"}},
			{Move: bumpGoMove, Issue: 73, PR: 2402, End: "dropped", Card: factoryd.BumpCard{Status: "closed", Red: true, Checks: bumpRed}},
			{Move: bumpNodeMove, Issue: 74, PR: 2403, End: "no decision", Card: factoryd.BumpCard{Status: "closed", Closed: true}},
			{Move: bumpPG, Issue: 75, PR: 2404, End: "ended", Card: factoryd.BumpCard{Status: "closed"}},
			{Move: bumpPy, End: "nothing", Why: "on main m2 no pin moved"},
			{Move: bumpLint, Issue: 76, PR: 2405, End: "main red", Card: factoryd.BumpCard{Status: "closed", Red: true, Checks: []factoryd.FailedCheck{{Name: "lint", OnMain: true}}}},
			{Move: bumpRust, End: "not tried", Why: "main is red, so the run tried no further unit"},
		}}
	want := `Nothing for you. Update the fixed versions, run 12.

The checks "pr / test (pull_request)" of pull request #2400, which moved every unit, failed after one re-run. The factory closed it and tried each unit alone on the current main, each on its own card, one after the other.

Merged, each alone:
- buildkit v0.34.2 → v0.35.1, pull request #2401

Dropped, so main keeps the old version:
- go 1.26.10 → 1.26.11, pull request #2402: the checks "pr / test (pull_request)" failed after one re-run

Main turned red, so the run stopped:
- golangci-lint v2.6.0 → v2.7.0, pull request #2405: the checks "lint" fail on main too

No decision within the run's day, so main keeps the old version:
- node v24.22.2 → v24.22.3, pull request #2403

Ended with no merge, so main keeps the old version:
- postgresql 18.1 → 18.2, pull request #2404: card #75 ended closed

Nothing to move on the current main:
- python 3.14.0 → 3.14.1: on main m2 no pin moved

Not tried, so the next update tries them:
- rust 1.92.0 → 1.93.0: main is red, so the run tried no further unit

The run's cards spent 1.25 EUR of its budget of 5.00 EUR.`
	if got := rep.Text("Update the fixed versions"); got != want {
		t.Errorf("text\n%s\nwant\n%s", got, want)
	}
}

// A report with a group by each end of the run's note: the note, the
// outcome and the drops of the run's record. Only a dropped group is
// remembered, and a run that merged a trial is done.
func TestTheBumpReportEndsTheRunOnceWithItsNoteAndDrops(t *testing.T) {
	b := newBumpRig(t, bumpMoved)
	res, err := b.run()
	if err != nil {
		t.Fatal(err)
	}
	rep := factoryd.BumpReport{Run: 1, Card: res.Bump.Card, End: factoryd.BumpCard{Status: "closed", Red: true, Checks: bumpRed}, SpentEUR: 0.5,
		Tried: []factoryd.BumpTried{
			{Move: bumpKit, Issue: 72, PR: 2401, End: "merged", Card: factoryd.BumpCard{Status: "done"}},
			{Move: bumpGoMove, Issue: 73, PR: 2402, End: "dropped", Card: factoryd.BumpCard{Status: "closed", Red: true, Checks: bumpRed}},
			{Move: bumpNodeMove, Issue: 74, PR: 2403, End: "no decision", Card: factoryd.BumpCard{Status: "closed", Closed: true}},
			{Move: bumpPG, Issue: 75, PR: 2404, End: "ended", Card: factoryd.BumpCard{Status: "closed"}},
			{Move: bumpPy, End: "nothing", Why: "on main m2 no pin moved"},
			{Move: bumpLint, Issue: 76, PR: 2405, End: "main red", Card: factoryd.BumpCard{Status: "closed", Red: true, Checks: []factoryd.FailedCheck{{Name: "lint", OnMain: true}}}},
			{Move: bumpRust, End: "not tried", Why: "main is red, so the run tried no further unit"},
		}}
	in := factoryd.RoutineRunInput{Project: bumpProject, Routine: "weekly-bump"}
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

// The report of a run whose combined pull request ended without a red
// check of its own says how, and tries no group alone.
func TestTheBumpReportOfACombinedCardThatEnded(t *testing.T) {
	for name, c := range map[string]struct {
		end                 factoryd.BumpCard
		head, note, outcome string
	}{
		"merged": {factoryd.BumpCard{Status: "done"}, "Pull request #2400 moved every unit, and it merged.\n\nMoved:\n- buildkit v0.34.2 → v0.35.1\n- go 1.26.10 → 1.26.11",
			"pull request #2400 merged: buildkit v0.34.2 → v0.35.1, go 1.26.10 → 1.26.11", "done"},
		"main red": {factoryd.BumpCard{Status: "closed", Red: true, Checks: []factoryd.FailedCheck{{Name: "lint", OnMain: true}}},
			`The checks "lint" of pull request #2400, which moved every unit, failed after one re-run, and they fail on main too. Main is red, which no unit caused, so the factory closed the pull request and tried no unit alone. The next update tries every unit again.`,
			"the checks of #2400 failed after one re-run and fail on main too: main is red, so no unit was tried alone", "closed"},
		"no decision": {factoryd.BumpCard{Status: "closed", Closed: true},
			"Pull request #2400, which moved every unit, got no decision before the update's next run. The factory closed it and tried no unit alone. The next update tries every unit again.",
			"#2400 got no decision before the next run, so the factory closed it", "closed"},
		"closed by a human": {factoryd.BumpCard{Status: "closed"},
			"Card #71 of pull request #2400, which moved every unit, ended closed with no merge, and no check failed. The factory tried no unit alone.",
			"card #71 ended closed with no merge, so no unit was tried alone", "closed"},
	} {
		t.Run(name, func(t *testing.T) {
			rep := factoryd.BumpReport{Run: 3, Card: factoryd.BumpFiled{TaskID: "t-c", Issue: 71, PR: 2400, Moves: []factoryd.Move{bumpKit, bumpGoMove}}, End: c.end}
			if want := "Nothing for you. Bump, run 3.\n\n" + c.head; rep.Text("Bump") != want {
				t.Errorf("text\n%s\nwant\n%s", rep.Text("Bump"), want)
			}
			b := newBumpRig(t, bumpMoved)
			res, err := b.run()
			if err != nil {
				t.Fatal(err)
			}
			rep.Run, rep.Card.TaskID = 1, res.TaskID
			if err := b.runner.BumpReport(t.Context(), factoryd.RoutineRunInput{Project: bumpProject, Routine: "weekly-bump"}, rep); err != nil {
				t.Fatal(err)
			}
			if runs := bumpRuns(t, b); len(runs) != 1 || runs[0].Note != c.note || runs[0].Outcome != c.outcome {
				t.Errorf("runs %+v, want outcome %s with the note %q", runs, c.outcome, c.note)
			}
		})
	}
}

// A move reads as its group and versions; a line of no group, whose key is
// its pin, reads without the version twice.
