package upkeep_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

// The factory's clocks are Temporal's: Reconcile makes its routine
// schedules exactly the tree's cron triggers, every routine's state row
// written first for the merge pass to bump.
func TestReconcileMakesTheSchedulesTheTreeCrons(t *testing.T) {
	w := newWorld(t, fixtureTree(t), nil)
	sched := &fakeSchedules{have: map[string]upkeep.ScheduleSpec{"routine/sf/old/0": {ID: "routine/sf/old/0", Cron: "0 0 * * *"}}}
	if err := w.routines(sched).Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, ok := sched.have["routine/sf/old/0"]; ok {
		t.Fatal("a schedule no longer in the tree stayed")
	}
	bump := sched.have["routine/"+codeProject+"/weekly-bump/0"]
	want := activityio.RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron"}
	if bump.Cron != "0 6 * * 1" || bump.TimeZone != "Europe/Berlin" || bump.CatchupWindow != 24*time.Hour || !reflect.DeepEqual(bump.Input, want) {
		t.Fatalf("the bump's schedule %+v, want cron 0 6 * * 1 in Berlin with the cron input", bump)
	}
	pass := sched.have["routine//template-pass/0"]
	if pass.Cron != "3 * * * *" || !reflect.DeepEqual(pass.Input, activityio.RoutineRunInput{Routine: "template-pass", Trigger: "cron"}) {
		t.Fatalf("the template pass's schedule %+v", pass)
	}
	// the audit counts merges and the template pass's second trigger is an
	// event: neither is a clock
	if len(sched.have) != 2 {
		t.Fatalf("schedules %v, want the bump's and the template pass's alone", sched.have)
	}
	for _, key := range [][2]string{{codeProject, "weekly-bump"}, {codeProject, "audit"}, {"", "template-pass"}} {
		if _, err := w.pg.RoutineState(t.Context(), key[0], key[1]); err != nil {
			t.Errorf("no state row for %v: %v", key, err)
		}
	}

	// the tree as it is changes nothing
	updates, deletes := sched.updates, sched.deletes
	if err := w.routines(sched).Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if sched.updates != updates || sched.deletes != deletes {
		t.Fatalf("an unchanged tree wrote %d updates and %d deletes", sched.updates-updates, sched.deletes-deletes)
	}

	// an edit updates in place, and a skip rule catches up only 10 s
	w.tree.Projects[codeProject].Routines[0].Schedule[0].Cron = "0 7 * * 1"
	w.tree.Projects[codeProject].Routines[0].Missed = policy.MissedSkip
	w.setTree()
	if err := w.routines(sched).Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := sched.have["routine/"+codeProject+"/weekly-bump/0"]
	if got.Cron != "0 7 * * 1" || got.CatchupWindow != 10*time.Second {
		t.Fatalf("the edited schedule %+v, want the new cron and the 10 s window", got)
	}
	if sched.updates != updates+1 {
		t.Fatalf("%d updates, want one", sched.updates-updates)
	}
}
