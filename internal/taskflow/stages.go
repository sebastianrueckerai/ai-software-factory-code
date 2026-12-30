package taskflow

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// verify takes a pushed commit through its pull request, the checks and
// the review wait. A card for a pull request factoryd opened outside any
// card's workflow (roadmap 187) has that pull request already: with
// RunState's FactoryPR set, verify skips OpenPullRequest and takes the
// head straight to the stages.
func (t *taskRun) verify(commit string) (v verdict) {
	t.judged = append(t.judged, commit)
	t.head = commit
	defer func() { v.head = t.head }()
	if t.orphanPR {
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivitySetState, t.taskID, "in-review").Get(t.ctx, nil); err != nil {
			return verdict{final: "failed", reason: "set in-review: " + activityio.ErrMessage(err)}
		}
		return t.stages(commit)
	}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityOpenPullRequest, t.taskID, commit).Get(t.ctx, &t.pr); err != nil {
		if t.wipStart >= versionWipStart && activityio.IsWipHead(err) {
			// an interim head is no finished work and no gate judged it: a
			// session goes on from it
			t.judged = t.judged[:len(t.judged)-1]
			return verdict{wip: true, findings: []string{"the branch's head " + commit + " is a session's work in progress, which no gate judges: continue from it and finish the work"}, reason: "work in progress"}
		}
		return verdict{final: "failed", reason: "open pull request: " + activityio.ErrMessage(err)}
	}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivitySetState, t.taskID, "in-review").Get(t.ctx, nil); err != nil {
		return verdict{final: "failed", reason: "set in-review: " + activityio.ErrMessage(err)}
	}
	return t.stages(commit)
}

// resumeVerify is a resumed run's answer-verify: verify from the first
// stage and, where the gates refuse a head the agent moved past them,
// adopt the branch's head and verify it instead, its checks waited on,
// the same hold the normal gate path holds, bounded by maxHeadHolds. head
// is the head the answer re-entered the gate on; it takes the head the run
// adopted.
func (t *taskRun) resumeVerify(head *string) verdict {
	v := t.verify(*head)
	for v.final != "" && v.moved && (t.holds < maxHeadHolds || t.autoMovedHead >= versionAutoMovedHead) {
		var branch string
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityBranchHead, t.taskID).Get(t.ctx, &branch); err != nil {
			return verdict{final: "failed", reason: "read the branch head: " + activityio.ErrMessage(err)}
		}
		if branch == "" || branch == *head {
			break // a raced read: the gate's refusal stands
		}
		*head = branch
		if t.autoMovedHead >= versionAutoMovedHead {
			v = t.judgeAgain(branch)
			continue
		}
		t.holds++
		v = t.verify(branch)
	}
	*head = t.adopted(v, *head)
	return v
}

// adopted is the head a verification of commit ended on (verdict.head):
// one a stage adopted past commit, judged as commit was;
// commit when none did, or in a run from before.
func (t *taskRun) adopted(v verdict, commit string) string {
	if v.head == "" || v.head == commit {
		return commit
	}
	t.judged = append(t.judged, v.head)
	return v.head
}

// stages takes a pushed commit, its pull request open, through the pinned
// workflow's stages after the session: each stage's
// findings go where its on_findings says; approval and merge end it.
func (t *taskRun) stages(commit string) verdict {
	v := t.runStages(commit)
	// no gate beside the checks outlives the pass: one still running when
	// the pass ends (findings sent back, the task's end) is cancelled
	// before its findings land anywhere, and a question its escalation
	// asked is withdrawn when the head goes back (the task's end closes it)
	why := ""
	if v.final == "" {
		why = activityio.HeadBack
	}
	t.cancelBeside(why)
	// nor a checked head: a later pass reads its own head's checks
	t.checkedHead = ""
	return v
}

