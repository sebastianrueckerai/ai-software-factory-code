package routines_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// bumpAsHuman is the fixture tree with the weekly bump filed for a person:
// the routine the run rules are tested on.
func bumpAsHuman(t *testing.T) policy.Tree {
	t.Helper()
	tr := fixtureTree(t)
	bump, _ := tr.Routine(codeProject, "weekly-bump")
	bump.Files = policy.FilesHuman
	return withRoutines(tr, codeProject, bump, mustRoutine(t, tr, codeProject, "audit"))
}

func mustRoutine(t *testing.T, tr policy.Tree, project, name string) policy.Routine {
	t.Helper()
	rt, ok := tr.Routine(project, name)
	if !ok {
		t.Fatalf("no routine %s/%s", project, name)
	}
	return rt
}

// A member's Skip once arms the routine's next scheduled run, the run
// consumes it — it ends skipped by its member, files nothing and pokes
// nobody, the mark gone — a Run now leaves the mark to the cron run after,
// the undo clears it, and an on-demand routine refuses with no run to skip.
func TestASkipOnceIsTakenByTheNextScheduledRun(t *testing.T) {
	w := newWorld(t, bumpAsHuman(t), nil)
	svc := w.routines(&fakeSchedules{})
	ctx := t.Context()

	// the press arms under the routine's key
	if err := svc.Skip(ctx, codeProject, "weekly-bump", true, "sebastian"); err != nil {
		t.Fatal(err)
	}
	st, err := w.pg.RoutineState(ctx, codeProject, "weekly-bump")
	if err != nil || !st.SkipNext || st.SkipBy != "sebastian" {
		t.Fatalf("the press left %+v (%v), want the mark with who set it", st, err)
	}

	// the cron run takes it: skipped by its member, nothing filed, no poke
	res, err := w.run(codeProject, "weekly-bump", "cron", at)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != "skipped" || res.Note != "skipped once by sebastian" || res.TaskID != "" {
		t.Fatalf("the armed run %+v, want it skipped by sebastian with no card", res)
	}
	if runs := w.runs(codeProject, "weekly-bump"); len(runs) != 1 || runs[0].Outcome != "skipped" || runs[0].Ended.IsZero() {
		t.Fatalf("the run's row %+v, want one skipped and ended", runs)
	}
	if cards := w.events(); len(cards) != 1 || cards[0].detail["poke"] != nil {
		t.Fatalf("the run's events %+v, want the one run event with no poke", cards)
	}
	if st, _ := w.pg.RoutineState(ctx, codeProject, "weekly-bump"); st.SkipNext || st.SkipBy != "" {
		t.Fatalf("the mark stayed: %+v", st)
	}

	// a Run now leaves a pending mark to the cron run it was set for
	if err := svc.Skip(ctx, codeProject, "weekly-bump", true, "sebastian"); err != nil {
		t.Fatal(err)
	}
	if res, err := w.run(codeProject, "weekly-bump", factoryd.TriggerRunNow, at.Add(time.Minute)); err != nil ||
		res.Outcome != "filed" || res.TaskID == "" {
		t.Fatalf("the Run now %+v (%v), want it filed", res, err)
	}
	if st, _ := w.pg.RoutineState(ctx, codeProject, "weekly-bump"); !st.SkipNext || st.SkipBy != "sebastian" {
		t.Fatalf("the Run now took the mark: %+v", st)
	}
	if res, err := w.run(codeProject, "weekly-bump", "cron", at.Add(7*24*time.Hour)); err != nil ||
		res.Outcome != "skipped" || res.Note != "skipped once by sebastian" {
		t.Fatalf("the cron run after %+v (%v), want it skipped", res, err)
	}

	// the undo clears the mark
	if err := svc.Skip(ctx, codeProject, "weekly-bump", false, "sebastian"); err != nil {
		t.Fatal(err)
	}
	if st, _ := w.pg.RoutineState(ctx, codeProject, "weekly-bump"); st.SkipNext || st.SkipBy != "" {
		t.Fatalf("the undo left %+v", st)
	}
}

// A routine that runs on demand has no next run to skip: the press refuses
// and writes nothing.
func TestAnOnDemandRoutineRefusesASkip(t *testing.T) {
	tr := bumpAsHuman(t)
	bump, _ := tr.Routine(codeProject, "weekly-bump")
	bump.Schedule = nil
	w := newWorld(t, withRoutines(tr, codeProject, bump, mustRoutine(t, tr, codeProject, "audit")), nil)
	svc := w.routines(&fakeSchedules{})
	if err := svc.Skip(t.Context(), codeProject, "weekly-bump", true, "sebastian"); err != factoryd.ErrOnDemand {
		t.Fatalf("the skip = %v, want the on-demand refusal", err)
	}
	if states, err := w.pg.RoutineStates(t.Context(), codeProject); err != nil || len(states) != 0 {
		t.Fatalf("the refused press wrote %+v (%v)", states, err)
	}
	// the undo stands: a mark set while the schedule stood can still be cleared
	if err := svc.Skip(t.Context(), codeProject, "weekly-bump", false, "sebastian"); err != nil {
		t.Fatalf("the undo: %v", err)
	}
}
