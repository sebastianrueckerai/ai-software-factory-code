package taskflow

import (
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// The activities of the card of a part's move (kernel.SourcePart). Each
// reads where the move stands first, so a restarted run repeats none of its
// acts.
const (
	ActivityPartOpen   = "PartOpen"
	ActivityPartPause  = "PartPause"
	ActivityPartBackup = "PartBackup"
	ActivityPartLand   = "PartLand"
	ActivityPartNodes  = "PartNodes"
	ActivityPartJudge  = "PartJudge"
	ActivityPartReturn = "PartReturn"
)

// PartOpened is the open pull request of a part's move, or Current, why
// there is nothing to move. Data says that the move can change stored data,
// and Nodes that the job node-update carries it to the nodes.
type PartOpened struct {
	PR          gateresults.PullRequest
	Current     string
	Data, Nodes bool
}

// PartLanded is the merge of a part's move, or Why it did not merge. Alerts
// first raised from Settles on count against the move, and Down names the
// dependencies that did not answer just before the merge, which do not.
type PartLanded struct {
	Commit      string
	At, Settles time.Time
	Down        []string
	Why         string
}

// PartReturned is the return of a part's move: Said tells what the cluster
// runs again, or Why it did not hold, with the pull request PR that reverts
// the merge, 0 for none.
type PartReturned struct {
	PR        int64
	Said, Why string
}

// The bounds of the steps of a part's move.
const (
	// PartPauseLong is the longest wait until no session runs.
	PartPauseLong = 8 * time.Hour
	// PartBackupBound bounds the backup before a move that can change
	// stored data, and the restore after a failed one.
	PartBackupBound = time.Hour
	// PartNodesBound is how long the job node-update may take for every
	// node: it waits up to a day for a node's sessions, and tries again a
	// day later.
	PartNodesBound = 7 * 24 * time.Hour
	// CanaryBound is how long the canary of a part's move may take to merge.
	CanaryBound = time.Hour
	partSlack   = 10 * time.Minute
)

// partJudgeTimeout is the judgment's: the rollout, the canary, the
// settling, the intake's judgment of a held firing and the slack.
const partJudgeTimeout = alerts.RolloutCap + CanaryBound + alerts.RolloutSettle + alerts.HeldJudged + 2*partSlack

// part runs the card of a part's move: it opens the pull request, for a move
// that can change stored data pauses the sessions and waits for a backup,
// merges, and judges the cluster. A move that fails its judgment is
// returned. The run ends only once the old versions stand again: a return
// that does not hold asks a human, and the card stays in flight until the
// answer.
func (t *taskRun) part(st activityio.RunState) (string, error) {
	if st.PRClosed {
		t.moveFailed = true
		return t.finish("failed", "pull request closed without merge")
	}
	// closed is the end a human's close of the card or of its pull request
	// makes before the merge; after it the move is judged to its end
	closed := func() (final, why string) {
		if st.Merged {
			return "", ""
		}
		if st.IssueClosed {
			return "closed", alerts.ReasonIssueClosed + " without merge"
		}
		if final, why, _ = t.decided(); final == "done" {
			// a human merged the pull request: the judgment follows
			return "", ""
		}
		return final, why
	}
	do := func(activity string, bound time.Duration, out any, args ...any) error {
		return workflow.ExecuteActivity(workflow.WithActivityOptions(t.ctx, partOptions(bound)), activity, append([]any{t.taskID}, args...)...).Get(t.ctx, out)
	}
	if final, why := closed(); final != "" {
		return t.finish(final, why)
	}
	if st.Status == "queued" {
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivitySetState, t.taskID, "running").Get(t.ctx, nil); err != nil {
			return t.finish("failed", "set running: "+activityio.ErrMessage(err))
		}
	}
	var opened PartOpened
	if err := do(ActivityPartOpen, 15*time.Minute, &opened); err != nil {
		return t.finish("failed", "the move did not start: "+FailureWords(err))
	}
	if opened.Current != "" {
		return t.finish("done", opened.Current)
	}
	t.pr = opened.PR
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivitySetState, t.taskID, "in-review").Get(t.ctx, nil); err != nil {
		return t.finish("failed", "set in-review: "+activityio.ErrMessage(err))
	}
	if opened.Data {
		var putOff string
		if err := do(ActivityPartPause, PartPauseLong+partSlack, &putOff); err != nil {
			return t.finish("failed", "the pause of the sessions did not start: "+FailureWords(err))
		}
		if putOff != "" {
			return t.finish("closed", putOff)
		}
		if final, why := closed(); final != "" {
			return t.finish(final, why)
		}
		var why string
		if err := do(ActivityPartBackup, PartBackupBound+partSlack, &why); err != nil {
			why = "the backup did not run: " + FailureWords(err)
		}
		if why != "" {
			return t.returnPart(do, why)
		}
	}
	if final, why := closed(); final != "" {
		if opened.Data {
			// nothing merged: the return only ends the part's backup
			if err := do(ActivityPartReturn, partSlack, nil, why); err != nil {
				workflow.GetLogger(t.ctx).Warn("end the backup of a part's move", "task", t.taskID, "error", err)
			}
		}
		return t.finish(final, why)
	}
	var landed PartLanded
	if err := do(ActivityPartLand, landTimeout(), &landed); err != nil {
		return t.returnPart(do, "the merge did not run: "+FailureWords(err))
	}
	if landed.Why != "" {
		return t.returnPart(do, landed.Why)
	}
	if opened.Nodes {
		if err := do(ActivityPartNodes, PartNodesBound+partSlack, &landed, landed); err != nil {
			return t.returnPart(do, "the job node-update did not read: "+FailureWords(err))
		}
	}
	why := landed.Why
	if why == "" {
		if err := do(ActivityPartJudge, partJudgeTimeout, &why, landed); err != nil {
			return t.returnPart(do, "the judgment did not run: "+FailureWords(err))
		}
	}
	if why != "" {
		t.moveFailed = true
		return t.returnPart(do, why)
	}
	return t.finish("done", "the cluster runs the new versions, and its test passed")
}