func (t *taskRun) runStages(commit string) verdict {
	t.round++
	t.pastGates = false
	if t.returns == nil {
		t.returns = map[string]int{}
	}
	g := gateresults.GateResults{Pin: t.cfg.PolicyVersion}
	var review gateresults.Review
	reviewed := false
	var capped []string // why findings meant for the agent go to the card
	var card []string
	var covered []string // the review findings this pass's card holds
	for _, s := range t.cfg.Stages {
		switch s.Name {
		case policy.StageScreening:
			continue
		case policy.StageAudit:
		case policy.StageApproval:
			if t.autoMovedHead >= versionAutoMovedHead {
				t.gatedChange, t.pastGates = t.changeSet(commit), true
			}
			if !t.queued() {
				return t.approval(commit, g, review, reviewed, capped, card, covered)
			}
			findings, v, stop := t.queueTurn(&commit, &g, &review)
			for !stop && len(findings) == 0 && t.turnLost {
				// a gate of the turn's checks asked a human, which left
				// the queue: a new turn before the approval
				findings, v, stop = t.queueTurn(&commit, &g, &review)
			}
			if !stop && len(findings) > 0 {
				i := slices.IndexFunc(t.cfg.Stages, func(s policy.Stage) bool { return s.Name == policy.StageChecks })
				v, stop = t.onFindings(t.cfg.Stages[i], g, findings, &capped, &card)
			}
			if !stop {
				v = t.approval(commit, g, review, reviewed, capped, card, covered)
			}
			if v.restage {
				if t.waitsOutOfQueue() {
					// the head the approval's turn merged on
					commit = t.head
				}
				v = t.restage(commit, g, review, reviewed, capped, card, covered)
			}
			t.leaveQueue(cmp.Or(v.reason, v.final))
			return v
		}
		if why := t.skipReason(s); why != "" {
			t.recordSkip(s.Name, why)
			continue
		}
		if s.Name == policy.StageChecks {
			// the review and the audit run beside the checks wait
			t.scheduleBeside(commit, &g)
		}
		findings, v, stop := t.runStage(s.Name, &commit, &g, &review)
		if stop {
			return v
		}
		if v.moved && len(findings) > 0 {
			// the policy stage held a moved head and ran the checks stage
			// on it: its findings are the checks
			// stage's, whose on_findings sends them where they belong
			i := slices.IndexFunc(t.cfg.Stages, func(s policy.Stage) bool { return s.Name == policy.StageChecks })
			if v, stop = t.onFindings(t.cfg.Stages[i], g, findings, &capped, &card); stop {
				t.cancelBeside(activityio.ChecksFailed)
				return v
			}
			continue
		}
		reviewed = reviewed || s.Name == policy.StageReview
		if s.Name == policy.StageReview && review.Verdict == "" && !t.rolling {
			card = append(card, s.Name+": "+noVerdict+cmp.Or(review.Note, "no reason recorded"))
			continue
		}
		if s.Name == policy.StageReview && t.remarked(review) {
			if g.Policy.Into != "" {
				continue // a remark holds no merge into the stage's branch
			}
			card = append(card, s.Name+": remark, no finding: "+review.Summary)
			continue
		}
		if len(findings) == 0 {
			if s.Name == policy.StagePolicy {
				if v, stop := t.cheatFindings(g, &capped, &card); stop {
					return v
				}
			}
			continue
		}
		if s.Name == policy.StageReview && s.OnFindings == policy.FindingsAgent && !t.rolling {
			// a review that repeats a finding an approval adjudicated (the
			// approver overruled it) bounces no session for it (roadmap
			// 192): the repeat goes on the card as evidence
			var fresh []string
			for _, f := range findings {
				if t.overruled(f) {
					card = append(card, s.Name+": "+f)
					covered = activityio.AppendNew(covered, f)
					continue
				}
				fresh = append(fresh, f)
			}
			findings = fresh
			if len(findings) == 0 {
				continue
			}
			if len(review.Disputed) > 0 && workflow.GetVersion(t.ctx, "finding-disputes", workflow.DefaultVersion, versionFindingDisputes) >= versionFindingDisputes {
				if v, stop := t.dispute(commit, review.Disputed); stop {
					return v
				}
			}
		}
		if v, stop := t.onFindings(s, g, findings, &capped, &card); stop {
			if s.Name == policy.StageChecks && v.final == "" {
				t.cancelBeside(activityio.ChecksFailed)
			}
			return v
		}
		if s.Name == policy.StageReview {
			// the card holds these findings (on_findings sent them there
			// at the cap or for a human): an approval over them
			// adjudicates them
			for _, f := range findings {
				covered = activityio.AppendNew(covered, f)
			}
		}
	}
	return verdict{final: "failed", reason: "the workflow has no approval stage"}
}

// runStage runs one stage on head and returns its findings, or stop with
// the task's verdict (a terminal signal, a failed activity); a re-run of
// the checks moves head. A name without a function returns no findings.
func (t *taskRun) runStage(name string, head *string, g *gateresults.GateResults, review *gateresults.Review) (findings []string, v verdict, stop bool) {
	t.head = *head
	if stage, ok := gateStages()[name]; ok {
		return stage(t, name, head, g, review)
	}
	return nil, verdict{}, false
}

type gateStage func(t *taskRun, name string, head *string, g *gateresults.GateResults, review *gateresults.Review) (findings []string, v verdict, stop bool)

// gateStages names the function of each gate stage that runs on a head.
func gateStages() map[string]gateStage {
	return map[string]gateStage{
		policy.StageChecks:       (*taskRun).stageChecks,
		policy.StageReproduction: (*taskRun).stageReproduction,
		policy.StagePolicy:       (*taskRun).stagePolicy,
		policy.StageMigration:    (*taskRun).stageMigration,
		policy.StageReview:       (*taskRun).stageReview,
		policy.StageAudit:        (*taskRun).stageAudit,
	}
}

// noVerdict heads the card finding of a review that gave no verdict.
const noVerdict = "the review gave no verdict: "

// reviewHistory opens the history lines of the review stage's findings.
const reviewHistory = policy.StageReview + ", round "

// capReached heads the card of a task at its session cap.
const CapReached = "the session cap is reached: every finding sent to the agent so far goes to a human"

// CapReachedLadder heads the card of a run at its session cap from
// versionLastRoundFindings on: the findings go back to the loop and the
// ladder judges the stop, so no finding goes to a human first.
const CapReachedLadder = "the session cap is reached: the findings go back to the loop and the ladder judges this stop"

// noAgent heads the card of a factory pull request card whose stages found
// what an agent's card would go back with.
const noAgent = "the factory opened this pull request and no agent works on it, so the findings meant for an agent go to a human"

// TimeCapReached heads the card of a task whose agent time ran out with
// sessions of its cap still left.
const TimeCapReached = "the agent time is used up: every finding sent to the agent so far goes to a human"

// TimeCapReachedLadder heads that card from versionLastRoundFindings on: the
// ladder judges the stop before a human is asked.
const TimeCapReachedLadder = "the agent time is used up: the ladder judges this stop before a human is asked"

// maxHeadHolds bounds the heads one run adopts after the agent moved them
// past the gates: an agent that keeps pushing past its
// gates is not waiting for the workflow (tasks t-2f712335c14f and
// t-8a7674a7d9e5, 2026-10-23). Past the bound, the gate's refusal fails a
// run from before versionAutoMovedHead; from it on, the bound counts the
// restarts of the gates, and past it the card waits for a human (hold).
const maxHeadHolds = 3

// changedHead is why a card leaves its merge queue when its head changes
// what the gates did not judge (movedPast).
const changedHead = "the head changes what the gates did not judge: every gate runs again"

