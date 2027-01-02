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
	// ActivityPartIdle and ActivityPartUnpause end a move of the nodes.
	ActivityPartIdle    = "PartIdle"
	ActivityPartUnpause = "PartUnpause"
)

// PartOpened is the open pull request of a part's move at Head, or Current,
// why there is nothing to move. Data says that the move can change stored data,
// Nodes that the job node-update carries it to the nodes, which restart, and Base
// that the part is of the base layer. Each pauses every project, and Data and Base
// wait for a fresh backup.
type PartOpened struct {
	PR          gateresults.PullRequest
	Head        string
	Current     string
	Data, Nodes bool
	Base        bool `json:",omitempty"`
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
// the merge, 0 for none. Took says that the cluster took the new version, NoKeep
// that it cannot stay: main or the data of before the move is back. ByHand says
// that the guard stopped Flux, which its README tells how to end.
type PartReturned struct {
	PR        int64
	Took      bool
	Said, Why string
	NoKeep    bool `json:",omitempty"`
	ByHand    bool `json:",omitempty"`
}

// PartEnded is why the card of a move of stored data cannot end yet, "" when it
// can. NoKeep and ByHand are PartReturned's.
type PartEnded struct {
	Why    string `json:",omitempty"`
	NoKeep bool   `json:",omitempty"`
	ByHand bool   `json:",omitempty"`
}

// PartIdled is the end of the work on the nodes after a failed move of them. Runs
// says which nodes run the new version, and Why that the job node-update still
// works.
type PartIdled struct{ Runs, Why string }

// The bounds of the steps of a part's move.
const (
	// PartPauseLong is the longest wait until no session and no check runs.
	PartPauseLong = 8 * time.Hour
	// PartBackupBound bounds the backup before a move that can change
	// stored data or is of the base layer, and the restore after a failed one: the longest step of the
	// guard, LONGEST=3900 seconds in guard.sh, and 10 minutes.
	PartBackupBound = 75 * time.Minute
	// PartNodesBound is how long after the merge the job node-update may work on
	// the nodes, and on their way back too. The whole factory is paused so long: the two hours of the night
	// in which the job starts nothing, and several times the 41 minutes that
	// three nodes and Kubernetes took on the trial.
	PartNodesBound = 6 * time.Hour
	// PartReleaseBound is how long part-guard may take to let Flux go on once
	// the move is over: two of its runs, 2 minutes apart, and the 30 minutes that
	// it gives Flux to apply main.
	PartReleaseBound = 40 * time.Minute
	// CanaryBound is how long the canary of a part's move may take to merge.
	CanaryBound = time.Hour
	partSlack   = 10 * time.Minute
)

// partJudgeTimeout is the judgment's: the rollout, the canary, the
// settling, the alert intake's word on an event of that time and the slack.
const partJudgeTimeout = alerts.RolloutCap + CanaryBound + alerts.RolloutSettle + alerts.JobHeldJudged + 2*partSlack

// partMove is a move on its way: its pull request, its merge and why it goes
// back. paused says that it holds a pause which neither stored data nor the nodes
// need, so the pause ends before a human is asked.
type partMove struct {
	paused bool
	opened PartOpened
	landed PartLanded
	fault  PartFault
}

// part runs the card of a part's move to its end. The card of a move of stored
// data ends, and its pause with it, only once part-guard let the move go
// (ActivityPartEnd), however the move went: else a human is asked.
func (t *taskRun) part(st activityio.RunState) (string, error) {
	var m partMove
	final, why := t.movePart(st, &m)
	for m.opened.Data {
		var ended PartEnded
		if err := t.partStep(ActivityPartEnd, PartReleaseBound+partSlack, &ended); err != nil {
			ended.Why = "the end of the move did not run: " + FailureWords(err)
		}
		if ended.Why == "" {
			break
		}
		m.fault.Why = cmp.Or(m.fault.Why, ended.Why)
		if end, reason, decided := t.askReturn(&m, PartReturned{Why: "The move cannot end: " + ended.Why, NoKeep: ended.NoKeep, ByHand: ended.ByHand}, false); decided {
			final, why = end, reason
			continue
		}
		final, why = t.returnPart(&m)
	}
	if m.opened.Nodes {
		if err := t.unpause(); err != nil { // the card's end ends the pause too
			workflow.GetLogger(t.ctx).Error("end the pause of a move", "task", t.taskID, "error", err)
		}
	}
	return t.finish(final, why)
}

// unpause ends the pause of a move that restores no stored data. It depends on no wait: it runs
// after the wait, however that ended, and is tried for as long as the card's end.
func (t *taskRun) unpause() error {
	return workflow.ExecuteActivity(workflow.WithActivityOptions(t.ctx, FinishOptions()), ActivityPartUnpause, t.taskID).Get(t.ctx, nil)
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
// project for a move that can change stored data or is of the base layer, waits
// for its backup, merges, and tests the cluster. A move that fails
// after its merge is returned, and the cause is its own unless the step says
// otherwise. The card ends only once the old versions stand again: a return that
// does not hold asks a human, and the card stays in flight until the answer.
func (t *taskRun) movePart(st activityio.RunState, m *partMove) (final, why string) {
	opened := &m.opened
	opened.Data = true // until PartOpen tells, since an earlier run may have asked the guard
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
	base := opened.Base && workflow.GetVersion(t.ctx, "part-base-backup", workflow.DefaultVersion, versionPartBaseBackup) >= versionPartBaseBackup
	m.paused = base && !opened.Data && !opened.Nodes
	if opened.Data || opened.Nodes || base {
		var putOff string
		final, why, err := t.partWait(partOptions(PartPauseLong+partSlack), ActivityPartPause, &putOff, t.taskID)
		switch {
		case err != nil:
			return "failed", "the pause did not start: " + FailureWords(err)
		case final != "":
			return final, why
		case putOff != "":
			return "closed", putOff
		}
	}
	if opened.Data || base {
		var failed string
		final, why, err := t.partWait(partOptions(PartBackupBound+partSlack), ActivityPartBackup, &failed, t.taskID)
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
	landed := &m.landed
	if err := t.partStep(ActivityPartLand, landTimeout(), landed); err != nil {
		m.landed, m.fault.Why = PartLanded{}, "the merge did not run: "+FailureWords(err)
		return t.returnPart(m)
	}
	if landed.Why != "" {
		return "failed", landed.Why
	}
	if opened.Nodes {
		if err := t.partStep(ActivityPartNodes, PartNodesBound+partSlack, landed, *landed); err != nil {
			landed.Why = "The factory could not read the state of the job node-update: " + FailureWords(err)
		}
	}
	m.fault = PartFault{Why: landed.Why, Again: landed.Again}
	if m.fault.Why == "" {
		if err := t.partStep(ActivityPartJudge, partJudgeTimeout, &m.fault, *landed); err != nil {
			m.fault.Why = "the test of the cluster did not run: " + FailureWords(err)
		}
	}
	if m.fault.Why != "" {
		return t.returnPart(m)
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
		for held := true; held; held = checks.State == activityio.ChecksHeld || checks.State == activityio.ChecksMainRed {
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

// returnPart puts the old versions back for m's fault and is the card's end,
// failed. A return that does not hold asks a human (askReturn).
func (t *taskRun) returnPart(m *partMove) (final, why string) {
	for {
		var back PartReturned
		broke, paused := false, false
		if err := t.partStep(ActivityPartReturn, PartBackupBound+landTimeout()+PartReleaseBound+alerts.RolloutCap+partSlack, &back, m.landed, m.fault); err != nil {
			broke, back.Why = true, "The return did not run: "+FailureWords(err)
		}
		if m.landed.Commit != "" || back.Took {
			t.moveFailed = !m.fault.Again
		}
		if m.opened.Nodes && (back.Took || back.Why != "") {
			paused = t.nodesRest(m, &back)
		}
		if back.Why == "" {
			return "failed", m.fault.Why + ". " + back.Said
		}
		back.NoKeep = back.NoKeep || broke // main or the data may be the old one
		back.Why = "The move failed: " + m.fault.Why + ". " + back.Why
		if m.paused {
			if err := t.unpause(); err != nil {
				back.Why += ". " + pauseStuck(err)
			}
			m.paused = false
		}
		if final, end, decided := t.askReturn(m, back, paused); decided {
			return final, end
		}
	}
}

// nodesRest waits after the return back of a move of the nodes until their job
// rests, and ends the pause, whatever the wait came to. back says then what the
// nodes run, and that a human is needed for a node that still moves. paused says
// that the pause stands, which alone holds a return that is through.
func (t *taskRun) nodesRest(m *partMove, back *PartReturned) (paused bool) {
	var idled PartIdled
	back.NoKeep = back.NoKeep || back.Why == ""
	merged := m.landed.At
	if merged.IsZero() { // the merge step broke off
		merged = workflow.Now(t.ctx)
	}
	if err := t.partStep(ActivityPartIdle, PartNodesBound+partSlack, &idled, merged); err != nil {
		idled.Why = "The wait for the job node-update broke off: " + FailureWords(err)
	}
	if err := t.unpause(); err != nil {
		idled.Why = pauseStuck(err)
		paused = back.Why == ""
	}
	said := cmp.Or(back.Why, back.Said)
	for _, more := range []string{idled.Runs, idled.Why} {
		if more != "" {
			said += ". " + more
		}
	}
	if back.Why != "" || idled.Why != "" {
		back.Why = said
	} else {
		back.Said = said
	}
	return paused
}

// pauseStuck is what a human reads when the end of the pause failed for err.
func pauseStuck(err error) string {
	return "The whole factory is still paused, because the end of the pause failed (" + FailureWords(err) + "). Close this card to end the pause"
}

// askReturn asks a human about a move that stands for back.Why: Merge the revert
// takes it back once more, decided false. Keep the change ends the card done, and
// is no answer once the new version cannot stay. The pause of a move of stored
// data stands until the card ends. paused says that only the card's end helps.
func (t *taskRun) askReturn(m *partMove, back PartReturned, paused bool) (final, why string, decided bool) {
	said := back.Why
	if m.opened.Data {
		said += ". The whole factory waits for your answer: no session, check or merge starts until the move is over"
	}
	byHand := ""
	if back.ByHand {
		byHand = "Follow “By hand” in k8s/platform/part-guard/README.md, then choose “Merge the revert”"
	}
	switch {
	case paused:
	case !back.NoKeep:
		said += ". " + cmp.Or(byHand, "Choose “Merge the revert”") + " to put the old version back, or “Keep the change” to keep the new version"
	case m.opened.Data:
		said += ". The new version cannot stay. " + cmp.Or(byHand, "Remove the cause, then choose “Merge the revert”")
	default:
		said += ". Remove the cause, then choose “Merge the revert”: the factory looks again. A close of this card ends it as it is"
	}
	return t.askRevert(said, back.PR, back.NoKeep)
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
