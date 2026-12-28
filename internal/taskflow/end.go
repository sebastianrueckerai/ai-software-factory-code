package taskflow

import (
	"slices"
	"time"

	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// counted records a received signal on the timeline and reports whether it
// counts: an issue event always, a pull request event only for the pull
// request this workflow opened (a hand-opened PR on the task branch is not
// the task's). A human comment counts as the answer of the escalation
// that stands only when it is newer; an older one no step took goes to the
// next session (carryComment).
func (t *taskRun) counted(name string, sig activityio.TaskSignal) bool {
	counts := name == stepnames.SignalIssueClosed || (t.pr.Number != 0 && sig.PR == t.pr.Number)
	detail := map[string]any{"signal": name, "author": sig.Author, "pr": sig.PR}
	if !counts {
		detail["ignored"] = "not the task's pull request"
	}
	// every counted signal but a human comment ends the approval wait
	// (only an approval wait sets approvalRequested): its step carries
	// the wait's start, once
	if counts && name != stepnames.SignalHumanComment && !t.approvalRequested.IsZero() {
		detail["started"] = textutil.RFC3339(t.approvalRequested)
		t.approvalRequested = time.Time{}
	}
	if name == stepnames.SignalHumanComment {
		counts = t.escalation != 0 && sig.Comment > t.escalation
		detail = map[string]any{"signal": name, "author": sig.Author, "comment": sig.Comment}
		if !counts && t.carryComment(sig) {
			detail["carried"] = "to the next session"
		}
	}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, "signal", detail).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record signal", "error", err)
	}
	return counts
}

// carryComment puts a human comment no step took among the human's
// answers, which the next session reads: under the escalation that stood
// when it was written, as an answer to that question, else as a comment on
// the card. It reports false for a comment the answers hold already.
func (t *taskRun) carryComment(sig activityio.TaskSignal) bool {
	if slices.ContainsFunc(t.answerKeys, func(k activityio.AnswerKey) bool { return k.Comment == sig.Comment }) {
		return false
	}
	if a := activityio.AnswerOf(t.anchors, sig.Comment); a != nil {
		t.insertAnswer(activityio.AnswerKey{Escalation: a.Comment, Comment: sig.Comment}, activityio.AnswerText(sig.Author, a.Question, sig.Body, sig.At))
		return true
	}
	t.insertAnswer(activityio.AnswerKey{Comment: sig.Comment}, activityio.CommentText(sig.Author, sig.Body, sig.At))
	return true
}

// takeComments takes the human comments signalled so far before a session
// starts (versionCommentsToSession): each under the escalation it answers,
// else carried, so a comment written while the last session ran reaches
// the next.
func (t *taskRun) takeComments() {
	var sig activityio.TaskSignal
	for workflow.GetSignalChannel(t.ctx, stepnames.SignalHumanComment).ReceiveAsync(&sig) {
		if !t.fileAnswer(sig, 0) && t.counted(stepnames.SignalHumanComment, sig) {
			t.carryComment(sig)
		}
		sig = activityio.TaskSignal{}
	}
}

// decided drains the terminal signals without blocking and reports the
// decision they make, if any. It runs before every attempt, before a pull
// request is opened and after the checks, so a merge or a rejection is
// never overridden by another attempt.
func (t *taskRun) decided() (final, reason string, ok bool) {
	var sig activityio.TaskSignal
	for workflow.GetSignalChannel(t.ctx, stepnames.SignalPRMerged).ReceiveAsync(&sig) {
		if t.asksRevert {
			continue
		}
		if final, reason, ok := t.decide(stepnames.SignalPRMerged, sig); ok {
			return final, reason, true
		}
	}
	for workflow.GetSignalChannel(t.ctx, stepnames.SignalPRClosed).ReceiveAsync(&sig) {
		if final, reason, ok := t.decide(stepnames.SignalPRClosed, sig); ok {
			return final, reason, true
		}
	}
	for {
		var closed activityio.TaskSignal
		if !workflow.GetSignalChannel(t.ctx, stepnames.SignalIssueClosed).ReceiveAsync(&closed) {
			return "", "", false
		}
		if t.asksRevert && !closed.At.IsZero() && closed.At.Equal(t.closeTaken) {
			continue
		}
		t.closeTaken = closed.At
		return t.decide(stepnames.SignalIssueClosed, closed)
	}
}

// decide is the verdict one received terminal signal makes, counted as
// decided counts it: ok false when it does not count (another pull
// request's event). An issue's close always decides, by whether its pull
// request merged.
func (t *taskRun) decide(name string, sig activityio.TaskSignal) (final, reason string, ok bool) {
	switch name {
	case stepnames.SignalPRMerged:
		if t.counted(name, sig) {
			return "done", "pull request merged", true
		}
	case stepnames.SignalPRClosed:
		if t.counted(name, sig) {
			t.moveFailed = true
			return "failed", "pull request closed without merge", true
		}
	case stepnames.SignalIssueClosed:
		t.counted(name, sig)
		final, reason, _ := t.issueClosed()
		return final, reason, true
	}
	return "", "", false
}