func (t *taskRun) stageChecks(name string, head *string, g *gateresults.GateResults, review *gateresults.Review) (findings []string, v verdict, stop bool) {
	commit := *head
	failed := func(what string, err error) (verdict, bool) {
		return verdict{final: "failed", reason: what + ": " + activityio.ErrMessage(err)}, true
	}
	var checks activityio.ChecksResult
	onRedMain, v, decided, err := t.waitChecks(commit, true, &checks)
	if decided {
		return nil, v, true
	}
	if err != nil {
		v, stop = failed("wait for checks", err)
		return nil, v, stop
	}
	if final, why, ok := t.decided(); ok {
		return nil, verdict{final: final, reason: why}, true
	}
	if onRedMain {
		// main is green now: merge it in, or run the checks again on a head
		// that holds it
		var sync activityio.SyncResult
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivitySyncWithMain, t.taskID, t.pr.Number, commit).Get(t.ctx, &sync); err != nil {
			v, stop = failed("merge main into the pull request", err)
			return nil, v, stop
		}
		if sync.Conflict != "" {
			return nil, t.conflictVerdict(sync.Conflict, sync.Branch), true
		}
		if *head = sync.To; sync.To == commit {
			if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRerunChecks, t.taskID, commit).Get(t.ctx, head); err != nil {
				v, stop = failed("re-run the checks", err)
				return nil, v, stop
			}
		}
		return t.nextHead(name, commit, head, g, review, activityio.HeadMoved)
	}
	switch checks.State {
	case activityio.ChecksMoved:
		*head = checks.Head
		return t.nextHead(name, commit, head, g, review, activityio.HeadMoved)
	case activityio.ChecksNoRun:
		// one re-fire per head: a head the re-fire made that starts no
		// run either ends the card
		if commit == t.refiredHead {
			return nil, verdict{final: "failed", reason: fmt.Sprintf("no CI run started on %s, the empty commit that fired the checks of the head before it once more", commit)}, true
		}
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRerunChecks, t.taskID, commit).Get(t.ctx, head); err != nil {
			v, stop = failed("re-run the checks", err)
			return nil, v, stop
		}
		t.refiredHead = *head
		return t.nextHead(name, commit, head, g, review, activityio.HeadMoved)
	}
	if checks.State == activityio.ChecksFailure {
		// a red head runs again when it comes back red; the update's own
		// move runs again at once, each head but its re-run's, so a head
		// the merge queue's sync made gets its own re-run too
		again := commit == t.redHead && commit != t.rerunHead
		if t.bump {
			again = commit != t.bumpRerun
		}
		if !again {
			t.redHead = commit
		} else {
			if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRerunChecks, t.taskID, commit).Get(t.ctx, head); err != nil {
				v, stop = failed("re-run the checks", err)
				return nil, v, stop
			}
			t.rerunHead = *head
			if t.bump {
				t.bumpRerun = *head
			}
			return t.nextHead(name, commit, head, g, review, activityio.ChecksFailed)
		}
	}
	switch checks.State {
	case activityio.ChecksSuccess:
		g.ChecksPassed = true
	case activityio.ChecksTimeout:
		return nil, verdict{final: "failed", reason: fmt.Sprintf("checks did not finish within %s", t.checksBound())}, true
	case activityio.ChecksFailure:
		if t.bump {
			if v, stop := t.bumpRed(checks.Failed); stop {
				return nil, v, true
			}
		}
		findings := checks.Findings
		if len(findings) == 0 {
			findings = []string{"the checks failed on " + commit}
		}
		if commit == t.syncedHead {
			for i, f := range findings {
				findings[i] = queuePrefix + f
			}
		}
		return findings, verdict{}, false
	}
	return nil, verdict{}, false
}

func (t *taskRun) stagePolicy(name string, head *string, g *gateresults.GateResults, review *gateresults.Review) (findings []string, v verdict, stop bool) {
	commit := *head
	failed := func(what string, err error) (verdict, bool) {
		return verdict{final: "failed", reason: what + ": " + activityio.ErrMessage(err)}, true
	}
	err := workflow.ExecuteActivity(t.short, stepnames.ActivityGatePolicy, t.taskID, t.pr.Number, commit, t.cfg.PolicyVersion).Get(t.ctx, &g.Policy)
	for err != nil && activityio.IsHeadMoved(err) {
		// the agent moved the head past its gates: hold the head, not
		// the task. From versionAutoMovedHead on, every stage runs
		// again on it from the first; before, the checks run on it,
		// and a green one is gated again
		if t.holds >= maxHeadHolds && t.autoMovedHead < versionAutoMovedHead {
			break // the gate's refusal fails the task below
		}
		var branch string
		if e := workflow.ExecuteActivity(t.short, stepnames.ActivityBranchHead, t.taskID).Get(t.ctx, &branch); e != nil {
			v, stop = failed("read the branch head", e)
			return nil, v, stop
		}
		if branch == "" || branch == commit {
			break // a raced read: the gate's refusal stands
		}
		if t.autoMovedHead >= versionAutoMovedHead {
			// every stage runs again on the moved head, from the first
			t.cancelBeside(changedHead)
			return nil, t.judgeAgain(branch), true
		}
		t.holds++
		*head = branch
		t.checkedHead, g.ChecksPassed = "", false
		cf, cv, cstop := t.runStage(policy.StageChecks, head, g, review)
		if cstop {
			return cf, cv, true
		}
		if len(cf) > 0 {
			// the moved head's red checks go out as the checks
			// stage's findings: this stage's on_findings would fail
			// the task for them
			cv.moved = true
			return cf, cv, false
		}
		commit = *head // the checks' re-run may have moved it
		err = workflow.ExecuteActivity(t.short, stepnames.ActivityGatePolicy, t.taskID, t.pr.Number, commit, t.cfg.PolicyVersion).Get(t.ctx, &g.Policy)
	}
	if err != nil {
		v, stop = failed("policy gate", err)
		// the refusal of a head the agent moved past the gates keeps
		// its type: a resumed run's answer-verify holds it
		v.moved = activityio.IsHeadMoved(err)
		return nil, v, stop
	}
	// the plan card's companion pins read live at each pass,
	// so a held card that wakes reads them again
	var cs []gateresults.CompanionGate
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityGateCompanion, t.taskID).Get(t.ctx, &cs); err != nil {
		v, stop = failed("companion gate", err)
		return nil, v, stop
	}
	g.Companions = cs
	ready := *g
	ready.ChecksPassed = true // the checks stage answers for them
	unseen, _, _ := AutoMerge(ready, gateresults.Review{}, t.source)
	t.ownMove = g.Policy.OwnMove && unseen
	if g.Policy.Outcome == policy.OutcomeForbidden {
		return []string{fmt.Sprintf("policy version %d: risk class %s is forbidden to agents: %s",
			g.Policy.PolicyVersion, g.Policy.Class, strings.Join(g.Policy.Paths, ", "))}, verdict{}, false
	}
	return nil, verdict{}, false
}

