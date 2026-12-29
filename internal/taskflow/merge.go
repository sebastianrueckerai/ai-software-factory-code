package taskflow

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// approve is the approval stage: the merge rule auto when no stage left
// findings for a human, else the card with why, and the wait for a
// human's approval; the merge stage follows in either. The head must be
// green first: headGreen sends a red one back to the agent and waits a
// pending one out before any request. covered:
// the review findings the card shows, which an approval over it
// adjudicates. A factory pull request's red checks
// run again at a human's word: an empty commit
// on its head (RerunChecks), the checks stage waits for them, and the new
// head comes back here. A refused switch to the plan track asks for the
// approval again. A queued card leaves its merge queue
// before the wait, and a head its approval's turn moved runs its checks
// and asks again (versionQueueWaits).
func (t *taskRun) approve(commit string, g gateresults.GateResults, review gateresults.Review, earlier []gateresults.Review, card, covered []string) verdict {
	t.head = commit
	v, stop, red := t.headGreen(commit, g, &card)
	if stop {
		return v
	}
	// the one ask of a stage's merge names each card of the stage, whatever asks
	whyHuman := slices.Concat(card, g.Policy.Kept, g.Policy.StageRemarks, g.Policy.Stage)
	autoMoved := false // the auto merge's update or turn moved the head: no human is asked
	if len(card) == 0 || alerts.MechanicalSource(t.source) && g.Policy.MergeRule == policy.MergeAuto {
		auto, met, unmet := AutoMerge(g, review, t.source)
		if !auto {
			whyHuman = slices.Concat(card, unmet, g.Policy.Stage)
		} else {
			var done bool
			var failed string
			v, done, failed = t.autoMerge(commit, g, review, met)
			if done && !v.moved && !v.synced {
				return v
			}
			autoMoved = done
			if !done {
				whyHuman = slices.Concat(card, []string{failed}, g.Policy.Stage)
				if t.humanWaitQueue >= versionHumanWaitQueue {
					// the head the auto merge's turn made: the request
					// names the pull request's head
					commit = t.head
				}
			}
		}
	}
	for !autoMoved {
		// an approval signalled before this request (for an earlier head)
		// is not one of this one
		var sig activityio.TaskSignal
		for workflow.GetSignalChannel(t.ctx, stepnames.SignalApproved).ReceiveAsync(&sig) {
			t.recordIgnored(stepnames.SignalApproved, sig, "sent before this approval request")
		}
		dropAskAgain(t.ctx)
		in := gateresults.ApprovalInput{PR: t.pr, Commit: commit, CheckedHead: t.checkedHead, Gates: g,
			Review: review, EarlierReviews: earlier, WhyHuman: whyHuman, RedChecks: red, Factory: t.factoryActions()}
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRequestApproval, t.taskID, in).Get(t.ctx, nil); err != nil {
			return verdict{final: "failed", reason: "request approval: " + activityio.ErrMessage(err)}
		}
		t.asked, t.askedCard = in, card
		t.approvalRequested = workflow.Now(t.ctx)
		if t.waitsOutOfQueue() {
			t.leaveForHuman(approvalWaitLeft)
		}
		v = t.awaitApproval(commit, g, covered)
		if t.waitsOutOfQueue() {
			// the head the approval's turn merged on
			commit = t.head
		}
		if !v.reask {
			break
		}
	}
	if !v.rerun && !v.moved && !v.recheck && !v.synced {
		return v
	}
	if v.recheck {
		// a companion reached its pin, or a human asked to check the work
		// again, while the approval waited: the gates read again from the
		// first stage, so the merge follows what they see now
		return t.verify(commit)
	}
	if v.synced {
		// the merge's turn merged in main's commits, which change a file
		// of the pull request, so Forgejo dismissed an approval: the head
		// the sync made runs its checks, holding the turn as before the
		// first request, and comes back here (versionQueueWaits)
		commit, t.rerunHead, t.syncedHead, t.checkedHead, g.ChecksPassed = v.head, v.head, v.head, "", false
		if _, v, stop := t.runStage(policy.StageChecks, &commit, &g, &review); stop {
			return v
		}
		return t.approve(commit, g, review, earlier, card, covered)
	}
	if v.moved {
		// the merge was refused on a head the agent moved past its gates:
		// the granted approval is void, and the new
		// head waits its checks here and asks again
		var branch string
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityBranchHead, t.taskID).Get(t.ctx, &branch); err != nil {
			return verdict{final: "failed", reason: "branch head: " + activityio.ErrMessage(err)}
		}
		if branch == "" || branch == commit {
			return verdict{final: "failed", reason: v.reason + ", and the branch holds no other head past its base"}
		}
		if t.autoMovedHead < versionAutoMovedHead {
			if t.holds >= maxHeadHolds {
				return verdict{final: "failed", reason: fmt.Sprintf("%s: %d heads held, the last move to %s not adopted", headsKeptMoving, t.holds, branch)}
			}
			t.holds++
		}
		t.checkedHead, g.ChecksPassed = "", false
		if t.autoMovedHead >= versionAutoMovedHead {
			if v, again := t.movedPast(branch, t.gatedChange); again {
				return v
			}
			t.syncedHead = branch
			if _, v, stop := t.runStage(policy.StageChecks, &branch, &g, &review); stop {
				return v
			}
		}
		return t.approve(branch, g, review, earlier, card, covered)
	}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRerunChecks, t.taskID, commit).Get(t.ctx, &commit); err != nil {
		return verdict{final: "failed", reason: "re-run the checks: " + activityio.ErrMessage(err)}
	}
	// the branch's head when it moved, else an empty commit on the old one
	if v, again := t.movedPast(commit, t.gatedChange); again {
		return v
	}
	t.rerunHead, t.checkedHead, g.ChecksPassed = commit, "", false
	if _, v, stop := t.runStage(policy.StageChecks, &commit, &g, &review); stop {
		return v
	}
	return t.approve(commit, g, review, earlier, card, covered)
}

