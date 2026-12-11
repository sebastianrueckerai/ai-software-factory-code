package routines_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/mocks"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// runEnv is the workflow environment with the run activity scripted and
// its inputs recorded.
func runEnv(t *testing.T, res factoryd.RoutineRunResult, err error) (*testsuite.TestWorkflowEnvironment, *[]factoryd.RoutineRunInput) {
	t.Helper()
	var ts testsuite.WorkflowTestSuite
	env := ts.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(factoryd.RoutineRunWorkflow, workflow.RegisterOptions{Name: "RoutineRunWorkflow"})
	var inputs []factoryd.RoutineRunInput
	env.RegisterActivityWithOptions(func(ctx context.Context, in factoryd.RoutineRunInput) (factoryd.RoutineRunResult, error) {
		inputs = append(inputs, in)
		return res, err
	}, activity.RegisterOptions{Name: factoryd.ActivityRoutineRun})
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
			env, inputs := runEnv(t, factoryd.RoutineRunResult{Outcome: "filed"}, nil)
			if err := set(env); err != nil {
				t.Fatal(err)
			}
			env.ExecuteWorkflow("RoutineRunWorkflow", factoryd.RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron",
				Due: time.Date(2026, 10, 1, 9, 30, 0, 0, time.UTC)})
			if env.GetWorkflowError() != nil || len(*inputs) != 1 || !(*inputs)[0].Due.Equal(scheduled) {
				t.Fatalf("err %v inputs %+v, want one run due %v", env.GetWorkflowError(), *inputs, scheduled)
			}
		})
	}
}

// A run with no due time would share its store key with every other such
// run of the routine: it fails before its activity, not retried.
func TestARunWithoutADueFailsBeforeItRuns(t *testing.T) {
	env, inputs := runEnv(t, factoryd.RoutineRunResult{Outcome: "filed"}, nil)
	env.ExecuteWorkflow("RoutineRunWorkflow", factoryd.RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron"})
	var app *temporal.ApplicationError
	if err := env.GetWorkflowError(); !errors.As(err, &app) || !app.NonRetryable() || len(*inputs) != 0 {
		t.Fatalf("err %v inputs %+v, want a non-retryable failure and no run", env.GetWorkflowError(), *inputs)
	}
}

// A run whose activity failed for good is recorded by the workflow's
// failure activity with the error's words; a run that filed its card
// stays open with it.
func TestAFailedRunIsRecordedByTheWorkflow(t *testing.T) {
	w := newWorld(t, bumpAsHuman(t), nil)
	run := func(in factoryd.RoutineRunInput, failure error) error {
		var ts testsuite.WorkflowTestSuite
		env := ts.NewTestWorkflowEnvironment()
		env.RegisterWorkflowWithOptions(factoryd.RoutineRunWorkflow, workflow.RegisterOptions{Name: "RoutineRunWorkflow"})
		env.RegisterActivityWithOptions(func(context.Context, factoryd.RoutineRunInput) (factoryd.RoutineRunResult, error) {
			return factoryd.RoutineRunResult{}, failure
		}, activity.RegisterOptions{Name: factoryd.ActivityRoutineRun})
		env.RegisterActivityWithOptions(w.r.RoutineRunFailed, activity.RegisterOptions{Name: factoryd.ActivityRoutineRunFailed})
		env.ExecuteWorkflow("RoutineRunWorkflow", in)
		return env.GetWorkflowError()
	}
	in := factoryd.RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: at}
	if err := run(in, errors.New("routine weekly-bump: no project in the store")); err == nil {
		t.Fatal("the workflow did not fail")
	}
	runs := w.runs(codeProject, "weekly-bump")
	if len(runs) != 1 || runs[0].Run != 1 || runs[0].Outcome != "failed" || runs[0].Ended.IsZero() ||
		runs[0].Note != "routine weekly-bump: no project in the store" {
		t.Fatalf("the run rows %+v, want run 1 failed with the error's words", runs)
	}
	if ev := w.events(); len(ev) != 1 || ev[0].detail["outcome"] != "failed" || ev[0].detail["poke"] != nil {
		t.Fatalf("the events %+v, want the one failed and no poke", ev)
	}

	// a run that filed its card stays open: the card owns the end
	if _, err := w.run(codeProject, "weekly-bump", "cron", at.Add(7*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	card := w.oneCard()
	if err := w.r.RoutineRunFailed(t.Context(), factoryd.RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: at.Add(7 * 24 * time.Hour)}, "the forge is down"); err != nil {
		t.Fatal(err)
	}
	runs = w.runs(codeProject, "weekly-bump")
	if len(runs) != 2 || runs[1].Outcome != "filed" || runs[1].TaskID != card.ID || !runs[1].Ended.IsZero() {
		t.Fatalf("the run rows %+v, want the filed run open with its card", runs)
	}
}

// A run starts keyed on its due time: a second start for the same due
// meets the first and is no error, and any other refusal comes back.
func TestStartRoutineRunIsKeyedOnTheDueTime(t *testing.T) {
	c := &mocks.Client{}
	var opts client.StartWorkflowOptions
	in := factoryd.RoutineRunInput{Project: codeProject, Routine: "audit", Trigger: "merges", Due: time.Date(2026, 10, 13, 6, 0, 0, 0, time.FixedZone("CEST", 2*3600))}
	c.On("ExecuteWorkflow", mock.Anything, mock.Anything, "RoutineRunWorkflow", in).
		Run(func(args mock.Arguments) { opts = args.Get(1).(client.StartWorkflowOptions) }).
		Return(nil, serviceerror.NewWorkflowExecutionAlreadyStarted("done already", "", ""))
	if err := (factoryd.TemporalWorkflows{Client: c}).StartRoutineRun(context.Background(), in); err != nil {
		t.Fatalf("StartRoutineRun = %v, want an already-started refusal to be success", err)
	}
	if opts.ID != "routine/"+codeProject+"/audit/20261013T040000" || opts.TaskQueue != factoryd.TaskQueue ||
		opts.WorkflowIDReusePolicy != enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE_FAILED_ONLY || !opts.WorkflowExecutionErrorWhenAlreadyStarted {
		t.Fatalf("the start options %+v, want the ID keyed on the due time in UTC", opts)
	}

	down := &mocks.Client{}
	down.On("ExecuteWorkflow", mock.Anything, mock.Anything, "RoutineRunWorkflow", in).Return(nil, serviceerror.NewUnavailable("frontend down"))
	var unavailable *serviceerror.Unavailable
	if err := (factoryd.TemporalWorkflows{Client: down}).StartRoutineRun(context.Background(), in); !errors.As(err, &unavailable) {
		t.Fatalf("StartRoutineRun = %v, want the frontend's refusal", err)
	}
	if got := factoryd.RoutineRunID(in); got != "routine/"+codeProject+"/audit/20261013T040000" {
		t.Fatalf("the workflow ID %q, want the due time's", got)
	}
}
