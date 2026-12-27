package taskflow

import (
	"cmp"
	"fmt"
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
	ActivityPartEnd    = "PartEnd"
)

// PartOpened is the open pull request of a part's move at Head, or Current,
// why there is nothing to move. Data says that the move can change stored data,
// and Nodes that the job node-update carries it to the nodes, which restart.
// Either pauses every project.
type PartOpened struct {
	PR          gateresults.PullRequest
	Head        string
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
	Again       bool `json:",omitempty"` // PartFault's, for Why
}

// PartFault is why a part's move goes back. Again says that no version is to
// blame, so the update's next run tries the move again.
type PartFault struct {
	Why   string
	Again bool `json:",omitempty"`
}

// PartReturned is the return of a part's move: Said tells what the cluster
// runs again, or Why it did not hold, with the pull request PR that reverts
// the merge, 0 for none. Took says that the cluster took the new version.
type PartReturned struct {
	PR        int64
	Took      bool
	Said, Why string
}

// PartEnded is the end of a move's pause. Runs says which nodes run the new
// version of a move of the nodes, "" for another move, and Why what still goes on
// in the cluster after the bound of that wait.
type PartEnded struct {
	Runs, Why string `json:",omitempty"`
}

// The bounds of the steps of a part's move.
const (
	// PartPauseLong is the longest wait until no session and no check runs.
	PartPauseLong = 8 * time.Hour
	// PartBackupBound bounds the backup before a move that can change
	// stored data, and the restore after a failed one.
	PartBackupBound = time.Hour
	// PartNodesBound is how long the job node-update may take for every
	// node. The whole factory is paused so long: the two hours of the night
	// in which the job starts nothing, and several times the 41 minutes that
	// three nodes and Kubernetes took on the trial.
	PartNodesBound = 6 * time.Hour
	// PartEndBound is how long a restore that began may take to end after the
	// move's card, which the pause waits for.
	PartEndBound = 6 * time.Hour
	// PartReleaseBound is how long part-guard, which runs every 2 minutes, may
	// take to let Flux go on once main holds the old version again.
	PartReleaseBound = 30 * time.Minute
	// PartIdleBound is how long the job node-update may take to end its work on
	// a node after the revert: the two hours of the night without a restart,
	// and the way back of the node.
	PartIdleBound = 4 * time.Hour
	// CanaryBound is how long the canary of a part's move may take to merge.
	CanaryBound = time.Hour
	partSlack   = 10 * time.Minute
)

// partJudgeTimeout is the judgment's: the rollout, the canary, the
// settling and the slack.
const partJudgeTimeout = alerts.RolloutCap + CanaryBound + alerts.RolloutSettle + 2*partSlack

// part runs the card of a part's move to its end. A move that can change
// stored data tells part-guard first that it is over, and waits for a restore
// that began, since the card's end lifts the pause.
func (t *taskRun) part(st activityio.RunState) (string, error) {
	var opened PartOpened
	final, why := t.movePart(st, &opened)
	if opened.Data {
		if err := t.partStep(ActivityPartEnd, PartEndBound+partSlack, nil); err != nil {
			workflow.GetLogger(t.ctx).Error("tell part-guard the end of a move", "task", t.taskID, "error", err)
		}
	}
	return t.finish(final, why)
}

// partStep runs a step of the card's move that takes at most bound.
func (t *taskRun) partStep(activity string, bound time.Duration, out any, args ...any) error {
	return workflow.ExecuteActivity(workflow.WithActivityOptions(t.ctx, partOptions(bound)), activity, append([]any{t.taskID}, args...)...).Get(t.ctx, out)
}

// partWait runs a wait of the card's move before its merge, which a human's
// close of the card ends at once, with the card's end final. A human's merge
// ends the wait too, with none: the test of the cluster follows.
func (t *taskRun) partWait(opts workflow.ActivityOptions, activity string, out any, args ...any) (final, why string, err error) {
	v, decided, err := t.race(opts, out, activity, args...)
	switch {
	case !decided || v.final == "done":
		return "", "", err
	case v.final == "":
		return "failed", v.escalate.Reason, nil
	}
	return v.final, v.reason, nil
}

