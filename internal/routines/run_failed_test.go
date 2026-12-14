package routines_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A run whose activity failed for good is recorded failed with the error's
// words: one that began skipped stays skipped, one that never began is
// begun and leaves a pending Skip once standing, and one that filed its
// routine card stays with it, while a bump's run ends — its loop is gone.
func TestAFailedRunIsRecorded(t *testing.T) {
	w := newWorld(t, bumpAsHuman(t), nil)
	ctx := t.Context()
	if err := w.pg.SetRoutineSkip(ctx, codeProject, "weekly-bump", true, "sebastian"); err != nil {
		t.Fatal(err)
	}
	in := factoryd.RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: at}

	// the run began skipped: its failure ends it skipped with its note
	if began, ok, err := w.pg.BeginRoutineRun(ctx, factoryd.RoutineRun{Project: codeProject, Routine: "weekly-bump", Due: in.Due, Trigger: in.Trigger}, true); err != nil || !ok || began.Outcome != "skipped" {
		t.Fatalf("the begun run %+v %v %v", began, ok, err)
	}
	if err := w.r.RoutineRunFailed(ctx, in, "events: connection refused"); err != nil {
		t.Fatal(err)
	}
	runs := w.runs(codeProject, "weekly-bump")
	if len(runs) != 1 || runs[0].Outcome != "skipped" || runs[0].Note != "skipped once by sebastian" || runs[0].Ended.IsZero() {
		t.Fatalf("the run rows %+v, want the skipped run ended", runs)
	}
	if ev := w.events(); len(ev) != 1 || ev[0].detail["outcome"] != "skipped" {
		t.Fatalf("the events %+v, want the one skipped", ev)
	}

	// a run that never began: begun and failed, the mark standing
	if err := w.pg.SetRoutineSkip(ctx, codeProject, "weekly-bump", true, "anna"); err != nil {
		t.Fatal(err)
	}
	next := in
	next.Due = at.Add(7 * 24 * time.Hour)
	if err := w.r.RoutineRunFailed(ctx, next, "routine "+codeProject+"/weekly-bump: no project in the store"); err != nil {
		t.Fatal(err)
	}
	runs = w.runs(codeProject, "weekly-bump")
	if len(runs) != 2 || runs[1].Outcome != "failed" || runs[1].Ended.IsZero() || runs[1].Note != "routine "+codeProject+"/weekly-bump: no project in the store" {
		t.Fatalf("the run rows %+v, want run 2 failed with the error's words", runs)
	}
	if st, _ := w.pg.RoutineState(ctx, codeProject, "weekly-bump"); !st.SkipNext || st.SkipBy != "anna" {
		t.Fatalf("the state %+v, want the mark standing", st)
	}
}

// A run that filed its routine card keeps it; the end is the card's. A
// bump's run whose loop failed for good ends with the failure.
func TestAFailedRunLeavesOrEndsItsCard(t *testing.T) {
	w := newWorld(t, bumpAsHuman(t), nil)
	ctx := t.Context()
	in := factoryd.RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: at}

	// a routine card owns the end
	if _, err := w.run(codeProject, "weekly-bump", "cron", in.Due); err != nil {
		t.Fatal(err)
	}
	if err := w.r.RoutineRunFailed(ctx, in, "the forge is down"); err != nil {
		t.Fatal(err)
	}
	runs := w.runs(codeProject, "weekly-bump")
	if len(runs) != 1 || runs[0].Outcome != "filed" || !runs[0].Ended.IsZero() {
		t.Fatalf("the run rows %+v, want the filed run open", runs)
	}

	// a bump card's run ends: the loop that would end it is gone
	bump := kernel.Task{ID: "t-bump", Kind: "agent", Status: "closed", Track: policy.TrackDirect,
		Repository: "sf/" + codeProject, Source: factoryd.SourceBump, Objective: "Move go to 1.26.11"}
	if err := w.pg.CreateTask(ctx, bump); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.RoutineRunFiled(ctx, codeProject, "weekly-bump", runs[0].Run, bump.ID, 71, ""); err != nil {
		t.Fatal(err)
	}
	if err := w.r.RoutineRunFailed(ctx, in, "the loop failed"); err != nil {
		t.Fatal(err)
	}
	runs = w.runs(codeProject, "weekly-bump")
	if len(runs) != 1 || runs[0].Outcome != "failed" || runs[0].TaskID != bump.ID || runs[0].Ended.IsZero() {
		t.Fatalf("the run rows %+v, want the bump's run failed", runs)
	}
}
