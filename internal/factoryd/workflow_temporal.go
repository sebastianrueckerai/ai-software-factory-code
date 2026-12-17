package factoryd

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// DeliveryRetention is how long a processed webhook delivery id is kept
// for redelivery dedupe.
const DeliveryRetention = 30 * 24 * time.Hour

// Workflows starts and signals task workflows and starts routines' runs.
// The intake paths depend on this seam, not on the Temporal client.
type Workflows interface {
	Start(ctx context.Context, taskID string) error
	Signal(ctx context.Context, taskID, name string, sig TaskSignal) error
	// Reopen starts a new run of the task's workflow after any end, with
	// signal when it is not "".
	Reopen(ctx context.Context, taskID, signal string, sig TaskSignal) error
	StartRoutineRun(ctx context.Context, in RoutineRunInput) error
	// Terminate ends the task's running workflow with reason; a task with no
	// workflow is not an error. With a runID it ends that run alone: a run
	// started since is left be.
	Terminate(ctx context.Context, taskID, runID, reason string) error
	// RunningRuns are the TaskWorkflow runs that run now, from one list.
	RunningRuns(ctx context.Context) ([]RunningRun, error)
	// Alive reports whether the task's workflow runs now.
	Alive(ctx context.Context, taskID string) (bool, error)
	// ExecutionStatus is the status of the workflow execution workflowID,
	// runID: one of ExecutionRunning, ExecutionDone, ExecutionDead and
	// ExecutionGone.
	ExecutionStatus(ctx context.Context, workflowID, runID string) (string, error)
}

// The statuses of a workflow execution, as Workflows.ExecutionStatus names
// them.
const (
	ExecutionRunning = "running" // it runs now
	ExecutionDone    = "done"    // it completed
	ExecutionDead    = "dead"    // it failed, timed out, was cancelled, terminated or went on in a new run
	ExecutionGone    = "gone"    // Temporal holds no execution of that ID
)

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

// signalTimeout bounds one signal attempt. A press waits on its signal, so
// an unreachable frontend must fail the press within the bound, never hang
// it until the server's write timeout kills the response mid flight.
const signalTimeout = 10 * time.Second