// AutoMerge decides the merge outcome auto by who wrote the change (spec
// 7.2). A alerts.MechanicalSource pull request has no risk class and no review:
// the project's merge rule is auto and the checks are green. For a roll the
// gate also checks that every changed path is under k8s/; that only image
// digests change is RollCommit's construction. Any other change, a GitHub
// sync included, follows an agent's rules: the merge rule auto, a diff
// the gates read, a class normal (or high, with the security audit clear),
// green checks, an
// approving review that finds the change a strict improvement with no
// drawback, and proof: the reproduction failed at the base and passes at
// the head, or the agent recorded the fault it fixed, or the plan's
// criteria stand met or waived on the gate's rows (g.Criteria). An update card
// whose pull request holds the factory's own move alone (PolicyGate.OwnMove)
// needs neither review nor proof: its checks judge the move. On a card
// the gate ran on, a criterion that stands open holds the merge whatever
// the reproduction says. unmet names every
// condition that sends the pull request to a human's card; met every one
// that holds, which the gate's approval names in factoryd's
// words alone: no command, note or summary an issue, an agent or a model
// wrote. A card that merges into its stage's branch (PolicyGate.Into) needs its
// checks, its class and its review alone (stageMerge). What the reviews of those
// cards left open (PolicyGate.StageRemarks) holds the stage's merge into main.
func AutoMerge(g gateresults.GateResults, rv gateresults.Review, source string) (ok bool, met, unmet []string) {
	if g.Policy.Into != "" {
		met = append(met, "it merges into "+g.Policy.Into+", the branch of its plan's stage")
	} else if g.Policy.MergeRule == policy.MergeAuto {
		met = append(met, "the project's merge rule is auto")
	} else {
		unmet = append(unmet, "the project's merge rule is "+cmp.Or(g.Policy.MergeRule, policy.MergeHuman))
	}
	if g.ChecksPassed {
		met = append(met, "the checks ran green")
	} else {
		unmet = append(unmet, "the checks did not run green")
	}
	for _, c := range g.Companions {
		switch {
		case c.Unread != "":
			unmet = append(unmet, c.Unread)
		case c.Met:
			met = append(met, fmt.Sprintf("the companion %s is at or after %s", c.Repository, textutil.ShortSHA(c.Pin)))
		default:
			unmet = append(unmet, fmt.Sprintf("the companion %s is still behind %s, at %s", c.Repository, textutil.ShortSHA(c.Pin), textutil.ShortSHA(c.Head)))
		}
	}
	if alerts.MechanicalSource(source) {
		met = append(met, "mechanical source "+source+": factoryd wrote the change, no agent")
		switch {
		case source != kernel.SourceRoll:
		case len(g.Policy.OutsideK8s) > 0:
			unmet = append(unmet, "the roll changes paths outside k8s/: "+strings.Join(g.Policy.OutsideK8s, ", "))
		default:
			met = append(met, "the roll changes only paths under k8s/")
		}
		unmet = append(unmet, g.Policy.Kept...)
		return len(unmet) == 0, met, unmet
	}
	switch {
	case g.Policy.Unread != "":
		unmet = append(unmet, g.Policy.Unread)
		unmet = append(unmet, g.Policy.Kept...)
	case len(g.Policy.Kept) > 0:
		unmet = append(unmet, g.Policy.Kept...)
	case g.Policy.Class == policy.ClassHigh && g.Policy.Outcome == policy.OutcomeRequiresApproval:
		if g.Policy.MergeRule != policy.MergeAuto || g.Audit == nil || g.Audit.Verdict != gateresults.AuditClear {
			unmet = append(unmet, "risk class high: the audit must pass for a merge without a human")
		} else {
			met = append(met, fmt.Sprintf("risk class high, which merges without a human on a passed security audit (policy version %d)", g.Policy.PolicyVersion))
		}
	case g.Policy.Outcome == policy.OutcomeForbidden:
		unmet = append(unmet, fmt.Sprintf("risk class %s is forbidden to agents", g.Policy.Class))
	case g.Policy.Outcome != policy.OutcomeAuto:
		unmet = append(unmet, fmt.Sprintf("risk class %s needs a human's approval", g.Policy.Class))
	default:
		met = append(met, fmt.Sprintf("risk class %s, whose outcome is auto (policy version %d)", g.Policy.Class, g.Policy.PolicyVersion))
	}
	if g.Audit != nil && g.Audit.Verdict == gateresults.AuditClear {
		met = append(met, "the security audit passed")
	}
	if g.Policy.Into != "" {
		m, u := stageMerge(g, rv)
		return len(unmet)+len(u) == 0, append(met, m...), append(unmet, u...)
	}
	unmet = append(unmet, g.Policy.StageRemarks...)
	if g.Policy.OwnMove {
		return len(unmet) == 0, append(met, "the pull request holds the factory's own move alone"), unmet
	}
	rp := g.Reproduction
	switch {
	case g.Criteria != nil && len(g.Criteria.Open) > 0:
		// an open criterion of a card the gate ran on holds it, whatever
		// the reproduction says
		unmet = append(unmet, standUnmet(g.Criteria.Open))
	case rp.Ran && rp.Exit != 0:
		unmet = append(unmet, fmt.Sprintf("the reproduction exited %d at the head", rp.Exit))
	case rp.Reproduced() && rp.InTest:
		met = append(met, "the reproduction constructs the pre-fix state within the test itself and passes at the head")
	case rp.Reproduced():
		met = append(met, fmt.Sprintf("the reproduction failed at the base (exit %d) and passes at the head", rp.BaseExit))
	case rp.NotReproduced != "":
		met = append(met, "the agent recorded the fault it fixed")
	case g.Criteria != nil:
		met = append(met, "the plan's criteria all stand met or waived: "+strings.Join(g.Criteria.IDs, ", "))
	case rp.Ran:
		line := fmt.Sprintf("not reproduced at base: the reproduction exited %d before the fix, and the agent recorded no fault it fixed", rp.BaseExit)
		if c := criteriaUnmet(rv); c != "" {
			line += ", and " + c
		}
		unmet = append(unmet, line)
	default:
		unmet = append(unmet, cmp.Or(criteriaUnmet(rv), "no reproduction command and no fault the agent recorded"))
	}
	// On both routes the review must find no drawback
	strict := rv.StrictImprovement != nil && *rv.StrictImprovement
	if rv.Verdict != "" && !strict {
		unmet = append(unmet, "the model review did not find the change a strict improvement with no drawback")
	}
	switch rv.Verdict {
	case "approve":
		if strict {
			met = append(met, "the model review approves and finds the change a strict improvement with no drawback")
		}
	case "":
		unmet = append(unmet, gateresults.NoVerdictLine+rv.Note)
	default:
		unmet = append(unmet, "the model review's verdict is "+rv.Verdict)
	}
	return len(unmet) == 0, met, unmet
}