func (t *taskRun) stageMigration(name string, head *string, g *gateresults.GateResults, review *gateresults.Review) (findings []string, v verdict, stop bool) {
	failed := func(what string, err error) (verdict, bool) {
		return verdict{final: "failed", reason: what + ": " + activityio.ErrMessage(err)}, true
	}
	if len(g.Policy.Migrations) == 0 || g.Policy.MigrationsMerge {
		return nil, verdict{}, false
	}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityGateMigration, t.taskID, t.pr.Number, g.Policy.Migrations).Get(t.ctx, nil); err != nil {
		v, stop = failed("migration gate", err)
		return nil, v, stop
	}
	lines := []string{"schema migration, human review required: " + strings.Join(g.Policy.Migrations, ", ")}
	if removals := slices.DeleteFunc(slices.Clone(g.Policy.Migrations), func(p string) bool { return !schema.NamedRemoval(p) }); len(removals) > 0 {
		lines = append(lines, "removal, which a revert does not bring back: "+strings.Join(removals, ", "))
	}
	return lines, verdict{}, false
}

func (t *taskRun) stageReproduction(name string, head *string, g *gateresults.GateResults, review *gateresults.Review) (findings []string, v verdict, stop bool) {
	commit := *head
	failed := func(what string, err error) (verdict, bool) {
		return verdict{final: "failed", reason: what + ": " + activityio.ErrMessage(err)}, true
	}
	v, decided, err := t.reproduction(&g.Reproduction, commit)
	if decided {
		return nil, v, true
	}
	if err != nil {
		v, stop = failed("reproduction gate", err)
		return nil, v, stop
	}
	if g.Reproduction.Unfiled {
		return []string{reproUnfiled}, verdict{}, false
	}
	if !g.Reproduction.Passed() {
		return []string{fmt.Sprintf("the task's reproduction command failed (exit %d) against %s: %s\noutput tail:\n%s",
			g.Reproduction.Exit, commit, g.Reproduction.Command, g.Reproduction.Output)}, verdict{}, false
	}
	return nil, verdict{}, false
}

// reproUnfiled is the finding of an Unfiled reproduction.
const reproUnfiled = "an alert filed this card, and the session that made this change filed no reproduction. " +
	"Call `file_repro` before you end, with one of its two forms. " +
	"The first is `command`, the shell command that shows the fault. The gate runs it at the commit that was live when the alert fired, where it must fail, " +
	"and on your change, where it must pass. When the test itself builds the state before the fix, set `in_test` too. " +
	"The second is `not_reproduced`, the fault you fixed and why your change fixes it, when no command shows the fault"

func (t *taskRun) stageReview(name string, head *string, g *gateresults.GateResults, review *gateresults.Review) (findings []string, v verdict, stop bool) {
	commit := *head
	v, decided, err := t.besideGate(policy.StageReview, gateresults.GateReview, commit, review, stepnames.ActivityModelReview, t.taskID, t.pr, commit, *g, gateresults.LastVerdict(t.reviews), len(t.reviews)+1)
	if decided {
		return nil, v, true
	}
	if err != nil {
		*review = gateresults.Review{Note: "model review failed: " + activityio.ErrMessage(err)}
		t.notRunRow(policy.StageReview, t.pr.Number, commit, len(t.reviews)+1, activityio.ErrMessage(err))
		// the activity recorded nothing: a restart rebuilds the
		// reviews from the timeline
		detail := map[string]any{"pr": t.pr.Number, "commit": commit, "note": review.Note, "round": len(t.reviews) + 1}
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, "model_review", detail).Get(t.ctx, nil); err != nil {
			workflow.GetLogger(t.ctx).Warn("record the failed review", "error", err)
		}
	}
	t.reviews = append(t.reviews, *review)
	if final, why, ok := t.decided(); ok {
		return nil, verdict{final: final, reason: why}, true
	}
	if review.MovedTo != "" && t.autoMovedHead >= versionAutoMovedHead {
		// the review found the pull request on another head: every
		// stage runs again on it, from the first
		t.cancelBeside(changedHead)
		return nil, t.judgeAgain(review.MovedTo), true
	}
	if review.Verdict == "concerns" {
		if len(review.Findings) == 0 {
			if len(review.Dropped) > 0 {
				return nil, verdict{}, false
			}
			return []string{"model review: " + review.Summary}, verdict{}, false
		}
		return review.Findings, verdict{}, false
	}
	return nil, verdict{}, false
}

func (t *taskRun) stageAudit(name string, head *string, g *gateresults.GateResults, review *gateresults.Review) (findings []string, v verdict, stop bool) {
	commit := *head
	return t.audit(commit, g)
}

// notRunRow records that the review or the audit of kind failed for good
// on commit, at round, for reason: its activity wrote no row, so the
// workflow writes the one the monitor's review_refused_not_run reads,
// beside its own failure ask. A run from before queue-waits records
// none, so its history stands (the call sits under that gate alone).
func (t *taskRun) notRunRow(kind string, pr int64, commit string, round int, reason string) {
	if t.queueWaits < versionQueueWaits {
		return
	}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordNotRun, t.taskID, kind, pr, commit, round, reason).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record the "+kind+" that did not run", "task", t.taskID, "error", err)
	}
}

// remarked: the review answered concerns and named no finding,
// a remark on the card.
func (t *taskRun) remarked(review gateresults.Review) bool {
	return review.Verdict == "concerns" && len(review.Findings) == 0
}

