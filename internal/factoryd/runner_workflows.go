package factoryd

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	workflowservice "go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// Workflows starts and signals task workflows and starts routines' runs.
// The intake paths depend on this seam, not on the Temporal client.
type Workflows interface {
	Start(ctx context.Context, taskID string) error
	Signal(ctx context.Context, taskID, name string, sig activityio.TaskSignal) error
	// Reopen starts a new run of the task's workflow after any end, with
	// signal when it is not "".
	Reopen(ctx context.Context, taskID, signal string, sig activityio.TaskSignal) error
	StartRoutineRun(ctx context.Context, in activityio.RoutineRunInput) error
	// Terminate ends the task's running workflow with reason; a task with no
	// workflow is not an error. With a runID it ends that run alone: a run
	// started since is left be.
	Terminate(ctx context.Context, taskID, runID, reason string) error
	// RunningRuns are the TaskWorkflow runs that run now, from one list.
	RunningRuns(ctx context.Context) ([]activityio.RunningRun, error)
	// Alive reports whether the task's workflow runs now.
	Alive(ctx context.Context, taskID string) (bool, error)
	// ExecutionStatus is the status of the workflow execution workflowID,
	// runID: one of ExecutionRunning, ExecutionDone, ExecutionDead and
	// ExecutionGone.
	ExecutionStatus(ctx context.Context, workflowID, runID string) (string, error)
}

// TemporalWorkflows is Workflows against a Temporal frontend.
type TemporalWorkflows struct {
	Client client.Client
}

// Start starts the task's workflow. The workflow id is the idempotency key:
// a start while it runs, or after it completed, is refused by Temporal and
// is not an error here. A workflow that failed, timed out or was
// terminated may be started again, so the heal pass can pick up its task
// (terminating a workflow therefore does not cancel a task: closing its
// issue does).
func (w TemporalWorkflows) Start(ctx context.Context, taskID string) error {
	_, err := w.Client.ExecuteWorkflow(ctx, startOptions(taskID), "TaskWorkflow", taskID)
	var started *serviceerror.WorkflowExecutionAlreadyStarted
	if errors.As(err, &started) {
		return nil
	}
	if err == nil {
		log.Printf("task %s: workflow %s started", taskID, kernel.WorkflowID(taskID))
	}
	return err
}

// Signal delivers a signal to the task's workflow, starting it when no run
// exists (after a failure or termination), so a signal is never lost; the
// new run reconciles from Forgejo before it acts. A completed workflow has
// nothing left to decide: no-op. Each attempt runs under signalTimeout and
// an unreachable or slow frontend is retried once, so a blip costs a press
// ten seconds, not the press.
func (w TemporalWorkflows) Signal(ctx context.Context, taskID, name string, sig activityio.TaskSignal) error {
	var err error
	for attempt := 1; attempt <= 2; attempt++ {
		attemptCtx, cancel := context.WithTimeout(ctx, signalTimeout)
		_, err = w.Client.SignalWithStartWorkflow(attemptCtx, kernel.WorkflowID(taskID), name, sig, startOptions(taskID), "TaskWorkflow", taskID)
		cancel()
		var started *serviceerror.WorkflowExecutionAlreadyStarted
		if errors.As(err, &started) {
			log.Printf("task %s: signal %s: workflow already completed", taskID, name)
			return nil
		}
		if err == nil {
			log.Printf("task %s: signal %s from %s delivered", taskID, name, sig.Author)
			return nil
		}
		if ctx.Err() != nil || attempt == 2 || !retryableSignal(err) {
			break
		}
		log.Printf("task %s: signal %s: %s, retrying once", taskID, name, MaskedErr(err))
	}
	return err
}

// SignalRunning delivers a signal to the task's running workflow and starts
// nothing. A workflow that ended or never existed has no wait to wake:
// delivered. Each attempt runs under signalTimeout and is retried once as
// Signal does.
func (w TemporalWorkflows) SignalRunning(ctx context.Context, taskID, name string) error {
	var err error
	for attempt := 1; attempt <= 2; attempt++ {
		attemptCtx, cancel := context.WithTimeout(ctx, signalTimeout)
		err = w.Client.SignalWorkflow(attemptCtx, kernel.WorkflowID(taskID), "", name, activityio.TaskSignal{Author: "factoryd"})
		cancel()
		var missing *serviceerror.NotFound
		if err == nil || errors.As(err, &missing) {
			return nil
		}
		if ctx.Err() != nil || attempt == 2 || !retryableSignal(err) {
			break
		}
		log.Printf("task %s: signal %s: %s, retrying once", taskID, name, MaskedErr(err))
	}
	return err
}

