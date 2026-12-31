package taskflow

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// roll runs a roll task from head, its open pull request's head ("" for
// none): each round RollCommit writes what the branch lacks and the head
// goes through verify. Change requests pending before a round are taken
// by its RollCommit; findings on a head it leaves as it is end the task.
func (t *taskRun) roll(head string) (string, error) {
	t.rolling = true
	var last verdict
	for {
		if final, why, ok := t.decided(); ok {
			return t.finish(final, why)
		}
		t.drainFolds()
		last.findings = append(last.findings, t.drainChanges()...)
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivitySetState, t.taskID, "running").Get(t.ctx, nil); err != nil {
			return t.finish("failed", "set running: "+activityio.ErrMessage(err))
		}
		var next string
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRollCommit, t.taskID).Get(t.ctx, &next); err != nil {
			if workflow.GetVersion(t.ctx, "roll-nothing", workflow.DefaultVersion, versionRollNothing) >= versionRollNothing && isNothingToRoll(err) {
				t.rolling = false // nothing merged: no rollout to wait for
				return t.finish("done", activityio.ErrMessage(err))
			}
			return t.finish("failed", "roll commit: "+activityio.ErrMessage(err))
		}
		if next == head && len(last.findings) > 0 {
			reason := last.reason
			if reason == "" {
				reason = "changes requested"
			}
			return t.finish("failed", "roll: "+reason+": "+strings.Join(last.findings, "; "))
		}
		head = next
		if last = t.verify(head); last.final != "" {
			return t.finish(last.final, last.reason)
		}
		head = t.adopted(last, head)
	}
}

// awaitRollout is a roll's last wait: after its merge the run waits until
// the rollout is confirmed (every image the merge changed runs on its
// Deployment and is available), then watches the smoke checks and the
// alerts for the settling time, and finishes done naming what went live. A
// rollout the task's wall-clock cap passes unconfirmed, and one the watch
// finds failing, is reverted (revertRoll). An error the wait cannot outlive
// ends it done with the merge's reason: the merge went through, and no
// retry of the wait changes that.
func (t *taskRun) awaitRollout(reason string) (final, why string) {
	ctx := workflow.WithActivityOptions(t.ctx, rolloutWaitOptions(t.cfg.WallClockCap))
	var res cases.RolloutResult
	if err := workflow.ExecuteActivity(ctx, stepnames.ActivityAwaitRollout, t.taskID, t.pr.Number, t.cfg.WallClockCap).Get(t.ctx, &res); err != nil {
		workflow.GetLogger(t.ctx).Warn("await rollout", "task", t.taskID, "error", err)
		return "done", reason
	}
	reverts := workflow.GetVersion(t.ctx, "roll-revert", workflow.DefaultVersion, versionRollRevert) >= versionRollRevert
	switch {
	case !res.Confirmed && !reverts:
		return "failed", reason + "; rollout not confirmed within the wall-clock cap"
	case !res.Confirmed:
		return t.revertRoll(reason, "the rollout is not confirmed within the wall-clock cap")
	case len(res.Live) == 0:
		return "done", reason + "; rollout confirmed: the merge changed no image"
	}
	live := reason + "; rollout live: " + strings.Join(res.Live, ", ")
	if !reverts {
		return "done", live
	}
	var watched cases.RollWatched
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(t.ctx, watchRollOptions()), stepnames.ActivityWatchRoll, t.taskID, workflow.Now(t.ctx), alerts.RolloutSettle).Get(t.ctx, &watched); err != nil {
		workflow.GetLogger(t.ctx).Warn("watch roll", "task", t.taskID, "error", err)
		return "done", live
	}
	if watched.Why != "" {
		return t.revertRoll(live, watched.Why)
	}
	return "done", live + "; no smoke check or alert failed in the " + alerts.RolloutSettle.String() + " after it"
}

// revertRoll takes the merged roll back by a pull request, waits for the
// previous images to run again, and ends the roll failed in words that name
// what failed and what was done. A revert that does not merge asks a human
// (RollRevertStop): merge the revert, which lands it once more, or keep the
// roll, which closes its pull request and ends the roll done
// (versionRollRevertAsk).
func (t *taskRun) revertRoll(reason, why string) (string, string) {
	said := reason + "; " + why
	asks := workflow.GetVersion(t.ctx, "roll-revert-ask", workflow.DefaultVersion, versionRollRevertAsk) >= versionRollRevertAsk
	for {
		var rev cases.RollReverted
		var stuck, byHand string
		if err := workflow.ExecuteActivity(workflow.WithActivityOptions(t.ctx, waitOptions(landTimeout(), time.Minute)), stepnames.ActivityRevertRoll, t.taskID, t.pr.Number, why).Get(t.ctx, &rev); err != nil {
			stuck, byHand = "the revert did not run: "+FailureWords(err), "Revert the roll's merge on main by hand."
		} else if rev.Why != "" && rev.PR != 0 {
			stuck, byHand = fmt.Sprintf("pull request #%d reverts it and did not merge: %s", rev.PR, rev.Why), "Merge it once it can, or revert the roll's merge on main by hand."
		} else if rev.Why != "" {
			stuck, byHand = "the revert did not merge: "+rev.Why, "Revert the roll's merge on main by hand."
		}
		switch {
		case stuck == "":
			var back cases.RolloutResult
			ctx := workflow.WithActivityOptions(t.ctx, rolloutWaitOptions(alerts.RolloutCap))
			if err := workflow.ExecuteActivity(ctx, stepnames.ActivityAwaitRollout, t.taskID, rev.PR, alerts.RolloutCap).Get(t.ctx, &back); err != nil || !back.Confirmed {
				return "failed", fmt.Sprintf("%s; pull request #%d reverted it, and the previous images do not run within %s. Look at the Deployments of the factory namespace.", said, rev.PR, alerts.RolloutCap)
			}
			return "failed", fmt.Sprintf("%s; pull request #%d reverted it, and the previous images run again. The change rolls again with the next push to main.", said, rev.PR)
		case !asks:
			return "failed", said + "; " + stuck + ". " + byHand
		}
		if final, end, decided := t.askRevert(said+"; "+stuck, rev.PR, false); decided {
			return final, end
		}
	}
}