// approval takes the head through the approval stage: the card holds the
// findings capped for a human (with the history) and every other card
// finding; reviewed: the last review ran in this pass. covered: the
// review findings the card shows, which an approval over it adjudicates.
// The criteria gate runs first, once, on the head
// the request will name; its findings are card findings, for the human.
// Its stand rides g and its findings go to the
// agent as a stage's do, to the card at the cap.
func (t *taskRun) approval(commit string, g gateresults.GateResults, review gateresults.Review, reviewed bool, capped, card, covered []string) verdict {
	t.head = commit
	var res gateresults.CriteriaResult
	v, decided, err := t.criteria(&res, commit)
	if err != nil {
		return verdict{final: "failed", reason: "criteria gate: " + activityio.ErrMessage(err)}
	}
	if decided {
		return v
	}
	t.carried = res.Carried
	g.Criteria = res.Stand
	if len(res.Findings) > 0 {
		if v, stop := t.onFindings(criteriaStage, g, res.Findings, &capped, &card); stop {
			return v
		}
	}
	card = append(card, res.Card...)
	earlier := t.reviews
	if reviewed {
		earlier = t.reviews[:len(t.reviews)-1]
	}
	if len(capped) > 0 {
		card = append(append(capped, t.history...), card...)
		for _, f := range historyReviewFindings(t.history) {
			covered = activityio.AppendNew(covered, f)
		}
	}
	return t.approve(commit, g, review, slices.Clone(earlier), card, covered)
}

// criteriaStage is the criteria gate as a stage whose findings go to the
// agent: the approval stage runs the gate, so no
// policy stage names it.
var criteriaStage = policy.Stage{Name: "criteria", OnFindings: policy.FindingsAgent}

// overruled: whether an approval has adjudicated the review finding f
// (roadmap 192).
func (t *taskRun) overruled(f string) bool {
	return slices.ContainsFunc(t.reviews, func(r gateresults.Review) bool {
		_, ok := r.Adjudicated[f]
		return ok
	})
}

// historyReviewFindings are the review stage's findings the history holds
// (a capped card shows them), as findings, not as lines.
func historyReviewFindings(history []string) (out []string) {
	for _, h := range history {
		if rest, ok := strings.CutPrefix(h, reviewHistory); ok {
			if _, f, ok := strings.Cut(rest, ": "); ok {
				out = append(out, f)
			}
		}
	}
	return out
}

// adjudicate records an approval's overrule on the findings its card
// covered (roadmap 192): who approved, why and when,
// on the review that found them and on the timeline, so a later review
// that repeats one bounces no session for it and a healed run rebuilds
// the overrule. A covered line no review's finding backs (the no-verdict
// note, a summary the review gave without findings) adjudicates nothing.
func (t *taskRun) adjudicate(covered []string, sig activityio.TaskSignal) {
	if len(covered) == 0 {
		return
	}
	adj := gateresults.Adjudication{By: sig.Author, Why: cmp.Or(strings.TrimSpace(sig.Body), gateresults.ConsoleApproved), When: workflow.Now(t.ctx)}
	for _, f := range covered {
		if !slices.ContainsFunc(t.reviews, func(r gateresults.Review) bool { return slices.Contains(r.Findings, f) }) {
			continue
		}
		for i := range t.reviews {
			if !slices.Contains(t.reviews[i].Findings, f) {
				continue
			}
			if t.reviews[i].Adjudicated == nil {
				t.reviews[i].Adjudicated = map[string]gateresults.Adjudication{}
			}
			t.reviews[i].Adjudicated[f] = adj
		}
		detail := map[string]any{"finding": f, "by": adj.By, "why": adj.Why}
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, activityio.StepAdjudicated, detail).Get(t.ctx, nil); err != nil {
			workflow.GetLogger(t.ctx).Warn("record the adjudicated finding", "task", t.taskID, "error", err)
		}
	}
}

// onFindings sends stage s's findings where its on_findings says: stop
// with the task's verdict (fail, or back to the agent), or onto the card,
// capped when the stage's max_returns is spent or there is no agent
// (noAgent). At the last round the findings go back to the loop whose cap
// trips the case the rungs judge (versionLastRoundFindings).
func (t *taskRun) onFindings(s policy.Stage, g gateresults.GateResults, findings []string, capped, card *[]string) (verdict, bool) {
	t.lastGates = g
	switch s.OnFindings {
	case policy.FindingsFail:
		t.moveFailed = true
		return verdict{final: "failed", reason: s.Name + ": " + strings.Join(findings, "; ")}, true
	case policy.FindingsAgent:
		if t.rolling {
			// no agent answers a roll: roll() fails on them unless a
			// fold moved the head
			return verdict{findings: findings, reason: s.Name + " failed"}, true
		}
		t.remember(s.Name, 0, findings)
		limit := ""
		switch {
		case t.orphanPR:
			limit = noAgent
		case t.lastRound && t.lastRoundFindings < versionLastRoundFindings:
			limit = CapReached
		case s.MaxReturns != nil && t.returns[s.Name] >= *s.MaxReturns:
			limit = fmt.Sprintf("%s reached its max_returns of %d: its findings go to a human", s.Name, *s.MaxReturns)
		}
		if limit != "" {
			*capped = activityio.AppendNew(*capped, limit)
			t.recordFindings(s.Name, "card", 0, findings)
			return verdict{}, false
		}
		t.recordFindings(s.Name, "agent", 0, findings)
		t.returns[s.Name]++
		return verdict{findings: findings, stronger: t.returns[s.Name] > t.strongerAfter(),
			reason: s.Name + " findings went back to the agent"}, true
	}
	for _, f := range findings {
		*card = append(*card, s.Name+": "+f)
	}
	return verdict{}, false
}