// stageMerge is what a card that merges into its stage's branch needs beside its
// checks and its class: tests that hold, a review that ran and, for a path of class
// high, an audit that passed where the project has one. Their findings went to the
// agent before. The stage's merge into main settles the rest: a review
// that was not content, the plan's criteria on the whole stage and the project's
// merge rule.
func stageMerge(g gateresults.GateResults, rv gateresults.Review) (met, unmet []string) {
	if g.Criteria != nil && len(g.Criteria.Open) > 0 {
		unmet = append(unmet, standUnmet(g.Criteria.Open))
	}
	if g.Reproduction.Ran && g.Reproduction.Exit != 0 {
		unmet = append(unmet, fmt.Sprintf("the reproduction exited %d at the head", g.Reproduction.Exit))
	}
	if g.Policy.High && g.Audit != nil && g.Audit.Skipped == "" && g.Audit.Verdict != gateresults.AuditClear {
		unmet = append(unmet, "it changes a path of risk class high, and the security audit did not pass")
	}
	if rv.Verdict == "" {
		return met, append(unmet, gateresults.NoVerdictLine+rv.Note)
	}
	return append(met, "the model review read the change"), unmet
}

// standUnmet is the line of the gate's open criteria.
func standUnmet(open []string) string {
	if len(open) == 1 {
		return "the plan's criterion " + open[0] + " does not stand met or waived"
	}
	return "the plan's criteria " + textutil.AndList(open) + " do not stand met or waived"
}