// movePart opens the card's pull request and waits for its checks, pauses every
// project for a move that can change stored data or restarts the nodes, waits
// for a backup of stored data, merges, and tests the cluster. A move that fails
// after its merge is returned, and the cause is its own unless the step says
// otherwise. The card ends only once the old versions stand again: a return that
// does not hold asks a human, and the card stays in flight until the answer.
func (t *taskRun) movePart(st activityio.RunState, opened *PartOpened) (final, why string) {
	if st.PRClosed {
		t.moveFailed = true
		return "failed", "pull request closed without merge"
	}
	if st.IssueClosed && !st.Merged {
		return "closed", alerts.ReasonIssueClosed + " without merge"
	}
	if st.Status == "queued" {
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivitySetState, t.taskID, "running").Get(t.ctx, nil); err != nil {
			return "failed", "set running: " + activityio.ErrMessage(err)
		}
	}
	if err := t.partStep(ActivityPartOpen, 15*time.Minute, opened); err != nil {
		return "failed", "the move did not start: " + FailureWords(err)
	}
	if opened.Current != "" {
		return "done", opened.Current
	}
	t.pr = opened.PR
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivitySetState, t.taskID, "in-review").Get(t.ctx, nil); err != nil {
		return "failed", "set in-review: " + activityio.ErrMessage(err)
	}
	if !st.Merged {
		if final, why := t.partChecks(opened.Head); final != "" {
			return final, why
		}
	}
	if opened.Data || opened.Nodes {
		var putOff string
		final, why, err := t.partWait(partOptions(PartPauseLong+partSlack), ActivityPartPause, &putOff)
		switch {
		case err != nil:
			return "failed", "the pause did not start: " + FailureWords(err)
		case final != "":
			return final, why
		case putOff != "":
			return "closed", putOff
		}
	}
	if opened.Data {
		var failed string
		final, why, err := t.partWait(partOptions(PartBackupBound+partSlack), ActivityPartBackup, &failed)
		switch {
		case err != nil:
			return "failed", "the backup did not run: " + FailureWords(err)
		case final != "":
			return final, why
		case failed != "":
			return "failed", failed
		}
	}
	if final, why, _ := t.decided(); final != "" && final != "done" {
		return final, why
	}
	var landed PartLanded
	if err := t.partStep(ActivityPartLand, landTimeout(), &landed); err != nil {
		return t.returnPart(*opened, PartLanded{}, PartFault{Why: "the merge did not run: " + FailureWords(err)})
	}
	if landed.Why != "" {
		return "failed", landed.Why
	}
	if opened.Nodes {
		if err := t.partStep(ActivityPartNodes, PartNodesBound+partSlack, &landed, landed); err != nil {
			landed.Why = "the job node-update did not read: " + FailureWords(err)
		}
	}
	fault := PartFault{Why: landed.Why, Again: landed.Again}
	if fault.Why == "" {
		if err := t.partStep(ActivityPartJudge, partJudgeTimeout, &fault, landed); err != nil {
			fault.Why = "the test of the cluster did not run: " + FailureWords(err)
		}
	}
	if fault.Why != "" {
		return t.returnPart(*opened, landed, fault)
	}
	return "done", "the cluster runs the new versions, and its test passed"
}

// partChecks waits for the checks of the move's head, before the move
// pauses anything. Red ones run once more. Red again, the move is their
// cause, unless each fails on main too. Checks that another move's pause held
// back are waited for again. A repository without checks on pull
// requests has none to wait for. final ends the card.
func (t *taskRun) partChecks(head string) (final, why string) {
	rerun := false
	for range maxHeadHolds + 1 {
		var checks activityio.ChecksResult
		for held := true; held; held = checks.State == activityio.ChecksHeld {
			checks = activityio.ChecksResult{}
			final, why, err := t.partWait(t.checksOptions(), stepnames.ActivityWaitChecks, &checks, t.waitChecksArgs(head, true)...)
			switch {
			case err != nil:
				return "failed", "wait for checks: " + activityio.ErrMessage(err)
			case final != "":
				return final, why
			}
		}
		switch checks.State {
		case activityio.ChecksMoved: // PartLand judges the new head
			head = checks.Head
			continue
		case activityio.ChecksTimeout:
			return "failed", fmt.Sprintf("checks did not finish within %s", t.checksBound())
		case activityio.ChecksFailure:
		default:
			return "", ""
		}
		if !rerun {
			rerun = true
			if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRerunChecks, t.taskID, head).Get(t.ctx, &head); err != nil {
				return "failed", "re-run the checks: " + activityio.ErrMessage(err)
			}
			continue
		}
		if v, stop := t.bumpRed(checks.Failed); stop {
			return v.final, v.reason
		}
		t.moveFailed = true
		return "failed", "the checks " + CheckNames(checks.Failed) + " fail on the move"
	}
	return "failed", "the head of the pull request moved again and again, and the factory merges only its own"
}

// returnPart puts the old versions back for fault and is the card's end,
// failed. A return that does not hold asks a human: Merge the revert tries
// it again, and Keep the change ends the card done. After a move of stored
// data the pause stands until the card ends. After a move of the nodes it ends
// with the return, once the job node-update works on no node.
func (t *taskRun) returnPart(opened PartOpened, landed PartLanded, fault PartFault) (final, why string) {
	for {
		var back PartReturned
		if err := t.partStep(ActivityPartReturn, PartBackupBound+landTimeout()+PartReleaseBound+alerts.RolloutCap+partSlack, &back, landed, fault); err != nil {
			back.Why = "the return did not run: " + FailureWords(err)
		}
		if landed.Commit != "" || back.Took {
			t.moveFailed = !fault.Again
		}
		if opened.Nodes && (back.Took || back.Why != "") {
			var ended PartEnded
			if err := t.partStep(ActivityPartEnd, PartIdleBound+partSlack, &ended); err != nil {
				ended.Why = "The pause did not end: " + FailureWords(err)
			}
			for _, said := range []string{ended.Runs, ended.Why} {
				if said != "" && back.Why != "" {
					back.Why += ". " + said
				} else if said != "" {
					back.Said += ". " + said
				}
			}
			if ended.Why != "" {
				back.Why = cmp.Or(back.Why, back.Said)
			}
		}
		if back.Why == "" {
			return "failed", fault.Why + ". " + back.Said
		}
		// the move's own merge and a close of the card before now are no
		// answers
		for _, name := range []string{stepnames.SignalPRMerged, stepnames.SignalIssueClosed} {
			for workflow.GetSignalChannel(t.ctx, name).ReceiveAsync(nil) {
			}
		}
		said := "The move failed: " + fault.Why + ". " + back.Why
		if opened.Data {
			said += ". The whole factory waits for your answer: no session, check or merge starts, since a later restore would undo new work. Choose “Merge the revert” to try the return again, or “Keep the change” to keep the new version"
		}
		if final, end, decided := t.askRevert(said, back.PR); decided {
			return final, end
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
