package routines_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The run rows: the newest run in flight holds with its card — a bump's
// run whatever its card did, a routine card that ended not — and the go
// hand-over moves the open run onto the card that runs the work.
func TestTheRunRowsHoldAndRepoint(t *testing.T) {
	w := newWorld(t, fixtureTree(t), nil)
	ctx := t.Context()
	due := func(n int) time.Time { return time.Date(2026, 10, 12, n, 0, 0, 0, time.UTC) }
	begin := func(n int) factoryd.RoutineRun {
		t.Helper()
		run, began, err := w.pg.BeginRoutineRun(ctx, factoryd.RoutineRun{Project: codeProject, Routine: "weekly-bump", Due: due(n), Trigger: "cron"}, true)
		if err != nil || !began {
			t.Fatalf("run %d: %+v %v %v", n, run, began, err)
		}
		return run
	}

	// run 1 filed t-1, a routine card open: in flight
	run1 := begin(1)
	if err := w.pg.CreateTask(ctx, kernel.Task{ID: "t-1", Kind: "human", Status: "waiting-human", Repository: "sf/" + codeProject,
		Source: factoryd.SourceRoutine, Objective: "Update the fixed versions"}); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.RoutineRunFiled(ctx, codeProject, "weekly-bump", run1.Run, "t-1", 781, ""); err != nil {
		t.Fatal(err)
	}
	if open, card, ok, err := w.pg.OpenRoutineRun(ctx, codeProject, "weekly-bump", 9); err != nil || !ok || open.Run != 1 || card.ID != "t-1" {
		t.Fatalf("the run in flight %+v %+v %v %v, want run 1 with t-1", open, card, ok, err)
	}
	// a run before the one given is not read
	if _, _, ok, err := w.pg.OpenRoutineRun(ctx, codeProject, "weekly-bump", 1); err != nil || ok {
		t.Fatalf("a run after the bound %v %v, want none", ok, err)
	}
	// another routine's run is not
	if _, _, ok, err := w.pg.OpenRoutineRun(ctx, codeProject, "audit", 9); err != nil || ok {
		t.Fatalf("another routine's run %v %v, want none", ok, err)
	}

	// a routine card that ended holds nothing
	w.closeCards()
	if _, _, ok, err := w.pg.OpenRoutineRun(ctx, codeProject, "weekly-bump", 9); err != nil || ok {
		t.Fatalf("an ended routine card holds %v %v, want none", ok, err)
	}

	// a bump's card that ended leaves the run in flight, whatever it did
	run2 := begin(2)
	if err := w.pg.CreateTask(ctx, kernel.Task{ID: "t-bump", Kind: "agent", Status: "closed", Track: policy.TrackDirect,
		FinishedAt: &at, Repository: "sf/" + codeProject, Source: factoryd.SourceBump, Objective: "Move go to 1.26.11"}); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.RoutineRunFiled(ctx, codeProject, "weekly-bump", run2.Run, "t-bump", 792, ""); err != nil {
		t.Fatal(err)
	}
	if open, card, ok, err := w.pg.OpenRoutineRun(ctx, codeProject, "weekly-bump", 9); err != nil || !ok || open.Run != 2 || card.ID != "t-bump" {
		t.Fatalf("the bump's run in flight %+v %+v %v %v, want run 2 with its ended card", open, card, ok, err)
	}

	// the go hand-over moves the open run onto the card that runs the work
	if err := w.pg.CreateTask(ctx, kernel.Task{ID: "t-work", Kind: "agent", Status: "queued", Track: policy.TrackDirect,
		Repository: "sf/" + codeProject, Source: factoryd.SourceRoutine, Objective: "Move go to 1.26.11"}); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.RepointRoutineRun(ctx, "t-bump", "t-work", 800); err != nil {
		t.Fatal(err)
	}
	if open, card, ok, err := w.pg.OpenRoutineRun(ctx, codeProject, "weekly-bump", 9); err != nil || !ok || open.Run != 2 || card.ID != "t-work" {
		t.Fatalf("the run after the hand-over %+v %+v %v %v, want run 2 on t-work", open, card, ok, err)
	}
	if got, ok, err := w.pg.RoutineRunOfTask(ctx, "t-work"); err != nil || !ok || got.Run != 2 {
		t.Fatalf("the run of t-work %+v %v %v, want run 2", got, ok, err)
	}
	if _, ok, err := w.pg.RoutineRunOfTask(ctx, "t-none"); err != nil || ok {
		t.Fatalf("the run of a card no routine filed %v %v, want none", ok, err)
	}
	// an ended run does not move
	if err := w.pg.EndRoutineRun(ctx, codeProject, "weekly-bump", run2.Run, "merged", "", "t-work", 800, 1.25); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.CreateTask(ctx, kernel.Task{ID: "t-later", Kind: "agent", Status: "queued", Track: policy.TrackDirect,
		Repository: "sf/" + codeProject, Source: factoryd.SourceRoutine, Objective: "Move go again"}); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.RepointRoutineRun(ctx, "t-work", "t-later", 900); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := w.pg.RoutineRunOfTask(ctx, "t-work"); err != nil || !ok || got.TaskID != "t-work" || got.Outcome != "merged" || got.Ended.IsZero() {
		t.Fatalf("the ended run moved: %+v %v %v", got, ok, err)
	}
	// a run that never began refuses its filings and ends
	if err := w.pg.RoutineRunFiled(ctx, codeProject, "weekly-bump", 9, "t-x", 1, ""); err == nil {
		t.Error("a run that never began filed")
	}
	if err := w.pg.EndRoutineRun(ctx, codeProject, "weekly-bump", 9, "done", "", "", 0, 0); err == nil {
		t.Error("a run that never began ended")
	}
}