// criteriaUnmet is why the plan's criteria do not prove the change: they
// are the criteria gate's, whose verdicts the auto merge does not read on
// the integration card or on a delta card; "" for a card the plan's
// criteria do not judge.
func criteriaUnmet(rv gateresults.Review) string {
	switch {
	case rv.GateCriteria != nil && rv.GateCriteria.Integration:
		return "the auto merge does not read the criteria gate's verdicts on " + strings.Join(rv.GateCriteria.IDs, ", ")
	case rv.GateCriteria != nil:
		return "the auto merge does not read the criteria gate's verdicts on a delta card, and a person decides this merge"
	}
	return ""
}

// awaitApproval blocks, at no cost, until a terminal signal decides the
// task, a reviewer requests changes, a human re-runs a factory pull
// request's checks, a person's replan sends a
// direct card to the planner, or an approval merges the
// pull request as factory-merge. A queued card waits out of its merge
// queue, and an approval takes a turn first (versionQueueWaits): a head
// the turn moved merges on the approval when main's new commits share no
// file with the pull request (the cheap turn), else it goes back to
// approve as synced. A failed merge keeps the turn through its retries,
// and a new approval wait leaves the queue again. An approval over
// findings the card showed adjudicates them. A merge
// Forgejo refuses keeps the wait, but a queue head's red checks take it
// back through its turn while re-runs are left;
// one that fails otherwise keeps the approval and is tried again after
// activityio.MergeRetryAfter. A press on a plan's integration
// card runs the criteria gate again for its own criteria and holds for a
// human's (regate), the gate's stand kept in g, whose AutoMerge met rides
// the merge. An answer "Check the work again" runs the gates again
// (versionApprovalReverify), and the heal pass's ask_again after a
// withdrawn request asks again (askedAgain).
func (t *taskRun) awaitApproval(commit string, g gateresults.GateResults, covered []string) verdict {
	reverify := workflow.GetVersion(t.ctx, "approval-reverify", workflow.DefaultVersion, versionApprovalReverify) >= versionApprovalReverify
	approver := ""
	var retry workflow.Future
	var cancelRetry workflow.CancelFunc
	failures := 0 // failed retries of the current approval's merge
	for {
		retried := false
		sel := workflow.NewSelector(t.ctx)
		for _, n := range []string{stepnames.SignalPRMerged, stepnames.SignalPRClosed, stepnames.SignalIssueClosed, stepnames.SignalChangesRequested, stepnames.SignalApproved} {
			sel.AddReceive(workflow.GetSignalChannel(t.ctx, n), func(workflow.ReceiveChannel, bool) {})
		}
		if t.rolling {
			sel.AddReceive(workflow.GetSignalChannel(t.ctx, stepnames.SignalRollFolded), func(workflow.ReceiveChannel, bool) {})
		}
		if t.factoryActions() {
			sel.AddReceive(workflow.GetSignalChannel(t.ctx, stepnames.SignalRerunChecks), func(workflow.ReceiveChannel, bool) {})
		}
		if t.replans() {
			sel.AddReceive(workflow.GetSignalChannel(t.ctx, stepnames.SignalToPlan), func(workflow.ReceiveChannel, bool) {})
		}
		sel.AddReceive(workflow.GetSignalChannel(t.ctx, stepnames.SignalCompanionLanded), func(workflow.ReceiveChannel, bool) {})
		sel.AddReceive(workflow.GetSignalChannel(t.ctx, stepnames.SignalAskAgain), func(workflow.ReceiveChannel, bool) {})
		if reverify {
			sel.AddReceive(workflow.GetSignalChannel(t.ctx, stepnames.SignalCaseResolved), func(workflow.ReceiveChannel, bool) {})
		}
		if retry != nil {
			sel.AddFuture(retry, func(workflow.Future) { retried = true })
		}
		sel.Select(t.ctx)
		if final, why, ok := t.decided(); ok {
			return verdict{final: final, reason: why}
		}
		if findings := t.drainChanges(); len(findings) > 0 {
			return verdict{findings: findings, reason: "changes requested", requested: true, by: t.changesBy}
		}
		if t.rolling && t.drainFolds() {
			return verdict{reason: "newer images folded in"}
		}
		if t.factoryActions() && t.drainReruns() {
			return verdict{rerun: true, reason: "the checks run again"}
		}
		if t.drainCompanions() {
			return verdict{recheck: true, reason: "a companion reached its pin"}
		}
		if reverify && t.drainReverify() {
			return verdict{recheck: true, reason: "a human asked to check the work again"}
		}
		if v, ok := t.askedAgain(commit); ok {
			return v
		}
		if t.replans() {
			if sw, step, ok := t.takeToPlan(); ok {
				if final, why, done := t.switchFromWait(sw, step, "in-review"); done {
					return verdict{final: final, reason: why}
				}
				return verdict{reask: true, reason: "the switch to the planner was refused"}
			}
		}
		var sig activityio.TaskSignal
		signalled := false
		for workflow.GetSignalChannel(t.ctx, stepnames.SignalApproved).ReceiveAsync(&sig) {
			if t.counted(stepnames.SignalApproved, sig) {
				approver, signalled = sig.Author, true
			}
		}
		if approver == "" || !signalled && !retried {
			continue
		}
		// a newer approval replaces a pending retry: its timer goes, and
		// its merge gets a fresh retry count
		if cancelRetry != nil && !retried {
			cancelRetry()
		}
		if signalled {
			failures = 0
			t.adjudicate(covered, sig)
		}
		cancelRetry = nil
		retry = nil
		if signalled && t.keysCard() {
			var stand *gateresults.CriteriaStand
			v, stop, held, stand := t.regate(commit, g, approver)
			if stand != nil {
				g.Criteria = stand
			}
			if stop {
				return v
			}
			if held {
				approver = ""
				t.approvalRequested = workflow.Now(t.ctx)
				continue
			}
		}
		if signalled {
			head, findings, v, stop := t.carriedAtTurn(commit)
			if stop {
				return v
			}
			commit = head
			if len(findings) > 0 {
				var capped, card []string
				if v, stop := t.onFindings(criteriaStage, g, findings, &capped, &card); stop {
					return v
				}
				if err := t.askAgain(commit, g, slices.Concat(capped, t.history, card)); err != nil {
					return verdict{final: "failed", reason: "request approval: " + activityio.ErrMessage(err)}
				}
				approver = ""
				t.approvalRequested = workflow.Now(t.ctx)
				if t.waitsOutOfQueue() {
					t.leaveForHuman(approvalWaitLeft)
				}
				continue
			}
		}
		if t.humanWaitQueue < versionHumanWaitQueue {
			// a run from before takes a turn at each approval
			t.turnLost = signalled && t.waitsOutOfQueue()
		}
		var met []string
		if g.Criteria != nil {
			_, met, _ = AutoMerge(g, t.newestReview(), t.source)
		}
		var res gateresults.MergeResult
		v, decided, err := t.mergeAtTurn(&commit, &res, approver, met)
		if decided {
			return v
		}
		if err != nil {
			workflow.GetLogger(t.ctx).Warn("merge", "task", t.taskID, "error", err)
			if err := workflow.ExecuteActivity(t.short, stepnames.ActivityReportMergeFailure, t.taskID, t.pr.Number, commit, approver, activityio.ErrMessage(err)).Get(t.ctx, nil); err != nil {
				workflow.GetLogger(t.ctx).Warn("report merge failure", "task", t.taskID, "error", err)
			}
			res = gateresults.MergeResult{Failed: activityio.ErrMessage(err)}
		}
		switch {
		case res.Merged && res.By != "":
			return verdict{final: "done", reason: "pull request merged by " + res.By}
		case res.Merged:
			return verdict{final: "done", reason: "pull request merged by factory-merge after " + approver + "'s approval"}
		case res.Failed != "" && failures >= activityio.MaxMergeRetries:
			if err := workflow.ExecuteActivity(t.short, stepnames.ActivityReportMergeRetriesExhausted, t.taskID, t.pr.Number, commit, approver).Get(t.ctx, nil); err != nil {
				workflow.GetLogger(t.ctx).Warn("report merge retries exhausted", "task", t.taskID, "error", err)
			}
			approver = ""
			t.approvalRequested = workflow.Now(t.ctx)
			if t.waitsOutOfQueue() {
				t.leaveForHuman(approvalWaitLeft)
			}
		case res.Failed != "":
			failures++
			timerCtx, cancel := workflow.WithCancel(t.ctx)
			retry, cancelRetry = workflow.NewTimer(timerCtx, activityio.MergeRetryAfter), cancel
		case res.MovedHead:
			// Merge voided the granted approval for the moved head
			return verdict{moved: true, reason: res.Refusal}
		case res.Conflict:
			return t.conflictVerdict(res.Refusal, res.Branch)
		case res.RedHead && t.restageable():
			return verdict{restage: true, reason: res.Refusal}
		default:
			// refused: a new approval wait
			approver = ""
			t.approvalRequested = workflow.Now(t.ctx)
			if t.waitsOutOfQueue() {
				t.leaveForHuman(approvalWaitLeft)
			}
		}
	}
}

