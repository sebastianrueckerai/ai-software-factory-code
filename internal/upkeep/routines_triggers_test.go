package upkeep_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

// The event triggers start the tree's routines with their trigger: the
// configuration version due when it came into force (the factory's
// template pass once, though a project runs it too), the push of a main
// for the project's own, Run now due now — and a routine the project does
// not run refuses without writing a row.
func TestTheEventTriggersStartTheRoutines(t *testing.T) {
	w := newWorld(t, fixtureTree(t), func(tr *policy.Tree) {
		*tr = withRoutines(*tr, "linkshort", policy.Routine{Name: "smoke", Title: "Smoke", Files: policy.FilesReport,
			Schedule: []policy.Trigger{{On: policy.OnPushMain}, {On: policy.OnConfigurationVersion}}})
	})
	svc := w.routines(&fakeSchedules{})
	ctx := t.Context()
	v := w.v

	// the configuration version starts the factory's template pass due at
	// the activation, and each project's own once
	if err := svc.ConfigurationVersion(ctx); err != nil {
		t.Fatal(err)
	}
	want := []activityio.RoutineRunInput{
		{Routine: "template-pass", Trigger: "configuration-version", Due: v.ActivatedAt},
		{Project: "linkshort", Routine: "smoke", Trigger: "configuration-version", Due: v.ActivatedAt},
	}
	if fmt.Sprint(w.wf.runs) != fmt.Sprint(want) {
		t.Fatalf("the version started %+v, want %+v", w.wf.runs, want)
	}

	// the push starts the pushed project's push routines alone
	w.wf.runs = nil
	for _, project := range []string{"linkshort", codeProject, "no-such-project"} {
		if err := svc.MainPushed(ctx, project); err != nil {
			t.Fatalf("%s: %v", project, err)
		}
	}
	want = []activityio.RoutineRunInput{{Project: "linkshort", Routine: "smoke", Trigger: "push-main", Due: at}}
	if fmt.Sprint(w.wf.runs) != fmt.Sprint(want) {
		t.Fatalf("the push started %+v, want %+v", w.wf.runs, want)
	}

	// Run now starts the routine the board names, a project's view of the
	// factory's template pass starting the factory's
	w.wf.runs = nil
	for _, c := range [][2]string{{codeProject, "audit"}, {"linkshort", "template-pass"}, {"", "template-pass"}} {
		if err := svc.RunNow(ctx, c[0], c[1]); err != nil {
			t.Fatalf("Run now %v: %v", c, err)
		}
	}
	want = []activityio.RoutineRunInput{
		{Project: codeProject, Routine: "audit", Trigger: "run-now", Due: at},
		{Routine: "template-pass", Trigger: "run-now", Due: at},
		{Routine: "template-pass", Trigger: "run-now", Due: at},
	}
	if fmt.Sprint(w.wf.runs) != fmt.Sprint(want) {
		t.Fatalf("Run now started %+v, want %+v", w.wf.runs, want)
	}

	// a routine the project does not run refuses without starting or writing
	for _, c := range [][2]string{{"demo-app", "template-pass"}, {codeProject, "nightly"}, {"", "audit"}} {
		if err := svc.RunNow(ctx, c[0], c[1]); !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("Run now %v = %v, want not found", c, err)
		}
	}
	if len(w.wf.runs) != 3 {
		t.Fatalf("the refusals started %+v", w.wf.runs[3:])
	}
	if states, err := w.pg.RoutineStates(ctx, "demo-app"); err != nil || len(states) != 0 {
		t.Fatalf("a refusal wrote %+v (%v)", states, err)
	}
}
