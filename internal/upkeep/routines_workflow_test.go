package upkeep_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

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

// A run whose activity failed for good is recorded by the workflow's
// failure activity with the error's words; a run that filed its card
// stays open with it.
func TestAFailedRunIsRecordedByTheWorkflow(t *testing.T) {
	w := newWorld(t, bumpAsHuman(t), nil)
	run := func(in activityio.RoutineRunInput, failure error) error {
		var ts testsuite.WorkflowTestSuite
		env := ts.NewTestWorkflowEnvironment()
		env.RegisterWorkflowWithOptions(upkeep.RoutineRunWorkflow, workflow.RegisterOptions{Name: "RoutineRunWorkflow"})
		env.RegisterActivityWithOptions(func(context.Context, activityio.RoutineRunInput) (upkeep.RoutineRunResult, error) {
			return upkeep.RoutineRunResult{}, failure
		}, activity.RegisterOptions{Name: upkeep.ActivityRoutineRun})
		env.RegisterActivityWithOptions(w.r.RoutineRunFailed, activity.RegisterOptions{Name: upkeep.ActivityRoutineRunFailed})
		env.ExecuteWorkflow("RoutineRunWorkflow", in)
		return env.GetWorkflowError()
	}
	in := activityio.RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: at}
	if err := run(in, errors.New("routine weekly-bump: no project in the store")); err == nil {
		t.Fatal("the workflow did not fail")
	}
	runs := w.runs(codeProject, "weekly-bump")
	if len(runs) != 1 || runs[0].Run != 1 || runs[0].Outcome != "failed" || runs[0].Ended.IsZero() {
		t.Fatalf("the run rows %+v, want run 1 ended failed", runs)
	}
	if ev := w.events(); len(ev) != 1 || ev[0]["outcome"] != "failed" || ev[0]["poke"] != nil {
		t.Fatalf("the events %+v, want the one failed and no poke", ev)
	}

	// a run that filed its card stays open: the card owns the end
	if _, err := w.run(codeProject, "weekly-bump", "cron", at.Add(7*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	card := w.oneCard()
	if err := w.r.RoutineRunFailed(t.Context(), activityio.RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: at.Add(7 * 24 * time.Hour)}, "the forge is down"); err != nil {
		t.Fatal(err)
	}
	runs = w.runs(codeProject, "weekly-bump")
	if len(runs) != 2 || runs[1].Outcome != "filed" || runs[1].TaskID != card.ID || !runs[1].Ended.IsZero() {
		t.Fatalf("the run rows %+v, want the filed run open with its card", runs)
	}
}