// regate runs the gate again, on a press that would merge a plan's
// integration card, for its never-judged criteria, and holds for a
// human's; stand is the gate's stand after its run again, nil when it did
// not run. The gate's findings go where approval's do: stop sends them
// back to the agent; at the cap a new merge ask carries them, since the
// press decided the old one, and held answers. Its card lines, which no
// session settles, ride a new ask too, held. A criterion still without a
// row holds the merge (HoldMerge), held too. Neither lets the merge go. A
// failed first read of the criteria leaves the decision to the merge's
// guard.
func (t *taskRun) regate(commit string, g gateresults.GateResults, approver string) (v verdict, stop, held bool, stand *gateresults.CriteriaStand) {
	var never gateresults.Unjudged
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityUnjudged, t.taskID).Get(t.ctx, &never); err != nil {
		workflow.GetLogger(t.ctx).Warn("unjudged criteria", "task", t.taskID, "error", err)
		return verdict{}, false, false, nil
	}
	if len(never.Gate) > 0 {
		var res gateresults.CriteriaResult
		v, decided, err := t.criteria(&res, commit)
		if err != nil {
			return verdict{final: "failed", reason: "criteria gate: " + activityio.ErrMessage(err)}, true, false, nil
		}
		if decided {
			return v, true, false, nil
		}
		stand, g.Criteria = res.Stand, res.Stand
		var capped, card []string
		if len(res.Findings) > 0 {
			if v, stop := t.onFindings(criteriaStage, g, res.Findings, &capped, &card); stop {
				return v, true, false, stand
			}
		}
		var lines []string
		if len(capped) > 0 {
			lines = slices.Concat(capped, t.history, card)
		}
		if lines = append(lines, res.Card...); len(lines) > 0 {
			if err := t.askAgain(commit, g, lines); err != nil {
				return verdict{final: "failed", reason: "request approval: " + activityio.ErrMessage(err)}, true, false, stand
			}
			held = true
			if len(capped) > 0 {
				return verdict{}, false, true, stand
			}
		}
		never = gateresults.Unjudged{}
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityUnjudged, t.taskID).Get(t.ctx, &never); err != nil {
			workflow.GetLogger(t.ctx).Warn("unjudged criteria", "task", t.taskID, "error", err)
			return verdict{}, false, held, stand
		}
	}
	if len(never.Gate) == 0 && len(never.Human) == 0 {
		return verdict{}, false, held, stand
	}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityHoldMerge, t.taskID, t.pr.Number, commit, approver).Get(t.ctx, nil); err != nil {
		// the press decided the request, so a hold that failed leaves the
		// card waiting with no ask to press: the log names it
		workflow.GetLogger(t.ctx).Error("hold the merge: the ask may be off the human's surface", "task", t.taskID, "error", err)
	}
	return verdict{}, false, true, stand
}

