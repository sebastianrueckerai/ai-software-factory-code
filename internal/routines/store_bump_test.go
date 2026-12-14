package routines_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The bump's rows: the run names the execution that runs its loop, the
// runs in flight list it oldest first, the end writes the run and each
// drop once per group and version, a second end writes nothing, and a
// later drop of the same group and version replaces the earlier.
func TestTheBumpRowsNameTheLoopAndWriteTheDrops(t *testing.T) {
	w := newWorld(t, fixtureTree(t), nil)
	ctx := t.Context()
	bump := kernel.Task{ID: "t-bump", Kind: "agent", Status: "closed", Track: policy.TrackDirect,
		FinishedAt: &at, Repository: "sf/" + codeProject, Source: factoryd.SourceBump, Objective: "Move go to 1.26.11"}
	if err := w.pg.CreateTask(ctx, bump); err != nil {
		t.Fatal(err)
	}
	run, began, err := w.pg.BeginRoutineRun(ctx, factoryd.RoutineRun{Project: codeProject, Routine: "weekly-bump", Due: at, Trigger: "cron"}, true)
	if err != nil || !began {
		t.Fatalf("the bump's run: %+v %v %v", run, began, err)
	}
	if err := w.pg.RoutineRunFiled(ctx, codeProject, "weekly-bump", run.Run, bump.ID, 792, ""); err != nil {
		t.Fatal(err)
	}
	// a routine card's run is not a bump's
	if _, began, err := w.pg.BeginRoutineRun(ctx, factoryd.RoutineRun{Project: codeProject, Routine: "audit", Due: at, Trigger: "merges"}, true); err != nil || !began {
		t.Fatalf("the audit's run: %v %v", began, err)
	}
	if err := w.pg.SetBumpLoopRun(ctx, codeProject, "weekly-bump", run.Run, "routine//weekly-bump-20261206T060000Z", "e1"); err != nil {
		t.Fatal(err)
	}
	live, err := w.pg.BumpRunsInFlight(ctx)
	if err != nil || len(live) != 1 || live[0].Run != run.Run || live[0].LoopWorkflowID != "routine//weekly-bump-20261206T060000Z" || live[0].LoopRunID != "e1" {
		t.Fatalf("the bump runs in flight %+v %v, want the bump's run with its loop", live, err)
	}
	if err := w.pg.SetBumpLoopRun(ctx, codeProject, "weekly-bump", 9, "w", "r"); err == nil {
		t.Fatal("a run that never began named a loop")
	}

	goDrop := factoryd.BumpDrop{Move: factoryd.Move{Group: "go", From: "1.26.10", To: "1.26.11"}, PR: 2402,
		At: at.Add(time.Hour), Checks: []factoryd.FailedCheck{{Name: "pr / test", Tail: "FAIL", OnMain: true}}}
	kit := factoryd.BumpDrop{Move: factoryd.Move{Group: "buildkit", From: "v0.34.2", To: "v0.35.1"}, PR: 2503, At: at.Add(2 * time.Hour)}
	if ended, err := w.pg.EndBumpRun(ctx, codeProject, "weekly-bump", run.Run, "closed", "dropped go", bump.ID, 792, 0.5, []factoryd.BumpDrop{goDrop, kit}); err != nil || !ended {
		t.Fatalf("the bump run's end: %v %v", ended, err)
	}
	// a second end writes nothing, and the drops stand as the first end wrote them
	again := goDrop
	again.PR = 2502
	if ended, err := w.pg.EndBumpRun(ctx, codeProject, "weekly-bump", run.Run, "done", "again", bump.ID, 9, 5, []factoryd.BumpDrop{again}); err != nil || ended {
		t.Fatalf("the second end: %v %v, want nothing written", ended, err)
	}
	if runs := w.runs(codeProject, "weekly-bump"); len(runs) != 1 || runs[0].Outcome != "closed" || runs[0].Note != "dropped go" ||
		runs[0].CostEUR != 0.5 || runs[0].Ended.IsZero() {
		t.Fatalf("the ended run %+v, want it closed once at half a euro", runs[0])
	}
	if live, err := w.pg.BumpRunsInFlight(ctx); err != nil || len(live) != 0 {
		t.Fatalf("the bump runs after the end %+v %v, want none", live, err)
	}
	if drops, err := w.pg.BumpDrops(ctx, codeProject, "weekly-bump"); err != nil || len(drops) != 2 ||
		drops[0].Group != "go" || drops[0].PR != 2402 || drops[1].Group != "buildkit" || drops[1].PR != 2503 {
		t.Fatalf("the drops %+v %v, want go's and buildkit's as the first end wrote them", drops, err)
	}

	// a later drop of the same group and version replaces the earlier
	next, began, err := w.pg.BeginRoutineRun(ctx, factoryd.RoutineRun{Project: codeProject, Routine: "weekly-bump", Due: at.Add(7 * 24 * time.Hour), Trigger: "cron"}, true)
	if err != nil || !began {
		t.Fatalf("the next bump run: %+v %v %v", next, began, err)
	}
	if ended, err := w.pg.EndBumpRun(ctx, codeProject, "weekly-bump", next.Run, "closed", "", "", 0, 0, []factoryd.BumpDrop{again}); err != nil || !ended {
		t.Fatalf("the next run's end: %v %v", ended, err)
	}
	drops, err := w.pg.BumpDrops(ctx, codeProject, "weekly-bump")
	if err != nil || len(drops) != 2 || drops[0].Group != "go" || drops[0].PR != 2502 || drops[1].Group != "buildkit" {
		t.Fatalf("the drops after %+v %v, want go's drop replaced", drops, err)
	}
	if other, err := w.pg.BumpDrops(ctx, codeProject, "audit"); err != nil || len(other) != 0 {
		t.Fatalf("another routine's drops %+v %v, want none", other, err)
	}
	if ended, err := w.pg.EndBumpRun(ctx, codeProject, "weekly-bump", 9, "closed", "", "", 0, 0, nil); err == nil || ended {
		t.Fatal("a run that never began ended")
	}
}