// Reopen starts a new run of the task's workflow, whatever ended the last
// one: a plan's replan, or a direct card's that already ended. With
// signal, the run starts with it (SignalWithStartWorkflow), and a run
// that runs takes the signal; without, a run that runs is not an error.
func (w TemporalWorkflows) Reopen(ctx context.Context, taskID, signal string, sig activityio.TaskSignal) error {
	opts := startOptions(taskID)
	opts.WorkflowIDReusePolicy = enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE
	var err error
	if signal != "" {
		_, err = w.Client.SignalWithStartWorkflow(ctx, kernel.WorkflowID(taskID), signal, sig, opts, "TaskWorkflow", taskID)
	} else {
		_, err = w.Client.ExecuteWorkflow(ctx, opts, "TaskWorkflow", taskID)
	}
	var started *serviceerror.WorkflowExecutionAlreadyStarted
	if errors.As(err, &started) {
		return nil
	}
	if err == nil {
		log.Printf("task %s: workflow %s reopened", taskID, kernel.WorkflowID(taskID))
	}
	return err
}

// StartRoutineRun starts a routine's run. A start for a due time whose run
// completed or still runs is refused by Temporal and is not an error here.
// One whose workflow failed starts, but the failed run's row is final: the
// restart returns its outcome. Run now is the human's retry.
func (w TemporalWorkflows) StartRoutineRun(ctx context.Context, in activityio.RoutineRunInput) error {
	_, err := w.Client.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                                       RoutineRunID(in),
		TaskQueue:                                TaskQueue,
		WorkflowIDReusePolicy:                    enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE_FAILED_ONLY,
		WorkflowExecutionErrorWhenAlreadyStarted: true,
	}, "RoutineRunWorkflow", in)
	var started *serviceerror.WorkflowExecutionAlreadyStarted
	if errors.As(err, &started) {
		return nil
	}
	return err
}

// StartFollowMove starts the move of in's part. Its memo holds the input,
// which RunningFollowMove reads back.
func (w TemporalWorkflows) StartFollowMove(ctx context.Context, in FollowMoveInput) error {
	_, err := w.Client.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                                       FollowMoveID(in.Project, in.Part),
		TaskQueue:                                TaskQueue,
		Memo:                                     map[string]any{followMemoMove: in},
		WorkflowExecutionErrorWhenAlreadyStarted: true,
	}, "FollowMove", in)
	var started *serviceerror.WorkflowExecutionAlreadyStarted
	if errors.As(err, &started) {
		return fmt.Errorf("a move of part %s of project %s runs already", in.Part, in.Project)
	}
	return err
}

// RunningFollowMove is the move of project's part that runs and has not
// reached its end: a move past its judgment marks its memo, so the run it
// starts next is not held by the workflow that is just ending.
func (w TemporalWorkflows) RunningFollowMove(ctx context.Context, project, part string) (FollowMoveInput, bool, error) {
	d, err := w.Client.DescribeWorkflowExecution(ctx, FollowMoveID(project, part), "")
	var missing *serviceerror.NotFound
	if errors.As(err, &missing) {
		return FollowMoveInput{}, false, nil
	}
	if err != nil {
		return FollowMoveInput{}, false, err
	}
	info := d.GetWorkflowExecutionInfo()
	if info.GetStatus() != enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING {
		return FollowMoveInput{}, false, nil
	}
	fields := info.GetMemo().GetFields()
	if _, ended := fields[FollowMemoEnded]; ended {
		return FollowMoveInput{}, false, nil
	}
	var in FollowMoveInput
	if p, ok := fields[followMemoMove]; ok {
		if err := converter.GetDefaultDataConverter().FromPayload(p, &in); err != nil {
			return FollowMoveInput{}, false, err
		}
	}
	return in, true, nil
}