// askAgain files the merge ask on commit again, the press having decided
// the last one: lines first, then the last ask's card lines, then why
// AutoMerge on g leaves the merge to a human and each card of the stage that it
// brings to main, with the last ask's reviews, as approve asks. An approval sent before it is none of it.
func (t *taskRun) askAgain(commit string, g gateresults.GateResults, lines []string) error {
	var sig activityio.TaskSignal
	for workflow.GetSignalChannel(t.ctx, stepnames.SignalApproved).ReceiveAsync(&sig) {
		t.recordIgnored(stepnames.SignalApproved, sig, "sent before this approval request")
	}
	dropAskAgain(t.ctx)
	card := slices.Clone(lines)
	for _, l := range t.askedCard {
		card = activityio.AppendNew(card, l)
	}
	in := t.asked
	in.Commit, in.CheckedHead, in.Gates, in.WhyHuman = commit, t.checkedHead, g, slices.Clone(card)
	_, _, unmet := AutoMerge(g, in.Review, t.source)
	for _, l := range slices.Concat(unmet, g.Policy.Stage) {
		in.WhyHuman = activityio.AppendNew(in.WhyHuman, l)
	}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRequestApproval, t.taskID, in).Get(t.ctx, nil); err != nil {
		return err
	}
	t.asked, t.askedCard = in, card
	return nil
}

// askedAgain answers the heal pass's SignalAskAgain in the approval wait
// on commit (versionAskAgain): the request was withdrawn with none after
// it, so the branch's head, read now, asks again: moved when it is past
// commit, through its checks first, else commit's request again. A failed
// read keeps the wait, which the next pass wakes again.
func (t *taskRun) askedAgain(commit string) (verdict, bool) {
	if !dropAskAgain(t.ctx) || workflow.GetVersion(t.ctx, "ask-again", workflow.DefaultVersion, versionAskAgain) < versionAskAgain {
		return verdict{}, false
	}
	var branch string
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityBranchHead, t.taskID).Get(t.ctx, &branch); err != nil {
		workflow.GetLogger(t.ctx).Warn("branch head", "task", t.taskID, "error", err)
		return verdict{}, false
	}
	if branch != "" && branch != commit {
		return verdict{moved: true, reason: "the pull request's head moved to " + branch + " past its approval request"}, true
	}
	return verdict{reask: true, reason: "the approval request was withdrawn on its own head"}, true
}

// dropAskAgain takes every pending SignalAskAgain: true when there was one.
// A request made after it answers it.
func dropAskAgain(ctx workflow.Context) bool {
	got := false
	for workflow.GetSignalChannel(ctx, stepnames.SignalAskAgain).ReceiveAsync(nil) {
		got = true
	}
	return got
}

// newestReview is the run's newest model review, none before the first.
func (t *taskRun) newestReview() gateresults.Review {
	if len(t.reviews) == 0 {
		return gateresults.Review{}
	}
	return t.reviews[len(t.reviews)-1]
}