// cheatFindings sends the policy gate's anti-cheat findings, its factory
// files' and the card's line-bound refusal where the checks stage's
// on_findings sends its own: the policy stage's rule is fail by a floor
// and would fail the task for a skipped test — and the over-bound head
// still has its exits, the agent's merge or a human's extend. They are
// the policy stage's on the record: green checks do not settle them.
func (t *taskRun) cheatFindings(g gateresults.GateResults, capped, card *[]string) (verdict, bool) {
	findings := slices.Concat(g.Policy.Cheats, g.Policy.FactoryFiles)
	if t.trackOnce < versionTrackOnce && g.Policy.OverBound != "" {
		findings = append(findings, g.Policy.OverBound)
	}
	if len(findings) == 0 {
		return verdict{}, false
	}
	i := slices.IndexFunc(t.cfg.Stages, func(s policy.Stage) bool { return s.Name == policy.StageChecks })
	s := t.cfg.Stages[i]
	if workflow.GetVersion(t.ctx, "policy-findings-stage", workflow.DefaultVersion, versionPolicyFindingsStage) >= versionPolicyFindingsStage {
		s.Name = policy.StagePolicy
	}
	return t.onFindings(s, g, findings, capped, card)
}

// recordFindings keeps findings meant for the agent on the timeline, sent
// to it or to the card at a cap: a new run rebuilds its stage memory from
// them (Reconcile). attempt: a session's findings.
func (t *taskRun) recordFindings(stage, to string, attempt int, findings []string) {
	detail := map[string]any{"stage": stage, "round": t.round, "to": to, "findings": findings}
	if attempt > 0 {
		detail["attempt"] = attempt
	}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, "stage_findings", detail).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record stage findings", "error", err)
	}
}

// remember adds findings from stage to the history the card shows.
func (t *taskRun) remember(stage string, attempt int, findings []string) {
	for _, f := range findings {
		t.history = append(t.history, activityio.HistoryLine(stage, t.round, attempt, f))
	}
}

// sessionReturn keeps a session's findings in the stage memory under stage
// "supervisor:<trip>", "session" for none: a
// retry_stronger's to the stronger rung, on the last attempt too, so a new
// run starts there (Reconcile's Climbed); else to the card on the last
// attempt, else to the agent, where a redirect or no push counts as the
// stage's return. stronger: the next session takes the stronger rung.
func (t *taskRun) sessionReturn(res activityio.SessionResult, attempt int, last bool) (stronger bool) {
	stage := "session"
	if res.Trip != "" {
		stage = "supervisor:" + res.Trip
	}
	to := "agent"
	switch {
	case res.Outcome == activityio.OutcomeRetryStronger:
		to = "stronger"
	case last:
		to = "card"
	}
	t.remember(stage, attempt, res.Findings)
	t.recordFindings(stage, to, attempt, res.Findings)
	if to != "agent" {
		return false
	}
	if t.returns == nil {
		t.returns = map[string]int{}
	}
	t.returns[stage]++
	return t.returns[stage] > t.strongerAfter()
}

// skipReason is why stage s does not run for this task, "" when it runs.
func (t *taskRun) skipReason(s policy.Stage) string {
	switch {
	case !s.Enabled:
		return "disabled"
	case s.When == policy.WhenOutsider && t.standing != harness.StandingOutside:
		return "the issue's author is not an outside account"
	case s.Name == policy.StageAudit && t.rolling:
		return "a roll task only bumps image digests main CI built, and makes no model call"
	case s.Name == policy.StageAudit && t.cfg.Task.NoAudit:
		return gateresults.AuditNotSwitchedOn
	case s.Name == policy.StageReview && t.ownMove:
		return "the pull request holds the factory's own move alone, which its checks judge, and its merge needs no human"
	}
	return ""
}

func (t *taskRun) recordSkip(stage, why string) {
	detail := map[string]any{"stage": stage, "reason": why}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, kernel.StepStageSkipped, detail).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record skipped stage", "error", err)
	}
}

// capHead heads the card at the session cap: the ladder's wording for a run
// from versionLastRoundFindings on, the old one for a run from before.
func (t *taskRun) capHead() string {
	if t.lastRoundFindings >= versionLastRoundFindings {
		return CapReachedLadder
	}
	return CapReached
}

// timeCapHead is capHead for the agent-time cap.
func (t *taskRun) timeCapHead() string {
	if t.lastRoundFindings >= versionLastRoundFindings {
		return TimeCapReachedLadder
	}
	return TimeCapReached
}

// sessionCapCard is the escalation of sessions at the cap: head names the
// cap, capReached or TimeCapReached, last is how the last round ended,
// findings those the next session would get; the history, then each of
// them no history line holds, newest kept.
func (t *taskRun) sessionCapCard(head, last string, findings []string) cases.Stop {
	return CapStopReason(head, last, t.history, findings)
}

// CapStopReason is the stop of a card at a cap: head names the cap
// (CapReachedLadder, TimeCapReachedLadder), last is how the last round
// ended, history the run's lines and findings those the next session
// would get; the history, then each finding no history line holds, newest
// kept. An agent-time head's case is the agent-time cap's, any other the
// session cap's.
func CapStopReason(head, last string, history, findings []string) cases.Stop {
	kind := casekinds.CaseSessionCap
	if head == TimeCapReached || head == TimeCapReachedLadder {
		kind = casekinds.CaseAgentTimeCap
	}
	lines := slices.Clone(history)
	for _, f := range findings {
		if !slices.ContainsFunc(history, func(h string) bool { return strings.HasSuffix(h, ": "+f) }) {
			lines = append(lines, f)
		}
	}
	packed, leftOut := activityio.PackCardLines(lines)
	head += "\nlast: " + textutil.Truncate(last, activityio.MaxCardLine)
	if leftOut > 0 {
		head += fmt.Sprintf("\n- (%d earlier findings left out)", leftOut)
	}
	return cases.Stop{Reason: head + packed, Kind: kind}
}