// Terminate ends the task's running workflow with reason. A workflow that is
// missing or ended already is as ended as asked.
func (w TemporalWorkflows) Terminate(ctx context.Context, taskID, runID, reason string) error {
	err := w.Client.TerminateWorkflow(ctx, kernel.WorkflowID(taskID), runID, reason)
	var missing *serviceerror.NotFound
	if errors.As(err, &missing) {
		return nil
	}
	return err
}

// RunningRuns lists the TaskWorkflow runs that run now.
func (w TemporalWorkflows) RunningRuns(ctx context.Context) ([]activityio.RunningRun, error) {
	var runs []activityio.RunningRun
	var token []byte
	for {
		res, err := w.Client.ListWorkflow(ctx, &workflowservice.ListWorkflowExecutionsRequest{
			Query: `WorkflowType = "TaskWorkflow" AND ExecutionStatus = "Running"`, NextPageToken: token})
		if err != nil {
			return nil, err
		}
		for _, e := range res.GetExecutions() {
			runs = append(runs, activityio.RunningRun{TaskID: strings.TrimPrefix(e.GetExecution().GetWorkflowId(), kernel.WorkflowID("")), RunID: e.GetExecution().GetRunId()})
		}
		if token = res.GetNextPageToken(); len(token) == 0 {
			return runs, nil
		}
	}
}

// SignalGate hands a machine gate's trip to the workflow running it.
func (w TemporalWorkflows) SignalGate(ctx context.Context, workflowID string, trip gateresults.GateTrip) error {
	return w.Client.SignalWorkflow(ctx, workflowID, "", gateresults.SignalGateBound, trip)
}

// LastFailure is the last failure of the workflow's pending activity run
// activityID, "" when it has none or is not pending.
func (w TemporalWorkflows) LastFailure(ctx context.Context, workflowID, activityID string) (string, error) {
	res, err := w.Client.DescribeWorkflowExecution(ctx, workflowID, "")
	if err != nil {
		return "", err
	}
	for _, a := range res.GetPendingActivities() {
		if a.GetActivityId() == activityID {
			return a.GetLastFailure().GetMessage(), nil
		}
	}
	return "", nil
}

// Alive: the task's workflow is running now. A workflow that is missing,
// completed, failed or terminated is not; a Temporal error is an error.
func (w TemporalWorkflows) Alive(ctx context.Context, taskID string) (bool, error) {
	status, err := w.runStatus(ctx, taskID)
	return status == enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING, err
}

func (w TemporalWorkflows) ExecutionStatus(ctx context.Context, workflowID, runID string) (string, error) {
	res, err := w.Client.DescribeWorkflowExecution(ctx, workflowID, runID)
	var missing *serviceerror.NotFound
	if errors.As(err, &missing) {
		return ExecutionGone, nil
	}
	if err != nil {
		return "", err
	}
	switch res.GetWorkflowExecutionInfo().GetStatus() {
	case enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING:
		return ExecutionRunning, nil
	case enumspb.WORKFLOW_EXECUTION_STATUS_COMPLETED:
		return ExecutionDone, nil
	}
	return ExecutionDead, nil
}

// Completed: the task's last workflow run completed. One that is missing,
// running, failed or terminated did not; a Temporal error is an error.
func (w TemporalWorkflows) Completed(ctx context.Context, taskID string) (bool, error) {
	status, err := w.runStatus(ctx, taskID)
	return status == enumspb.WORKFLOW_EXECUTION_STATUS_COMPLETED, err
}

// runStatus is the status of the task's last workflow run, unspecified
// when it has none.
func (w TemporalWorkflows) runStatus(ctx context.Context, taskID string) (enumspb.WorkflowExecutionStatus, error) {
	res, err := w.Client.DescribeWorkflowExecution(ctx, kernel.WorkflowID(taskID), "")
	var missing *serviceerror.NotFound
	if errors.As(err, &missing) {
		return enumspb.WORKFLOW_EXECUTION_STATUS_UNSPECIFIED, nil
	}
	if err != nil {
		return enumspb.WORKFLOW_EXECUTION_STATUS_UNSPECIFIED, err
	}
	return res.GetWorkflowExecutionInfo().GetStatus(), nil
}