// askRevert asks a human about the revert of a roll or of a part's move
// that did not hold, said being why, with pr its pull request (0 for none),
// until an answer
// decides it: decided false is a merge of the revert, which the caller
// lands again; keep closes pr and ends the card done. Any other answer
// asks again. The merge of the change and a close of the card before now are no
// answers.
func (t *taskRun) askRevert(said string, pr int64, noKeep bool) (final, why string, decided bool) {
	for {
		var closed activityio.TaskSignal
		if !workflow.GetSignalChannel(t.ctx, stepnames.SignalIssueClosed).ReceiveAsync(&closed) {
			break
		}
		t.closeTaken = closed.At
	}
	t.asksRevert = true
	defer func() { t.asksRevert = false }()
	for {
		if final, why, _ := t.awaitHuman(RollRevertStop(said, noKeep), nil); final != "" {
			return final, why, true
		}
		res := t.takeResolution()
		if res == nil || res.Action != cases.ActMergeRevert && (noKeep || res.Action != cases.ActKeepRoll) {
			continue
		}
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivitySetState, t.taskID, "in-review").Get(t.ctx, nil); err != nil {
			return "failed", said + "; set in-review: " + activityio.ErrMessage(err), true
		}
		if res.Action == cases.ActMergeRevert {
			return "", "", false
		}
		var refused string
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityKeepRoll, t.taskID, pr).Get(t.ctx, &refused); err != nil {
			revert, open := "the revert's pull request", " if it is open"
			if pr != 0 {
				revert, open = fmt.Sprintf("pull request #%d", pr), ""
			}
			return "failed", fmt.Sprintf("%s; a human kept the change, and closing %s failed: %s. Close it by hand%s.", said, revert, activityio.ErrMessage(err), open), true
		}
		if refused != "" {
			said += "; " + refused
			continue
		}
		kept := "; a human kept the change, so it stays live"
		if pr != 0 {
			kept += fmt.Sprintf(" and pull request #%d is closed", pr)
		}
		return "done", said + kept, true
	}
}

// RollRevertStop is the stop of a roll or a part's move whose revert did not
// hold: said
// names what the watch found and what stands in the revert's way.
// noKeep says that the change cannot stay, so Keep the change is no answer.
func RollRevertStop(said string, noKeep bool) cases.Stop {
	return cases.Stop{Reason: said, Kind: casekinds.CaseRollRevert, Facts: map[string]any{cases.FactNoKeep: noKeep}}
}

// watchRollOptions bound the watch time: its window, the longest a held
// firing's judgment keeps it past the window (HeldJudged) and the slack,
// with a heartbeat each poll.
func watchRollOptions() workflow.ActivityOptions {
	return waitOptions(alerts.RolloutSettle+alerts.HeldJudged+rollWaitSlack, time.Minute)
}

// rolloutWaitOptions bound a roll's rollout wait by the task's
// wall-clock cap and rollWaitSlack; it heartbeats every poll, and a
// factoryd that stops (the rollout's own restart) has the next one
// retry it.
func rolloutWaitOptions(bound time.Duration) workflow.ActivityOptions {
	return workflow.ActivityOptions{
		StartToCloseTimeout: bound + rollWaitSlack,
		HeartbeatTimeout:    time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:        10 * time.Second,
			MaximumInterval:        time.Minute,
			MaximumAttempts:        10,
			NonRetryableErrorTypes: []string{activityio.TerminalErrType},
		},
	}
}

// rollWaitSlack is how long a roll's rollout wait may run past its own
// bound before Temporal ends it.
const rollWaitSlack = 5 * time.Minute

// FailureWords are an activity's failure as a run's note: the
// application error's message, else the error's text.
func FailureWords(err error) string {
	if app := (*temporal.ApplicationError)(nil); errors.As(err, &app) {
		return app.Message()
	}
	return err.Error()
}