// awaitDecision blocks, at no cost, until a terminal signal decides the
// task or a reviewer requests changes.
func (t *taskRun) awaitDecision() (final, reason string, findings []string) {
	for {
		sel := workflow.NewSelector(t.ctx)
		for _, n := range []string{stepnames.SignalPRMerged, stepnames.SignalPRClosed, stepnames.SignalIssueClosed, stepnames.SignalChangesRequested} {
			sel.AddReceive(workflow.GetSignalChannel(t.ctx, n), func(workflow.ReceiveChannel, bool) {})
		}
		sel.Select(t.ctx)
		if final, reason, ok := t.decided(); ok {
			return final, reason, nil
		}
		if findings := t.drainChanges(); len(findings) > 0 {
			return "", "", findings
		}
	}
}

// drainChanges coalesces every pending change request (one review with
// many comments sends many) into one findings list for one attempt. Its
// writer (changesBy) is the newest person among them, else the newest
// writer: a person's request drained with the project agent's keeps its
// rung 3 draw at a cap.
func (t *taskRun) drainChanges() []string {
	var out []string
	var sig activityio.TaskSignal
	for workflow.GetSignalChannel(t.ctx, stepnames.SignalChangesRequested).ReceiveAsync(&sig) {
		if t.counted(stepnames.SignalChangesRequested, sig) {
			out = append(out, activityio.ChangeRequested(sig.Author, sig.Body, sig.At))
			if len(out) == 1 || gateresults.IsPerson(sig.Author) || !gateresults.IsPerson(t.changesBy) {
				t.changesBy = sig.Author
			}
		}
	}
	return out
}

// awaitClose waits for the issue's close a close resolution made
// (versionCases): Act closed the issue before it resolved the case, and
// the run ends on its issue_closed. A change request that comes first
// changes nothing on a closing card.
func (t *taskRun) awaitClose() (final, why string) {
	for {
		if final, why, _ := t.awaitDecision(); final != "" {
			return final, why
		}
	}
}

// issueClosed tells a merge, which closes the issue through "Closes #N",
// from a plain close.
func (t *taskRun) issueClosed() (final, reason string, findings []string) {
	if t.pr.Number == 0 {
		return "closed", alerts.ReasonIssueClosed + " without merge", nil
	}
	var merged bool
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityPullRequestMerged, t.taskID, t.pr.Number).Get(t.ctx, &merged); err != nil {
		return "failed", alerts.ReasonIssueClosed + alerts.ReasonMergeUnknown + activityio.ErrMessage(err), nil
	}
	if merged {
		return "done", "pull request merged", nil
	}
	return t.closedWithoutMerge(), alerts.ReasonIssueClosed + " without merge", nil
}

// closedWithoutMerge is the final state of a task whose issue a human
// closed without a merge.
func (t *taskRun) closedWithoutMerge() string {
	return "closed"
}

// closeIntoSuccessor files the card's successor with the findings so far
// (a packed block of lines) and is the card's end, which its callers
// finish: closed, the successor named by its issue in its reason, as the
// successor carries its work and no retry of it makes sense; failed when
// the filing failed.
func (t *taskRun) closeIntoSuccessor(findings string) (final, reason string) {
	var succ string
	in := activityio.SuccessorInput{TaskID: t.taskID, Findings: findings, PR: t.pr.Number}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivitySuccessor, in).Get(t.ctx, &succ); err != nil {
		return "failed", "close into the successor: " + activityio.ErrMessage(err)
	}
	return "closed", "cut into successor " + succ
}

// finish is the one exit of every path: a roll's done waits its rollout,
// an update card without a merge tells whether the cause was its move's own
// (ActivityBumpDrop): a close, or a failure moveFailed names. Then the one Finish activity every path shares, which decides the
// card's state. It retries for a day (backoff capped at five minutes). A
// Finish still failing then fails the workflow; the heal pass starts a
// new run, which reconciles the task and decides it again (one found
// closing is finished at once), so no task is left running or closing
// with its credentials live.

func (t *taskRun) finish(final, reason string) (string, error) {
	if t.switched != nil {
		// the plan program finished the card; a wait it ran in returns here
		return t.switched.final, t.switched.err
	}
	if final == "done" && t.rolling {
		final, reason = t.awaitRollout(reason)
	}
	ctx := workflow.WithActivityOptions(t.ctx, FinishOptions())
	if kernel.IsUpdate(t.source) && final != "done" {
		if err := workflow.ExecuteActivity(ctx, ActivityBumpDrop, t.taskID, final == "closed" || t.moveFailed).Get(t.ctx, nil); err != nil {
			return "", err
		}
	}
	if err := workflow.ExecuteActivity(ctx, stepnames.ActivityFinish, t.taskID, final, reason).Get(t.ctx, nil); err != nil {
		return "", err
	}
	return final, nil
}

// escalateFailed opens the final reason of a task whose escalation failed:
// no human decided.
const escalateFailed = "escalate: "