// autoMerge merges on the project's merge rule auto, at a turn the card
// holds (holdTurn, mergeAtTurn): the note on the timeline naming the head
// the turn merges, then the gate's approval naming met and the merge as
// factory-merge. done with the task's verdict, or why it did not go
// through: the card then. A person's replan that waited behind the gates
// goes first: the card goes to the planner, or, on a refused switch,
// merges.
func (t *taskRun) autoMerge(commit string, g gateresults.GateResults, rv gateresults.Review, met []string) (v verdict, done bool, failed string) {
	if t.replans() {
		if sw, step, ok := t.takeToPlan(); ok {
			if final, why, switched := t.switchFromWait(sw, step, "in-review"); switched {
				return verdict{final: final, reason: why}, true, ""
			}
		}
	}
	commit, v, stop := t.holdTurn(commit)
	if stop {
		return v, true, ""
	}
	commit, findings, v, stop := t.carriedAtTurn(commit)
	if stop {
		return v, true, ""
	}
	if len(findings) > 0 {
		var capped, card []string
		if v, stop := t.onFindings(criteriaStage, g, findings, &capped, &card); stop {
			return v, true, ""
		}
		return verdict{}, false, "the tests the card carries have findings at its merge: " + strings.Join(slices.Concat(capped, card), "; ")
	}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityAutoMergeNote, t.taskID, t.pr.Number, commit, g, rv).Get(t.ctx, nil); err != nil {
		return verdict{}, false, "the auto merge's note failed: " + activityio.ErrMessage(err)
	}
	var res gateresults.MergeResult
	v, decided, err := t.mergeAtTurn(&commit, &res, gateresults.AutoApprover, met)
	switch {
	case decided:
		return v, true, ""
	case err != nil:
		return verdict{}, false, "the auto merge failed: " + activityio.ErrMessage(err)
	case res.Merged && res.By != "":
		return verdict{final: "done", reason: "pull request merged by " + res.By}, true, ""
	case res.Merged:
		return verdict{final: "done", reason: "pull request merged by factory-merge on the merge rule auto"}, true, ""
	case res.MovedHead && t.autoMovedHead >= versionAutoMovedHead:
		return verdict{moved: true, reason: res.Refusal}, true, ""
	case res.Conflict:
		return t.conflictVerdict(res.Refusal, res.Branch), true, ""
	case res.RedHead && t.restageable():
		return verdict{restage: true, reason: res.Refusal}, true, ""
	case res.RedHead:
		return verdict{}, false, res.Refusal
	case res.Refusal != "":
		return verdict{}, false, "Forgejo refused the auto merge: " + res.Refusal
	}
	return verdict{}, false, "the auto merge failed: " + res.Failed
}

// carriedAtTurn takes the merge's turn for plan card's head commit
// (holdTurn) and runs the criteria gate on the head the turn holds when a
// test the card carries came due since its last gate ran (CarriedDue,
// carried): another carrier of the criterion merged in between. In the
// turn merges are one at a time, so of two carriers that each saw the
// other still to merge at their gates, the second to merge runs the test
// on a head that holds the first's work (versionCarriedAtTurn). head is
// the head to merge; findings are the gate's; stop ends the wait with v.
func (t *taskRun) carriedAtTurn(commit string) (head string, findings []string, v verdict, stop bool) {
	if !t.keysCard() || workflow.GetVersion(t.ctx, "carried-at-turn", workflow.DefaultVersion, versionCarriedAtTurn) < versionCarriedAtTurn {
		return commit, nil, verdict{}, false
	}
	if head, v, stop = t.holdTurn(commit); stop {
		return commit, nil, v, true
	}
	var due []string
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityCarriedDue, t.taskID).Get(t.ctx, &due); err != nil {
		return head, nil, verdict{final: "failed", reason: "read the tests the card carries: " + activityio.ErrMessage(err)}, true
	}
	if !slices.ContainsFunc(due, func(id string) bool { return !slices.Contains(t.carried, id) }) {
		return head, nil, verdict{}, false
	}
	var res gateresults.CriteriaResult
	v, decided, err := t.criteria(&res, head)
	if err != nil {
		return head, nil, verdict{final: "failed", reason: "criteria gate: " + activityio.ErrMessage(err)}, true
	}
	if decided {
		return head, nil, v, true
	}
	t.carried = res.Carried
	return head, res.Findings, verdict{}, false
}

// mergeArgs are Merge's arguments: the checked head, and met, the
// conditions the merge gate found on the merge rule auto.
func (t *taskRun) mergeArgs(commit, approver string, met []string) []any {
	return []any{t.taskID, t.pr.Number, commit, approver, t.checkedHead, met}
}

