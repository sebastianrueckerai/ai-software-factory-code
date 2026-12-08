package factoryd

import (
	"errors"
	"time"

	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
)

// ActivityRoutineRun is the routine run's activity, and
// ActivityRoutineRunFailed the one that records the run as failed when it
// fails for good.
const (
	ActivityRoutineRun       = "RoutineRun"
	ActivityRoutineRunFailed = "RoutineRunFailed"
)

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

// RoutineRunResult is what a run did: its outcome, a note, the card it
// filed, and for a bump's run what its loop works from (bumpLoop).
type RoutineRunResult struct {
	Outcome, Note, TaskID string
	Issue                 int64
	Bump                  *BumpRun `json:",omitempty"`
}

// RoutineRunWorkflow is one run of a routine (roadmap 267): the schedule,
// the merge pass or Run now starts it, its activity files the card and
// writes the run, and the ID keyed on the due time makes a second start a
// no-op. A bump's run goes on in its loop (bumpLoop), which ends the run.
// An activity that fails after its retries, or for good, leaves the run's
// row failed with the error's words, and the workflow fails. A history
// from before the loop holds no Bump in its result, so it replays as it
// ran.
func RoutineRunWorkflow(ctx workflow.Context, in RoutineRunInput) error {
	// a schedule sets the time the run was due on the workflow it starts,
	// read untyped: the typed read drops a payload without type metadata
	//lint:ignore SA1019 GetTypedSearchAttributes, its replacement, drops this payload
	if p, ok := workflow.GetInfo(ctx).SearchAttributes.GetIndexedFields()["TemporalScheduledStartTime"]; ok {
		if err := converter.GetDefaultDataConverter().FromPayload(p, &in.Due); err != nil {
			return terminalError("routine %s/%s: the scheduled start time: %v", in.Project, in.Routine, err)
		}
	}
	if in.Due.IsZero() {
		return terminalError("routine %s/%s: the run has no due time", in.Project, in.Routine)
	}
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		// a bump's run holds its pod and the copy's
		StartToCloseTimeout:    routineRunBound(),
		ScheduleToCloseTimeout: 24 * time.Hour,
		RetryPolicy:            &temporal.RetryPolicy{InitialInterval: 10 * time.Second, BackoffCoefficient: 2, MaximumInterval: 10 * time.Minute, NonRetryableErrorTypes: []string{errTerminal}},
	})
	var res RoutineRunResult
	err := workflow.ExecuteActivity(ctx, ActivityRoutineRun, in).Get(ctx, &res)
	if err == nil && res.Bump != nil {
		err = bumpLoop(ctx, in, *res.Bump)
	}
	if err == nil {
		return nil
	}
	fctx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout:    time.Minute,
		ScheduleToCloseTimeout: time.Hour,
		RetryPolicy:            &temporal.RetryPolicy{InitialInterval: 10 * time.Second, BackoffCoefficient: 2, MaximumInterval: 10 * time.Minute},
	})
	if ferr := workflow.ExecuteActivity(fctx, ActivityRoutineRunFailed, in, failureWords(err)).Get(fctx, nil); ferr != nil {
		workflow.GetLogger(ctx).Error("routine run: record the failure", "project", in.Project, "routine", in.Routine, "error", ferr)
	}
	return err
}

// routineRunBound is how long a run's activity may take: the update pod's
// bound and the copy pod's, each with its start, for each of an update's
// runs, and 5 minutes for the forge's calls.
func routineRunBound() time.Duration {
	return bumpRounds*(updateDeadline+upstreamDeadline+2*upstreamStartGrace) + 5*time.Minute
}

// failureWords are an activity's failure as a run's note: the
// application error's message, else the error's text.
func failureWords(err error) string {
	if app := (*temporal.ApplicationError)(nil); errors.As(err, &app) {
		return app.Message()
	}
	return err.Error()
}

// routineRunPrefix is the workflow ID of a routine's runs without the due
// time: a schedule's action, to which Temporal appends the scheduled time.
// The joiner is the schedule IDs' "/", which no project or routine name
// holds, so no two routines share a prefix.
func routineRunPrefix(in RoutineRunInput) string { return "routine/" + in.Project + "/" + in.Routine }

// RoutineRunID is a run's workflow ID: Temporal refuses a second start for
// the same due time.
func RoutineRunID(in RoutineRunInput) string {
	return routineRunPrefix(in) + "/" + in.Due.UTC().Format("20060102T150405")
}