// workStateLines is the work state a stop hands the human: each finding
// and the last review's verdict as a "- " line, the newest kept.
func workStateLines(findings []sessionfacts.CheckFinding, review *gateresults.Review) string {
	lines := make([]string, 0, len(findings)+1)
	for _, f := range findings {
		lines = append(lines, f.Text)
	}
	if review != nil && review.Verdict != "" {
		lines = append(lines, "review: "+review.Verdict)
	}
	packed, _ := activityio.PackCardLines(lines)
	return packed
}

// audit is the audit stage: the findings line that sends
// the card, which shows the audit, to a human; the audit beside the
// checks wait is taken here. An audit that failed
// for good is a finding too.
func (t *taskRun) audit(commit string, g *gateresults.GateResults) (findings []string, v verdict, stop bool) {
	var a gateresults.AuditResult
	v, decided, err := t.besideGate(policy.StageAudit, gateresults.GateAudit, commit, &a, stepnames.ActivityGateAudit, t.taskID, t.pr, commit, *g, t.round)
	if decided {
		return nil, v, true
	}
	if err != nil {
		a = gateresults.AuditResult{Verdict: gateresults.AuditFindings, Findings: []gateresults.AuditFinding{{Item: gateresults.AuditNoVerdict, Why: "the audit failed: " + activityio.ErrMessage(err)}}}
		t.notRunRow(policy.StageAudit, t.pr.Number, commit, t.round, "the audit failed: "+activityio.ErrMessage(err))
		detail := map[string]any{"pr": t.pr.Number, "commit": commit, "verdict": a.Verdict, "findings": a.Findings}
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, "audit", detail).Get(t.ctx, nil); err != nil {
			workflow.GetLogger(t.ctx).Warn("record the failed audit", "error", err)
		}
	}
	if final, why, ok := t.decided(); ok {
		return nil, verdict{final: final, reason: why}, true
	}
	if a.Skipped != "" {
		return nil, verdict{}, false
	}
	if a.MovedTo != "" && t.autoMovedHead >= versionAutoMovedHead {
		t.cancelBeside(changedHead)
		return nil, t.judgeAgain(a.MovedTo), true
	}
	g.Audit = &a
	switch n := len(a.Findings); n {
	case 0:
		return nil, verdict{}, false
	case 1:
		return []string{"the security audit reports 1 finding for a human"}, verdict{}, false
	default:
		return []string{fmt.Sprintf("the security audit reports %d findings for a human", n)}, verdict{}, false
	}
}

// headGreen is the approval stage's guard: before
// any request it reads the staged head's combined status once — the read
// the approver does by hand, the checks wait's without its wait, so a
// moved head (the queue's sync re-ran only the checks) is read as it now
// is. Success leaves the request to approve as before; a red head goes
// back through the checks stage's on_findings with the failing checks
// named, so no approval request exists while the head is not green; red
// says the findings went onto the card instead (a cap, no agent). A
// pending head is not red: the wait the checks
// stage runs answers it, within the task's checks timeout, so its
// conclusion alone proceeds — green to the request, red back as above,
// none the checks stage's timeout. After the cheap turn it reads the
// checked head, whose checks hold for the synced one.
func (t *taskRun) headGreen(commit string, g gateresults.GateResults, card *[]string) (v verdict, stop, red bool) {
	commit = cmp.Or(t.checkedHead, commit)
	var checks activityio.ChecksResult
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityHeadChecks, t.taskID, commit).Get(t.ctx, &checks); err != nil {
		return verdict{final: "failed", reason: "read the head's checks: " + activityio.ErrMessage(err)}, true, false
	}
	if final, why, ok := t.decided(); ok {
		return verdict{final: final, reason: why}, true, false
	}
	if checks.State == activityio.ChecksPending {
		_, v, decided, err := t.waitChecks(commit, false, &checks)
		if decided {
			return v, true, false
		}
		if err != nil {
			return verdict{final: "failed", reason: "wait for checks: " + activityio.ErrMessage(err)}, true, false
		}
		if final, why, ok := t.decided(); ok {
			return verdict{final: final, reason: why}, true, false
		}
	}
	switch checks.State {
	case activityio.ChecksSuccess:
		return verdict{}, false, false
	case activityio.ChecksTimeout:
		return verdict{final: "failed", reason: fmt.Sprintf("checks did not finish within %s", t.checksBound())}, true, false
	}
	// ChecksFailure lands here: a pending head the wait above has
	// answered already, so this is a concluded red.
	findings := checks.Findings
	if len(findings) == 0 {
		findings = []string{"the checks are not green on " + commit}
	}
	if commit == t.syncedHead {
		for i, f := range findings {
			findings[i] = queuePrefix + f
		}
	}
	i := slices.IndexFunc(t.cfg.Stages, func(s policy.Stage) bool { return s.Name == policy.StageChecks })
	var capped []string
	if v, stop := t.onFindings(t.cfg.Stages[i], g, findings, &capped, card); stop {
		return v, true, false
	}
	if len(capped) > 0 {
		// the stages' pass may have put the same lines on the card
		var lines []string
		for _, l := range slices.Concat(capped, t.history, *card) {
			lines = activityio.AppendNew(lines, l)
		}
		*card = lines
	}
	return verdict{}, false, true
}

// movedPast decides head, a head of the pull request no gate judged (the
// merge gate's update, the merge queue's sync, a push, the head a re-run
// of the checks found), on every path that merges (versionAutoMovedHead):
// again is false when head's change set equals judged, the one stored when
// the gates passed, or before they passed the one of the head the stages
// so far judged, so it goes on after its checks alone. Any other head
// leaves the merge queue and goes through every gate from the first, v the
// verdict of that pass; a change set that cannot be read counts as
// different.
func (t *taskRun) movedPast(head, judged string) (v verdict, again bool) {
	if t.autoMovedHead < versionAutoMovedHead {
		return verdict{}, false
	}
	if set := t.changeSet(head); set != "" && set == judged {
		return verdict{}, false
	}
	if t.pastGates && t.queued() {
		t.leaveQueue(changedHead)
	}
	return t.judgeAgain(head), true
}