// mergeAtTurn runs Merge into res at a turn the card holds: holdTurn
// before it, and again after a human answered the merge's stop, which
// left the queue (verdict.retake); commit becomes the head the turn
// merges. A merge that a pause holds (the move of a part, a red main) waits and
// is asked for again at a new turn. decided: v is the task's, the turn's or the merge's. A roll
// that newer images were folded into merges nothing: the roll loop cuts
// again (versionFoldBeforeMerge).
func (t *taskRun) mergeAtTurn(commit *string, res *gateresults.MergeResult, approver string, met []string) (verdict, bool, error) {
	for {
		head, v, stop := t.holdTurn(*commit)
		if stop {
			return v, true, nil
		}
		*commit = head
		if t.rolling && workflow.GetVersion(t.ctx, "fold-before-merge", workflow.DefaultVersion, versionFoldBeforeMerge) >= versionFoldBeforeMerge && t.drainFolds() {
			return verdict{reason: "newer images folded in"}, true, nil
		}
		*res = gateresults.MergeResult{}
		v, decided, err := t.gateActivity(false, mergeOptions(), res, stepnames.ActivityMerge, t.mergeArgs(head, approver, met)...)
		if !decided && err == nil && res.Paused != "" {
			if v, stop := t.awaitWake(); stop {
				return v, true, nil
			}
			if workflow.GetVersion(t.ctx, "paused-turn", workflow.DefaultVersion, versionPausedTurn) >= versionPausedTurn {
				t.turnLost = true // main may move under the pause: the next turn merges it in
			}
			continue
		}
		if decided || err != nil || !v.retake {
			return v, decided, err
		}
	}
}

// conflictVerdict sends a pull request that no longer merges into its
// branch, main or its stage's, back to the agent. The worker bases its commit
// on the commit of that branch the merge brings in, so the branch's changes,
// .forgejo/ among them, stay the branch's.
// branch is the one that conflicts, "" for the one the pull request merges into.
func (t *taskRun) conflictVerdict(refusal, branch string) verdict {
	if branch != "" {
		why := "the branch " + branch + " no longer merges into this card's branch"
		return verdict{reason: why, conflict: true, findings: []string{why + ": " + refusal + ". " + worker.MergeAction(branch)}}
	}
	into := cmp.Or(t.pr.Into, kernel.MainBranch)
	why := "the pull request no longer merges into " + into
	return verdict{reason: why, conflict: true, findings: []string{
		why + ": " + into + " moved under it (Forgejo: " + refusal + "). " + worker.MergeAction(into)}}
}

// mergeOptions: a merge is retried a few times; its last attempt reports
// the failure (timeline, comment) instead of failing, and the workflow
// tries again later with the same approval.
func mergeOptions() workflow.ActivityOptions {
	return workflow.ActivityOptions{
		StartToCloseTimeout:    2 * time.Minute,
		ScheduleToCloseTimeout: 20 * time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:        10 * time.Second,
			MaximumInterval:        time.Minute,
			MaximumAttempts:        mergeAttempts,
			NonRetryableErrorTypes: []string{activityio.TerminalErrType},
		},
	}
}

const mergeAttempts = 5

// recordIgnored records a received signal that does not count.
func (t *taskRun) recordIgnored(name string, sig activityio.TaskSignal, why string) {
	detail := map[string]any{"signal": name, "author": sig.Author, "pr": sig.PR, "ignored": why}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, "signal", detail).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record signal", "error", err)
	}
}

// factoryPR runs a card for a pull request factoryd opened outside any
// card's workflow (roadmap 187) from the head of the pull request linked
// to it: like a roll's run it holds no session and takes the gates from
// running (set running, then verify sets in-review and runs the stages).
// Unlike a roll it runs no RollCommit — nothing writes its branch, the
// pull request exists already — and no agent answers its findings: they go
// to the human's approval, and a human's change
// request ends the task where a roll's next round would write what it asks:
// it closes the card and its pull request with the human's words,
// as Finish closes a closed card's issue
// (verify opens no pull request: the linked one is taken, t.orphanPR).
func (t *taskRun) factoryPR(head string) (string, error) {
	if final, why, ok := t.decided(); ok {
		return t.finish(final, why)
	}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivitySetState, t.taskID, "running").Get(t.ctx, nil); err != nil {
		return t.finish("failed", "set running: "+activityio.ErrMessage(err))
	}
	last := t.verify(head)
	if last.final != "" {
		return t.finish(last.final, last.reason)
	}
	if last.requested && t.factoryActions() {
		return t.finish("closed", factoryPRClosed+": "+strings.Join(last.findings, "; "))
	}
	reason := last.reason
	if reason == "" {
		reason = "changes requested"
	}
	return t.finish("failed", "factory pull request: "+reason+": "+strings.Join(last.findings, "; "))
}

// factoryActions: the card's approval offers what fits a factory pull
// request's head.
func (t *taskRun) factoryActions() bool {
	return t.orphanPR
}

// factoryPRClosed heads the reason of a factory pull request card a change
// request closed.
const factoryPRClosed = "no agent answers a change request on a pull request the factory opened, so it closes"