// returnPart puts the old versions back for why and ends the card failed. A
// return that does not hold asks a human: Merge the revert tries it again,
// and Keep the change ends the card done.
func (t *taskRun) returnPart(do func(string, time.Duration, any, ...any) error, why string) (string, error) {
	for {
		var back PartReturned
		if err := do(ActivityPartReturn, PartBackupBound+landTimeout()+alerts.RolloutCap+partSlack, &back, why); err != nil {
			back.Why = "the return did not run: " + FailureWords(err)
		}
		if back.Why == "" {
			return t.finish("failed", why+". "+back.Said)
		}
		// the move's own merge and a close of the card before now are no
		// answers
		for _, name := range []string{stepnames.SignalPRMerged, stepnames.SignalIssueClosed} {
			for workflow.GetSignalChannel(t.ctx, name).ReceiveAsync(nil) {
			}
		}
		if final, end, decided := t.askRevert("The move failed: "+why+". "+back.Why, back.PR); decided {
			return t.finish(final, end)
		}
	}
}

// partOptions are the options of a step of a part's move that takes at most
// bound: it beats, and a factoryd that restarts in it has the next one go
// on.
func partOptions(bound time.Duration) workflow.ActivityOptions {
	return workflow.ActivityOptions{
		StartToCloseTimeout:    bound,
		ScheduleToCloseTimeout: bound + time.Hour,
		HeartbeatTimeout:       2 * time.Minute,
		RetryPolicy: &temporal.RetryPolicy{InitialInterval: 10 * time.Second, MaximumInterval: 5 * time.Minute,
			NonRetryableErrorTypes: []string{activityio.TerminalErrType}},
	}
}