// Signal delivers a signal to the task's workflow, starting it when no run
// exists (after a failure or termination), so a signal is never lost; the
// new run reconciles from Forgejo before it acts. A completed workflow has
// nothing left to decide: no-op. Each attempt runs under signalTimeout and
// an unreachable or slow frontend is retried once, so a blip costs a press
// ten seconds, not the press.
func (w TemporalWorkflows) Signal(ctx context.Context, taskID, name string, sig TaskSignal) error {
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
		err = w.Client.SignalWorkflow(attemptCtx, kernel.WorkflowID(taskID), "", name, TaskSignal{Author: "factoryd"})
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

// retryableSignal names the failures one retry can cure: a frontend that
// was unreachable or answered too slowly.
func retryableSignal(err error) bool {
	var unavailable *serviceerror.Unavailable
	var deadline *serviceerror.DeadlineExceeded
	return errors.As(err, &unavailable) || errors.As(err, &deadline) || errors.Is(err, context.DeadlineExceeded)
}

// Reopen starts a new run of the task's workflow, whatever ended the last
// one: a plan's replan, or a direct card's that already ended. With
// signal, the run starts with it (SignalWithStartWorkflow), and a run
// that runs takes the signal; without, a run that runs is not an error.
func (w TemporalWorkflows) Reopen(ctx context.Context, taskID, signal string, sig TaskSignal) error {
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
func (w TemporalWorkflows) StartRoutineRun(ctx context.Context, in RoutineRunInput) error {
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

// FollowMoveID is the workflow ID of the move of project's part: a part
// has one move at a time.
func FollowMoveID(project, part string) string { return "follow/" + project + "/" + part }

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

// RunningRun is a TaskWorkflow run that runs: its task and its run id.
type RunningRun struct{ TaskID, RunID string }

// RunningRuns lists the TaskWorkflow runs that run now.
func (w TemporalWorkflows) RunningRuns(ctx context.Context) ([]RunningRun, error) {
	var runs []RunningRun
	var token []byte
	for {
		res, err := w.Client.ListWorkflow(ctx, &workflowservice.ListWorkflowExecutionsRequest{
			Query: `WorkflowType = "TaskWorkflow" AND ExecutionStatus = "Running"`, NextPageToken: token})
		if err != nil {
			return nil, err
		}
		for _, e := range res.GetExecutions() {
			runs = append(runs, RunningRun{strings.TrimPrefix(e.GetExecution().GetWorkflowId(), kernel.WorkflowID("")), e.GetExecution().GetRunId()})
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

func startOptions(taskID string) client.StartWorkflowOptions {
	return client.StartWorkflowOptions{
		ID:                    kernel.WorkflowID(taskID),
		TaskQueue:             TaskQueue,
		WorkflowIDReusePolicy: enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE_FAILED_ONLY,
		// without this the SDK hands back the running execution as a success
		WorkflowExecutionErrorWhenAlreadyStarted: true,
	}
}

// HealPass starts a workflow for every agent task not yet done or
// failed, except a queued card under the work bound: those start through
// the admission only, one pull per project below in filing order. Main runs it
// at boot and every minute. Starting is idempotent, so
// this heals an intake that stored its task row but failed to start the
// workflow, and a task whose workflow died (in review, or mid-completion)
// before finishing it. For a task waiting on Forgejo (in review or on a
// human) it also re-reads the pull request, issue and comments through
// in.Resync, so a webhook lost while factoryd was down still reaches the
// workflow, and takes in the agent and human issues no webhook turned
// into a task (in.ResyncIssues), and finishes the factory closes it did
// not confirm (in.HealFactoryCloses). It wakes every merge queue's head still
// waiting for its turn, so a lost queue_turn costs at most a pass. A
// project's chat task runs no workflow: the pass leaves it be, and
// neither restarts a merged card, whose workflow ended at its merge: the
// chain poller ends it. An open card whose last run completed (completed)
// gets a new run through Reopen, which Start would refuse: a reopen that
// moved the row but did not start the run.
//
// It also forgets webhook deliveries older than DeliveryRetention, sends
// the case signals no send delivered (resendCaseSignals) and reconciles
// every project's cases (ReconcileCases). A card of a running kind that
// waits on a human with no live ask older than the repository's at_human
// bound gets its ask back (healParkedAsk) through runner. An open report
// task whose card is gone is ended (endOrphanReport).
func HealPass(ctx context.Context, store Store, wf Workflows, in *Intake, completion *Completion, completed func(ctx context.Context, taskID string) (bool, error), runner *Runner) {
	// first, so an answer's own signal reaches its run before the comments
	// the resyncs send again: a run that took the comment first would take it
	// as a plain continue and lose the answer's action
	resendCaseSignals(ctx, store, wf, time.Now())
	if err := store.PruneDeliveries(ctx, DeliveryRetention); err != nil {
		log.Printf("heal pass: prune deliveries: %s", MaskedErr(err))
	}
	if err := in.ResyncIssues(ctx); err != nil {
		log.Printf("heal pass: issues: %s", MaskedErr(err))
	}
	if err := in.HealFactoryCloses(ctx); err != nil {
		log.Printf("heal pass: factory closes: %s", MaskedErr(err))
	}
	// pulls are the projects with queued cards under the work bound: their
	// oldest queued cards start below, once per project, the sweep that
	// re-derives what a missed pull would have started
	pulls := map[string]bool{}
	for _, status := range []string{"queued", "waiting-deps", "running", "in-review", "waiting-agent", "waiting-human", "waiting-poster", "waiting-image", "closing"} {
		tasks, err := store.ListTasksByStatus(ctx, status)
		if err != nil {
			log.Printf("start open workflows: list %s: %s", status, MaskedErr(err))
			continue
		}
		for _, t := range tasks {
			if t.Kind == kernel.KindChat {
				continue
			}
			if t.Kind == "human" {
				// no workflow: only a close to take in
				if err := in.Resync(ctx, t); err != nil {
					log.Printf("heal pass: resync task %s: %s", t.ID, MaskedErr(err))
				}
				continue
			}
			// a report task whose card is gone ends here, and gets no run
			if kernel.IsReport(t) && t.Parent != "" {
				gone, err := cardGone(ctx, store, t)
				if err != nil {
					log.Printf("heal pass: the card of %s task %s: %s", t.Source, t.ID, MaskedErr(err))
					continue
				}
				if gone != "" {
					endOrphanReport(ctx, store, wf, in, completion, completed, t, gone)
					continue
				}
			}
			// a task no workflow can run (its repository is not owner/name)
			// is completed failed here like any failure (credentials
			// revoked, keys blocked, the label mirrored where the repository
			// allows), or it would be restarted every pass
			if _, err := kernel.SplitRepo(t.Repository); err != nil {
				log.Printf("heal pass: task %s failed: %s", t.ID, MaskedErr(err))
				if err := completion.Complete(ctx, t.ID, "failed", "failed", err.Error()); err != nil {
					log.Printf("heal pass: fail task %s: %s", t.ID, MaskedErr(err))
					continue
				}
				taskEnded(ctx, in.Timeline, store, in.Forgejo, wf, t, "failed", err.Error())
				continue
			}
			if status == "queued" {
				if moved, err := in.humanLaneWithoutAgents(ctx, t); err != nil || moved {
					if err != nil {
						log.Printf("heal pass: task %s: %s", t.ID, MaskedErr(err))
					}
					continue
				}
			}
			if !reopenCompleted(ctx, store, wf, completed, t) {
				if status == "queued" && !plans.IsUnbound(t) {
					pulls[t.Repository] = true
					if t.ResumedAt == nil {
						continue
					}
				}
				if err := wf.Start(ctx, t.ID); err != nil {
					log.Printf("start open workflows: task %s: %s", t.ID, MaskedErr(err))
					continue
				}
			}
			if status == "waiting-deps" || status == "in-review" || status == "waiting-human" || status == "waiting-poster" || status == "waiting-image" {
				if err := in.Resync(ctx, t); err != nil {
					log.Printf("heal pass: resync task %s: %s", t.ID, MaskedErr(err))
				}
			}
			if status == "waiting-human" {
				healParkedAsk(ctx, store, runner, in.Policy, t)
			}
			if status == "waiting-deps" {
				healDependencyWait(ctx, store, wf, t)
			}
		}
	}
	for repository := range pulls {
		pullQueued(ctx, store, wf, repository)
	}
	signalQueueHeads(ctx, store, wf)
	healBumpRuns(ctx, store, wf)
	endStrayRuns(ctx, store, wf, in.Policy, time.Now())
	reconcileCases(ctx, store, in.Projects)
}

// healBumpRuns keeps the loop of each bump run in flight alive: its
// execution, which the run's activity named, is started again when it
// ended without ending the run, a failure or a termination of the
// workflow. The loop's activities are safe to run twice, so the new
// execution walks the cards the old one filed, by their IDs, and goes on.
// A loop that completed left no run in flight; one it left is ended
// failed, as no start reaches a completed ID.
func healBumpRuns(ctx context.Context, store Store, wf Workflows) {
	runs, err := store.BumpRunsInFlight(ctx)
	if err != nil {
		log.Printf("heal pass: the bump runs in flight: %s", MaskedErr(err))
		return
	}
	for _, run := range runs {
		if run.LoopWorkflowID == "" {
			continue
		}
		status, err := wf.ExecutionStatus(ctx, run.LoopWorkflowID, run.LoopRunID)
		if err != nil {
			log.Printf("heal pass: routine %s/%s run %d: the status of its loop: %s", run.Project, run.Routine, run.Run, MaskedErr(err))
			continue
		}
		if status == ExecutionRunning {
			continue
		}
		in := RoutineRunInput{Project: run.Project, Routine: run.Routine, Trigger: run.Trigger, Due: run.Due}
		if status == ExecutionDone {
			// the workflow completed and ended its run: a row still in
			// flight is one it wrote nothing to
			if err := store.EndRoutineRun(ctx, run.Project, run.Routine, run.Run, "failed", "the loop's workflow completed without ending the run", run.TaskID, run.Issue, 0); err != nil {
				log.Printf("heal pass: routine %s/%s run %d: end the run its loop left: %s", run.Project, run.Routine, run.Run, MaskedErr(err))
			}
			continue
		}
		if err := wf.StartRoutineRun(ctx, in); err != nil {
			log.Printf("heal pass: routine %s/%s run %d: start the loop again: %s", run.Project, run.Routine, run.Run, MaskedErr(err))
			continue
		}
		log.Printf("heal pass: routine %s/%s run %d: its loop's workflow %s, started again", run.Project, run.Routine, run.Run, status)
	}
}

// healParkedAsk gives card t its ask back when it waits on a human with
// none: the residue an answer row that named no action left when it ended
// a reply-alone ask, or an ask a lost write never opened. Any live case
// but a monitor flag, which sits beside the run and asks nothing, is the
// card's ask: a plan's question and confirmation and a merge approval
// included. A plan whose newest revision still waits on its questions
// gets their cases back from their own rows (restorePlanAsk). Else once
// the wait is older than the repository's at_human bound, healedTrip's
// no-case arm opens the stop the card asked last again as a case that
// names the case it asks again and climbs the rungs to its face, so the
// console's answer paths find an ask to press and the waiting run hears
// its answer.
func healParkedAsk(ctx context.Context, store Store, r *Runner, tree func() policy.Tree, t kernel.Task) {
	if t.Kind == "human" || t.Kind == kernel.KindChat {
		return
	}
	if r == nil || tree == nil {
		return
	}
	open, err := store.OpenCasesOf(ctx, t.ID)
	if err != nil {
		log.Printf("heal pass: the live cases of task %s: %s", t.ID, MaskedErr(err))
		return
	}
	if slices.ContainsFunc(open, func(c cases.Case) bool { return c.Kind != casekinds.CaseMonitorFlag }) {
		return
	}
	if t.Track == policy.TrackPlan {
		restored, err := restorePlanAsk(ctx, store, r, t)
		if err != nil {
			log.Printf("heal pass: the plan questions of task %s: %s", t.ID, MaskedErr(err))
			return
		}
		if restored > 0 {
			log.Printf("heal pass: plan task %s waited on %d questions with no case: their cases are opened again", t.ID, restored)
			return
		}
	}
	since, err := asklessSince(ctx, store, t.ID)
	if err != nil {
		log.Printf("heal pass: the wait of task %s: %s", t.ID, MaskedErr(err))
		return
	}
	if time.Since(since) <= tree().WaitsOf(t.Repository).AtHuman {
		return
	}
	if _, err := r.healedTrip(ctx, t, cases.TripInput{TaskID: t.ID, Reason: AsklessReason, Again: AgainAskless}, ""); err != nil {
		log.Printf("heal pass: re-ask task %s: %s", t.ID, MaskedErr(err))
		return
	}
	log.Printf("heal pass: task %s waited on a human with no ask since %s: the ask is opened again", t.ID, since.UTC().Format(time.RFC3339))
}

// restorePlanAsk writes the question_asked row of each unanswered question
// of plan t's newest revision again, while no replan stands at that
// revision and the plan's request waits for answers: each case opens from
// its row with the key its answer finds it by, so the waiting run takes
// the answer. It tells how many it wrote.
func restorePlanAsk(ctx context.Context, store Store, r *Runner, t kernel.Task) (int, error) {
	rev, ok, err := store.PlanRevision(ctx, t.ID, 0)
	if err != nil || !ok {
		return 0, err
	}
	if open, err := store.OpenPlanQuestions(ctx, t.ID, rev.Revision); err != nil || open == 0 {
		return 0, err
	}
	step, pending, err := r.pendingReplan(ctx, t)
	if err != nil || pending && step.Revision >= rev.Revision {
		return 0, err
	}
	switch _, err := pendingPlan(ctx, store, t.ID); {
	case errors.Is(err, ErrNoPlanWaiting):
		return 0, nil // nothing would take an answer
	case err != nil:
		return 0, err
	}
	qs, err := store.PlanQuestions(ctx, t.ID, rev.Revision)
	if err != nil {
		return 0, err
	}
	n := 0
	for i, q := range qs {
		if q.Answered() {
			continue
		}
		if err := r.timeline.WriteRow(ctx, t.ID, kernel.EventQuestionAsked, kernel.FactoryDecider, kernel.ViaFactoryd, PlanAskRow(q, rev.Revision, i+1)); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// asklessSince is when card taskID's wait with no live ask began: the
// latest end of an ended case that is not a monitor flag, else the time of
// its last ask's face, else the zero time — no ask ever stood, so the wait
// is as old as the card.
func asklessSince(ctx context.Context, store Store, taskID string) (time.Time, error) {
	cases, err := store.CasesOf(ctx, taskID)
	if err != nil {
		return time.Time{}, err
	}
	var since time.Time
	for _, c := range cases {
		if c.Kind != casekinds.CaseMonitorFlag && c.ResolvedAt != nil && c.ResolvedAt.After(since) {
			since = *c.ResolvedAt
		}
	}
	if !since.IsZero() {
		return since, nil
	}
	asks, err := store.AskAnchors(ctx, taskID)
	if err != nil {
		return time.Time{}, err
	}
	if len(asks) > 0 {
		return asks[len(asks)-1].Asked, nil
	}
	return time.Time{}, nil
}

// endStrayRuns terminates the run of every card that has been final for
// longer than its project's run_quiet wait: one list of the running
// workflows, read against the cards. A run still finishing its card's end
// is inside the bound and left be.
func endStrayRuns(ctx context.Context, store Store, wf Workflows, tree func() policy.Tree, now time.Time) {
	scrub := redact.New()
	runs, err := wf.RunningRuns(ctx)
	if err != nil {
		log.Printf("heal pass: running workflows: %s", scrub.String(err.Error()))
		return
	}
	for _, run := range runs {
		id := run.TaskID
		t, ok, err := store.Task(ctx, id)
		if err != nil || !ok || !kernel.Final(t.Status) || t.FinishedAt == nil {
			if err != nil {
				log.Printf("heal pass: task %s: %s", id, scrub.String(err.Error()))
			}
			continue
		}
		bound := policy.DefaultWaits.RunQuiet
		if tree != nil {
			bound = tree().WaitsOf(t.Repository).RunQuiet
		}
		if now.Sub(*t.FinishedAt) <= bound {
			continue
		}
		reason := "the card ended " + t.FinishedAt.UTC().Format(time.RFC3339) + "; its run outlived it"
		if err := wf.Terminate(ctx, id, run.RunID, reason); err != nil {
			log.Printf("heal pass: end the run of task %s: %s", id, scrub.String(err.Error()))
			continue
		}
		log.Printf("heal pass: task %s: %s", id, scrub.String(reason))
	}
}

// endOrphanReport ends report task c, whose card is gone for reason: no
// report runs for a card that is gone. The heal pass ends the row itself,
// closed for that reason, whatever became of c's run, so a run that
// completed, died or never started leaves no open row; a card that lives
// again reads the reason and runs the report again (openReport). A run
// that did not complete gets the factory's own close, issue_closed, which
// a report task takes in any wait, a provider limit's hold too: it stops,
// and its finish finds the row ended. The end is read from the rows in
// every heal pass, so no crash at a card's end and no stopped activity
// loses it. A failure is logged and the next pass tries again.
func endOrphanReport(ctx context.Context, store Store, wf Workflows, in *Intake, completion *Completion, completed func(context.Context, string) (bool, error), c kernel.Task, reason string) {
	done, err := completed(ctx, c.ID)
	if err != nil {
		log.Printf("heal pass: %s task %s: its run: %s", c.Source, c.ID, MaskedErr(err))
		return
	}
	if err := completion.Complete(ctx, c.ID, "closed", "closed", reason); err != nil {
		log.Printf("heal pass: end %s task %s (%s): %s", c.Source, c.ID, reason, MaskedErr(err))
		return
	}
	taskEnded(ctx, in.Timeline, store, in.Forgejo, wf, c, "closed", reason)
	if done {
		return
	}
	if err := wf.Signal(ctx, c.ID, stepnames.SignalIssueClosed, TaskSignal{Author: kernel.FactoryDecider}); err != nil {
		log.Printf("heal pass: stop the run of %s task %s (%s): %s", c.Source, c.ID, reason, MaskedErr(err))
	}
}

// reopenCompleted starts a new run of open card t when its last run
// completed, and tells whether that run completed: Start would refuse it.
// The row is read again after the check, since a run that just ended its
// card leaves it final or merged: a card that moved is left to the next
// pass.
func reopenCompleted(ctx context.Context, store Store, wf Workflows, completed func(context.Context, string) (bool, error), t kernel.Task) bool {
	done, err := completed(ctx, t.ID)
	if err != nil {
		log.Printf("heal pass: task %s: its run: %s", t.ID, MaskedErr(err))
		return false
	}
	if !done {
		return false
	}
	now, ok, err := store.Task(ctx, t.ID)
	switch {
	case err != nil:
		log.Printf("heal pass: task %s: %s", t.ID, MaskedErr(err))
	case ok && now.Status == t.Status:
		if err := wf.Reopen(ctx, t.ID, "", TaskSignal{}); err != nil {
			log.Printf("heal pass: reopen task %s: %s", t.ID, MaskedErr(err))
		}
	}
	return true
}

// StaleWindow is how long a live card may stay quiet — no event, no
// timeline step — before the console's ring wears it and the stale sweep
// acts on it.
const StaleWindow = 30 * time.Minute

// StaleCards is what the stale sweep reads: the cards of its statuses and
// their newest events.
type StaleCards interface {
	ListTasksByStatus(ctx context.Context, status string) ([]kernel.Task, error)
	NewestTaskEvents(ctx context.Context, tasks []string) (map[string]kernel.Event, error)
}

// StaleSweep restarts the dead runs among the cards the console's ring
// names. A card of a live status (running, waiting-deps, waiting-poster,
// never the queue, whose wait owes no work) quiet for the stale window,
// whose workflow Temporal reports dead, is nudged: SignalWithStart starts
// the workflow again. One still quiet a window after its nudge is nudged
// again. The sweep asks no human. The monitor faces a quiet running card
// with its run_quiet flag and a waiting-deps card with its dependency
// bound. A waiting-poster card has no wait the monitor owns: the poster's
// reply reaches its run by SignalWithStart, this sweep's restart heals a
// dead run, and the board's stale ring shows it. A card whose workflow
// runs is never nudged, in any state, since a quiet wait is by design.
// objects holds the timelines whose newest step counts as the card's
// work. nudged is the sweep's memory of its signals (task id to when),
// owned by the caller's pass. A card that reports again is forgotten, and
// so is one the sweep no longer lists, once every list was read.
func StaleSweep(ctx context.Context, store StaleCards, wf Workflows, objects objects.ObjectStore, alive func(ctx context.Context, taskID string) (bool, error), nudged map[string]time.Time) {
	listed, complete := map[string]bool{}, true
	for _, status := range []string{"running", "waiting-deps", "waiting-poster"} {
		tasks, err := store.ListTasksByStatus(ctx, status)
		if err != nil {
			log.Printf("stale sweep: list %s: %s", status, MaskedErr(err))
			complete = false
			continue
		}
		ids := make([]string, 0, len(tasks))
		for _, t := range tasks {
			ids = append(ids, t.ID)
			listed[t.ID] = true
		}
		newest, err := store.NewestTaskEvents(ctx, ids)
		if err != nil {
			log.Printf("stale sweep: newest events of %s: %s", status, MaskedErr(err))
			newest = map[string]kernel.Event{}
		}
		for _, t := range tasks {
			if t.Kind == kernel.KindChat || t.Kind == "human" {
				continue
			}
			at := t.CreatedAt
			if e, ok := newest[t.ID]; ok && e.At.After(at) {
				at = e.At
			}
			if stepAt := newestStepAt(ctx, objects, t.ID); stepAt.After(at) {
				at = stepAt
			}
			quiet := time.Since(at)
			if quiet >= StaleWindow {
				up, err := alive(ctx, t.ID)
				if err != nil {
					log.Printf("stale sweep: is the workflow of task %s alive: %s", t.ID, MaskedErr(err))
					continue
				}
				if up {
					delete(nudged, t.ID)
					continue
				}
			}
			nudge, ok := nudged[t.ID]
			switch {
			case quiet < StaleWindow:
				// it reported: the ring comes off and the memory with it
				delete(nudged, t.ID)
			case ok && time.Since(nudge) < StaleWindow:
				// the nudge's grace: the workflow has a window to answer
			default:
				sig := TaskSignal{Author: kernel.FactoryDecider, Body: fmt.Sprintf("quiet for %s while %s", staleDuration(quiet), staleState(t.Status))}
				if err := wf.Signal(ctx, t.ID, stepnames.SignalStaleNudge, sig); err != nil {
					log.Printf("stale sweep: nudge task %s: %s", t.ID, MaskedErr(err))
					continue
				}
				nudged[t.ID] = time.Now()
			}
		}
	}
	if complete {
		maps.DeleteFunc(nudged, func(id string, _ time.Time) bool { return !listed[id] })
	}
}

// staleState is the sweep's words for how a card of status spends its
// wait.
func staleState(status string) string {
	switch status {
	case "waiting-deps":
		return "waiting on its dependencies"
	case "waiting-poster":
		return "waiting on the issue's author"
	}
	return "running"
}

// staleDuration is a quiet span in the ring's words.
func staleDuration(d time.Duration) string {
	m := int(d.Minutes())
	if m < 60 {
		return fmt.Sprintf("%d min", m)
	}
	return fmt.Sprintf("%d h %d min", m/60, m%60)
}

// newestStepAt is taskID's newest timeline step's time, the card's own
// work as the sweep reads it; an unreadable timeline, or one whose lines
// carry no time, leaves the zero time.
func newestStepAt(ctx context.Context, objects objects.ObjectStore, taskID string) time.Time {
	if objects == nil {
		return time.Time{}
	}
	body, err := objects.Get(ctx, "sessions/"+taskID+"/timeline.jsonl")
	if err != nil {
		log.Printf("stale sweep: timeline of %s: %s", taskID, MaskedErr(err))
		return time.Time{}
	}
	return newestLine(body, "").Time
}

// MaskedErr is err's text with credentials masked, for a log line.
func MaskedErr(err error) string { return redact.New().String(err.Error()) }

// RoutineRunInput is one run of a routine: the project's name ("" for the
// factory's own routines) and the routine's. A run of an update routine
// that the scan starts names the units it moves, and Found, what the scan
// found, which its card and pull request say first.
type RoutineRunInput struct {
	Project, Routine string
	Trigger          string    // cron, merges, configuration-version, push-main, run-now, scan
	Due              time.Time // the scheduled time, the scan's for a scan, or now for the others
	Units            []string  `json:",omitempty"`
	Found            string    `json:",omitempty"`
}

// RoutineRunPrefix is the workflow ID of a routine's runs without the due
// time: a schedule's action, to which Temporal appends the scheduled time.
// The joiner is the schedule IDs' "/", which no project or routine name
// holds, so no two routines share a prefix.
func RoutineRunPrefix(in RoutineRunInput) string { return "routine/" + in.Project + "/" + in.Routine }

// RoutineRunID is a run's workflow ID: Temporal refuses a second start for
// the same due time.
func RoutineRunID(in RoutineRunInput) string {
	return RoutineRunPrefix(in) + "/" + in.Due.UTC().Format("20060102T150405")
}

// The memo keys of a move's workflow: the input it started with, and the
// mark it sets once its judgment is over.
const (
	followMemoMove  = "move"
	FollowMemoEnded = "ended"
)

// FollowMoveInput is one move of the follow routine: the part and its pull
// request, with what the cards and the report line say of it. Run is the
// routine's run that opened it, 0 for a move a human's Try again started.
type FollowMoveInput struct {
	Project, Routine string
	Run              int
	Part, Lane       string
	PR               int64
	// Head is the commit the pass pushed for the pull request: the only
	// head that is checked, merged or judged.
	Head         string
	Moves        []string // "<reference>: <before> to <after>"
	Notes, After string
}
