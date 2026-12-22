package upkeep_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

// runEnv is the workflow environment with the run activity scripted and
// its inputs recorded.
func runEnv(t *testing.T, res upkeep.RoutineRunResult, err error) (*testsuite.TestWorkflowEnvironment, *[]activityio.RoutineRunInput) {
	t.Helper()
	var ts testsuite.WorkflowTestSuite
	env := ts.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(upkeep.RoutineRunWorkflow, workflow.RegisterOptions{Name: "RoutineRunWorkflow"})
	var inputs []activityio.RoutineRunInput
	env.RegisterActivityWithOptions(func(ctx context.Context, in activityio.RoutineRunInput) (upkeep.RoutineRunResult, error) {
		inputs = append(inputs, in)
		return res, err
	}, activity.RegisterOptions{Name: upkeep.ActivityRoutineRun})
	return env, &inputs
}

// A schedule's run is due at the time the schedule set on it — the typed
// attribute and the untyped one alike — and runs its activity once.
func TestARunIsDueWhenTheScheduleSetIt(t *testing.T) {
	scheduled := time.Date(2026, 10, 13, 4, 0, 0, 0, time.UTC)
	for name, set := range map[string]func(env *testsuite.TestWorkflowEnvironment) error{
		"typed": func(env *testsuite.TestWorkflowEnvironment) error {
			return env.SetTypedSearchAttributesOnStart(temporal.NewSearchAttributes(
				temporal.NewSearchAttributeKeyTime("TemporalScheduledStartTime").ValueSet(scheduled)))
		},
		"untyped": func(env *testsuite.TestWorkflowEnvironment) error {
			//lint:ignore SA1019 the untyped setter is the only way to start without type metadata
			return env.SetSearchAttributesOnStart(map[string]any{"TemporalScheduledStartTime": scheduled})
		},
	} {
		t.Run(name, func(t *testing.T) {
			env, inputs := runEnv(t, upkeep.RoutineRunResult{Outcome: "filed"}, nil)
			if err := set(env); err != nil {
				t.Fatal(err)
			}
			env.ExecuteWorkflow("RoutineRunWorkflow", activityio.RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron",
				Due: time.Date(2026, 10, 1, 9, 30, 0, 0, time.UTC)})
			if env.GetWorkflowError() != nil || len(*inputs) != 1 || !(*inputs)[0].Due.Equal(scheduled) {
				t.Fatalf("err %v inputs %+v, want one run due %v", env.GetWorkflowError(), *inputs, scheduled)
			}
		})
	}
}

// A run whose activity keeps failing is tried five times, then recorded
// by the workflow's failure activity with the error's words, and files one
// human card that names the error; a second failed run files none while
// that card waits. A run that filed its card stays open with it.
func TestAFailedRunIsRecordedByTheWorkflow(t *testing.T) {
	w := newWorld(t, bumpAsHuman(t), nil)
	tries := 0
	run := func(in activityio.RoutineRunInput, failure error) error {
		var ts testsuite.WorkflowTestSuite
		env := ts.NewTestWorkflowEnvironment()
		env.RegisterWorkflowWithOptions(upkeep.RoutineRunWorkflow, workflow.RegisterOptions{Name: "RoutineRunWorkflow"})
		env.RegisterActivityWithOptions(func(context.Context, activityio.RoutineRunInput) (upkeep.RoutineRunResult, error) {
			tries++
			return upkeep.RoutineRunResult{}, failure
		}, activity.RegisterOptions{Name: upkeep.ActivityRoutineRun})
		env.RegisterActivityWithOptions(w.r.RoutineRunFailed, activity.RegisterOptions{Name: upkeep.ActivityRoutineRunFailed})
		env.ExecuteWorkflow("RoutineRunWorkflow", in)
		return env.GetWorkflowError()
	}
	in := activityio.RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: at}
	if err := run(in, errors.New("the read is longer than its limit")); err == nil {
		t.Fatal("the workflow did not fail")
	}
	if tries != 5 {
		t.Fatalf("the activity ran %d times, want 5", tries)
	}
	runs := w.runs(codeProject, "weekly-bump")
	if len(runs) != 1 || runs[0].Run != 1 || runs[0].Outcome != "failed" || runs[0].Ended.IsZero() {
		t.Fatalf("the run rows %+v, want run 1 ended failed", runs)
	}
	if ev := w.events(); len(ev) != 1 || ev[0]["outcome"] != "failed" || ev[0]["poke"] != nil {
		t.Fatalf("the events %+v, want the one failed and no poke", ev)
	}
	failed := w.oneCard()
	if failed.Kind != "human" || failed.Source != kernel.SourceRoutine ||
		!strings.Contains(failed.Objective, "The routine weekly-bump failed: fix its cause, then run it again?") ||
		!strings.Contains(failed.Objective, "The error: the read is longer than its limit") {
		t.Fatalf("the failure card = %s %s %q, want a human routine card naming the error", failed.Kind, failed.Source, failed.Objective)
	}
	if err := run(activityio.RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: at.Add(time.Hour)}, errors.New("the read is longer than its limit")); err == nil {
		t.Fatal("the second workflow did not fail")
	}
	if again := w.oneCard(); again.ID != failed.ID {
		t.Fatalf("the second failed run filed %s beside %s, want the one card", again.ID, failed.ID)
	}

	// a run that filed its card stays open: the card owns the end
	if _, err := w.run(codeProject, "weekly-bump", "cron", at.Add(7*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	runs = w.runs(codeProject, "weekly-bump")
	if len(runs) != 3 || runs[2].Outcome != "filed" || runs[2].TaskID == "" || runs[2].TaskID == failed.ID {
		t.Fatalf("the run rows %+v, want run 3 filed with a card of its own", runs)
	}
	if err := w.r.RoutineRunFailed(t.Context(), activityio.RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: at.Add(7 * 24 * time.Hour)}, "the forge is down"); err != nil {
		t.Fatal(err)
	}
	runs = w.runs(codeProject, "weekly-bump")
	if len(runs) != 3 || runs[2].Outcome != "filed" || !runs[2].Ended.IsZero() {
		t.Fatalf("the run rows %+v, want the filed run open with its card", runs)
	}
}