// headsKeptMoving opens the failure of a run from before
// versionAutoMovedHead whose pull request's head moved past its gates more
// than maxHeadHolds times; heldStop opens the stop of a later run.
const (
	headsKeptMoving = "the pull request's head kept moving past its gates"
	heldStop        = "the pull request's head moved past its gates"
)

// judgeAgain starts every stage again from the first on head, a head of
// the pull request no gate judged, as one more held head (hold).
func (t *taskRun) judgeAgain(head string) verdict {
	if v, stop := t.hold(head); stop {
		return v
	}
	return t.verify(head)
}

// hold counts head among the heads held past the gates over the run
// (versionAutoMovedHead): every restart of the gates, whatever moved the
// head. A moved head with the gated change set runs no gate again and is
// not one. Past maxHeadHolds the card stops for a human before any gate
// runs again, and the case names the count and the heads that moved. Every
// answer starts the count afresh: stop with the verdict when it decides
// the card, else head is the first of the new count.
func (t *taskRun) hold(head string) (verdict, bool) {
	if t.holds >= maxHeadHolds {
		why := fmt.Sprintf("%s %d times (%s): by a push to the branch, or by the merge queue's merge of a main that changed the pull request's files. Answer to judge %s, or close the card.",
			heldStop, t.holds, strings.Join(t.heldHeads, ", "), head)
		t.holds, t.heldHeads = 0, nil
		if v, stop := t.gateEscalated(cases.Stop{Reason: why, Kind: casekinds.CaseOther}); stop {
			return v, true
		}
	}
	t.holds++
	t.heldHeads = append(t.heldHeads, head)
	return verdict{}, false
}

// changeSet is head's change set against main (ChangeSet), "" when it
// cannot be read within changeSetOptions' attempts.
func (t *taskRun) changeSet(head string) string {
	var set string
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(t.ctx, changeSetOptions()), stepnames.ActivityChangeSet, t.taskID, head).Get(t.ctx, &set); err != nil {
		return ""
	}
	return set
}

// changeSetOptions bound the read of a change set to 3 attempts within a
// minute: a Forgejo that fails longer leaves the change set unread, so the
// head goes through the gates instead of holding the run.
func changeSetOptions() workflow.ActivityOptions {
	return workflow.ActivityOptions{
		StartToCloseTimeout:    20 * time.Second,
		ScheduleToCloseTimeout: time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:        2 * time.Second,
			BackoffCoefficient:     2,
			MaximumAttempts:        3,
			NonRetryableErrorTypes: []string{activityio.TerminalErrType},
		},
	}
}

// The activities of an update card (kernel.SourceBump).
const (
	ActivityBumpMove = "BumpMove"
	ActivityBumpRed  = "BumpRed"
	ActivityBumpDrop = "BumpDrop"
)

// OverPauses runs activity, whose pod the pause of a part's move may hold back:
// then it starts again once the pause ended, with all its attempts and its whole
// time. A pause may wait for a human for days.
func OverPauses(ctx workflow.Context, out any, activity string, args ...any) error {
	for {
		err := workflow.ExecuteActivity(ctx, activity, args...).Get(ctx, out)
		if app := (*temporal.ApplicationError)(nil); !errors.As(err, &app) || app.Type() != activityio.PauseHeldErrType {
			return err
		}
		if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, awaitRoomOptions()), stepnames.ActivityAwaitPause).Get(ctx, nil); err != nil {
			return err
		}
	}
}

// bumpMoveBound is how long the move of an update card may take: the bound
// of its pods, 93 minutes, and the wait for them.
const bumpMoveBound = 2 * time.Hour

// BumpMoved is what BumpMove did: the commit that holds the move on the
// card's branch, or why there is nothing to move.
type BumpMoved struct {
	Commit, Current string
}

// bumpMove makes the move of an update card at its start (ActivityBumpMove)
// and is the commit to verify, or the card's end: done when main holds the
// version, failed when the move cannot be made.
func (t *taskRun) bumpMove() (commit, final, why string) {
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivitySetState, t.taskID, "running").Get(t.ctx, nil); err != nil {
		return "", "failed", "set running: " + activityio.ErrMessage(err)
	}
	var moved BumpMoved
	if err := OverPauses(workflow.WithActivityOptions(t.ctx, waitOptions(bumpMoveBound, 2*time.Minute)), &moved, ActivityBumpMove, t.taskID); err != nil {
		return "", "failed", "the update could not make the move: " + FailureWords(err)
	}
	if final, why, ok := t.decided(); ok {
		return "", final, why
	}
	if moved.Current != "" {
		return "", "done", moved.Current
	}
	return moved.Commit, "", ""
}

// bumpRed takes failed, the checks of an update card's move still red after
// their one re-run. When each fails on main too, no move is their cause: the
// card ends failed, and the next run tries the move again. Else it records
// them (ActivityBumpRed), and the card goes on as any other: the findings
// go to a session.
func (t *taskRun) bumpRed(failed []activityio.FailedCheck) (v verdict, stop bool) {
	if len(failed) > 0 && !slices.ContainsFunc(failed, func(c activityio.FailedCheck) bool { return !c.OnMain }) {
		return verdict{final: "failed", reason: fmt.Sprintf("the checks %s fail on main too, so the move is not their cause. The update's next run tries the move again", CheckNames(failed))}, true
	}
	if err := workflow.ExecuteActivity(t.short, ActivityBumpRed, t.taskID, failed).Get(t.ctx, nil); err != nil {
		return verdict{final: "failed", reason: "record the red checks: " + activityio.ErrMessage(err)}, true
	}
	return verdict{}, false
}

// CheckNames are the names of checks, quoted and joined, each that fails
// on main too marked so.
func CheckNames(checks []activityio.FailedCheck) string {
	if len(checks) == 0 {
		return "of the head"
	}
	names := make([]string, len(checks))
	for i, c := range checks {
		names[i] = fmt.Sprintf("%q", c.Name)
		if c.OnMain {
			names[i] += " (it fails on main too)"
		}
	}
	return strings.Join(names, ", ")
}
