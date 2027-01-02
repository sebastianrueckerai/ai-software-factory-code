// Package taskflow is the state machine of a card: TaskWorkflow takes a
// card from issue to merge under Temporal, and taskRun holds the state of
// one run. Its files follow the card's path. It imports no part and not
// the run engine (internal/factoryd), and the engine does not import it:
// it calls the engine's activities by their names.
package taskflow

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/money"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// TaskWorkflow is a task's whole lifecycle (architecture 5.1, 6.5, 6.6):
// attempts, pull request, checks, review signals, final state.
type TaskWorkflow struct {
	// Config is read once, at the start, into the history.
	Config func() activityio.WorkflowConfig
}

func (w TaskWorkflow) Run(ctx workflow.Context, taskID string) (string, error) {
	var cfg activityio.WorkflowConfig
	if err := workflow.SideEffect(ctx, func(workflow.Context) any { return w.Config() }).Get(&cfg); err != nil {
		return "", err
	}
	// short activities (Reconcile, SetState, OpenPullRequest, Escalate,
	// ...) talk to Postgres, Forgejo or the cluster; an outage of any of
	// them is retried with capped backoff for up to a day, like finish
	short := workflow.WithActivityOptions(ctx, FinishOptions())
	run := taskRun{ctx: ctx, short: short, cfg: cfg, taskID: taskID}
	run.lastRoundFindings = workflow.GetVersion(ctx, "last-round-findings", workflow.DefaultVersion, versionLastRoundFindings)
	run.checkinClock = workflow.GetVersion(ctx, "checkin-clock", workflow.DefaultVersion, versionCheckinClock)
	run.sessionKill = workflow.GetVersion(ctx, "session-kill", workflow.DefaultVersion, versionSessionKill)
	// its value is unused; both bounds at the version, so a history from
	// before the cases change is refused with the version error
	workflow.GetVersion(ctx, "cases", versionCases, versionCases)
	run.auditDraw = workflow.GetVersion(ctx, "audit-draw", workflow.DefaultVersion, versionAuditDraw)
	run.agentDraw = workflow.GetVersion(ctx, "agent-draw", workflow.DefaultVersion, versionAgentDraw)
	run.caseQueue = workflow.GetVersion(ctx, "case-queue", workflow.DefaultVersion, versionCaseQueue)
	run.queueWaits = workflow.GetVersion(ctx, "queue-waits", workflow.DefaultVersion, versionQueueWaits)
	run.checksWait = workflow.GetVersion(ctx, "checks-wait", workflow.DefaultVersion, versionChecksWait)
	workflow.GetVersion(ctx, "upstream-copy", versionUpstreamPass, versionUpstreamPass)
	workflow.GetVersion(ctx, "checkin-judgment", versionCheckinJudgment, versionCheckinJudgment)
	run.surge = workflow.GetVersion(ctx, "surge-resume", workflow.DefaultVersion, versionSurgeResume)
	run.wipStart = workflow.GetVersion(ctx, "wip-start", workflow.DefaultVersion, versionWipStart)
	run.autoMovedHead = workflow.GetVersion(ctx, "auto-moved-head", workflow.DefaultVersion, versionAutoMovedHead)
	run.checkinDecision = workflow.GetVersion(ctx, "checkin-decision", workflow.DefaultVersion, versionCheckinDecision)
	run.providerFreeze = workflow.GetVersion(ctx, "provider-freeze", workflow.DefaultVersion, versionProviderFreeze)
	run.noTypedSuccessor = workflow.GetVersion(ctx, "no-typed-successor", workflow.DefaultVersion, versionNoTypedSuccessor)
	run.retryPressDrop = workflow.GetVersion(ctx, "retry-press-drop", workflow.DefaultVersion, versionRetryPressDrop)
	run.humanWaitQueue = workflow.GetVersion(ctx, "human-wait-queue", workflow.DefaultVersion, versionHumanWaitQueue)
	run.roomWindow = workflow.GetVersion(ctx, "room-window", workflow.DefaultVersion, versionRoomWindow)
	run.holdStop = workflow.GetVersion(ctx, "hold-stop", workflow.DefaultVersion, versionHoldStop)
	run.sessionClose = workflow.GetVersion(ctx, "session-close", workflow.DefaultVersion, versionSessionClose)
	run.runningClock = workflow.GetVersion(ctx, "running-clock", workflow.DefaultVersion, versionRunningClock)
	run.roomStep = workflow.GetVersion(ctx, "room-step", workflow.DefaultVersion, versionRoomStep)
	run.gateRoom = workflow.GetVersion(ctx, "gate-room", workflow.DefaultVersion, versionGateRoom)
	run.factoryPRUnbound = workflow.GetVersion(ctx, "factory-pr-unbound", workflow.DefaultVersion, versionFactoryPRUnbound)
	run.checksFollow = workflow.GetVersion(ctx, "checks-follow", workflow.DefaultVersion, versionChecksFollow)
	run.trackOnce = workflow.GetVersion(ctx, "track-once", workflow.DefaultVersion, versionTrackOnce)
	run.planSessionTime = workflow.GetVersion(ctx, "plan-session-time", workflow.DefaultVersion, versionPlanSessionTime)
	// their values are unused; both bounds at the drained version, so only a
	// history that carries the marker runs on
	workflow.GetVersion(ctx, "typed-ask", versionTypedAsk, versionTypedAsk)
	workflow.GetVersion(ctx, "blind-proofs", 1, 1)
	final, err := run.program()
	run.endTrips()
	drainSignals(ctx)
	return final, err
}

// drainSignals drops the signals still pending when the run has decided
// (the bot merge's own pr_merged, the issue's close): they change nothing
// now. ReceiveAsync adds no command, so replay is unaffected.
func drainSignals(ctx workflow.Context) {
	for _, name := range []string{stepnames.SignalPRMerged, stepnames.SignalPRClosed, stepnames.SignalChangesRequested, stepnames.SignalIssueClosed, stepnames.SignalHumanComment, stepnames.SignalApproved, gateresults.SignalGateBound, stepnames.SignalPosterComment, stepnames.SignalRollFolded, plans.SignalDepEnded, stepnames.SignalQueueTurn,
		stepnames.SignalSlotFree, plans.SignalPlanAnswered, stepnames.SignalAnswerWhole, stepnames.SignalImageReady, stepnames.SignalToPlan, stepnames.SignalCompanionLanded, stepnames.SignalPolicyLoaded, stepnames.SignalCaseResolved, stepnames.SignalCaseFaced,
		stepnames.SignalHeld, stepnames.SignalProviderRetry, stepnames.SignalStaleNudge, stepnames.SignalAskAgain} {
		for workflow.GetSignalChannel(ctx, name).ReceiveAsync(nil) {
		}
	}
}

// verdict is how one pushed commit ended: a final state, or the findings
// (and ladder rung) the next attempt starts with.
type verdict struct {
	final, reason string
	findings      []string
	stronger      bool
	// escalate is the gate supervisor's reason for a human as the stop that
	// asks it, with the typed facts of its question (Asked); cancel is the
	// supervisor's cancel of the activity (final failed)
	escalate  cases.Stop
	cancelled bool
	// requested: the findings are a writer's change request, or the
	// hold-out settlement's of a run from before; by is that writer, ""
	// for the settlement's
	requested bool
	by        string
	// moved: the head the gates judged was moved past them; its findings
	// (the moved head's checks) are the checks stage's
	moved bool
	// restage: the merge found the queue head's checks red, and its
	// turn takes it again
	restage bool
	// rerun: a human asked to run a factory pull request's red checks
	// again
	rerun bool
	// reask: a refused switch to the plan track voided the approval
	// request, which is asked again
	reask bool
	// recheck: a companion reached its pin while the approval waited, so
	// the gates read again from the first stage before any merge
	recheck bool
	// head: the head verify's stages ended on, its commit or one a stage
	// adopted past it (taskRun.head)
	head string
	// conflict: the findings are Forgejo's refusal to merge main into the
	// pull request
	conflict bool
	// synced: the turn an approval took merged in main's commits, which
	// change a file of the pull request; head is the head the sync made
	// (versionQueueWaits)
	synced bool
	// wip: the head is an interim push's, which no gate judged; findings
	// is the fact the next session works from, which no check-in judges
	// (versionWipStart)
	wip bool
	// retake: a human answered the merge's stop, whose wait left the
	// merge queue: the merge takes the turn again before it runs again
	// (versionHumanWaitQueue)
	retake bool
}

// programEnd is how a run's program ended.
type programEnd struct {
	final string
	err   error
}

// queuedCase is a case_resolved this run took for a case it did not wait
// on (versionCaseQueue): its signal, and when the answer came.
type queuedCase struct {
	signal activityio.CaseSignal
	at     time.Time
}

// besideRun is a gate scheduled beside the checks wait, by its stage: the
// model review or the audit.
// head is the commit it reads, the one the checks stage was waiting on
// when it scheduled the call at since. asked is the escalation its gate
// supervisor asked a human while the checks wait ran, comment its issue
// comment, answered whether another wait read an answer to it;
// "" for none. resolution is rung 0's when it took
// the question (versionCases).
type besideRun struct {
	stage      string
	head       string
	since      time.Time
	asked      cases.Stop
	comment    int64
	caseID     int64 // the case the ask opened: comment is 0 until its face comes
	answered   bool
	resolution *cases.Resolution
	*gateRun
}

// Workflow versions. A running workflow can wait days for its reviewer, so
// every change to the command sequence TaskWorkflow issues must be gated
// with workflow.GetVersion: add a version constant, branch on it, and keep
// the old branch until no workflow started before the change is still
// running (temporal workflow list --query 'ExecutionStatus="Running"').
const (
	// versionCases (change id "cases"): every stop opens its case through
	// OpenTrip, whose rung 0 may resolve it in place, and the wait takes the
	// case's resolution from case_resolved, a plain comment being a
	// continue. The run acts on it after the wait: a successor closes the
	// card into one, a handover sets the model, and a re-verification takes
	// the head through the gates with no session. A draw is the row's, so
	// an answer buys no session or agent time of its own, at a cap or after
	// a session, in the card loop and the plan loop alike, and the loop
	// reads the caps again. A wait that ends on its
	// own withdraws its case, and a dependency that failed with no
	// replacement is a trip. Its minimum is this version: a history from
	// before is refused with the version error.
	versionCases workflow.Version = 1
	// versionQueueWaits (change id "queue-waits"): a card in a project's
	// merge queue leaves it when its approval waits for a human, and an
	// approval takes a turn again before the merge: main merged in, the
	// merge on the approval when main's new commits share no file with the
	// pull request, else the checks on the new head and a new request. A
	// run from before holds its entry through the approval wait and the
	// merge.
	versionQueueWaits workflow.Version = 1
	// versionHumanWaitQueue (change id "human-wait-queue"): every wait for
	// a human leaves the merge queue, a gate's stop as the approval's, and
	// every merge happens at a turn the card holds: a merge after such a
	// wait takes the turn again first (holdTurn), and a gate that asked
	// during the turn's checks takes a new turn before the approval. A run
	// from before holds its turn through a gate's wait, and its approval
	// takes a turn at each approval.
	versionHumanWaitQueue workflow.Version = 1
	// versionChecksWait (change id "checks-wait"): the checks wait's own
	// activity timeout follows its bound, the waits row waits.checks, so
	// the wait outlives it by the supervisor's whole budget. A run from
	// before keeps its recorded 45m + 1m options.
	versionChecksWait workflow.Version = 1
	// versionSurgeResume (change id "surge-resume"): a card back from a
	// wait starts its session through the work bound, AdmitResume: while
	// the bound has room, else it waits queued. A run from before resumes at the bound at once.
	versionSurgeResume workflow.Version = 1
	// versionReverifySlot (change id "reverify-slot"): an answer that
	// takes the head through the gates again with no session passes the
	// work bound first, as a session start does (awaitSlot). A run from
	// before enters review at once.
	versionReverifySlot workflow.Version = 1
	// versionCarriedAtTurn (change id "carried-at-turn"): a plan card's
	// merge turn, where merges are one at a time, runs the criteria gate
	// again when a test the card carries came due since its approval's
	// gate ran (carriedAtTurn). A run from before merges as it was.
	versionCarriedAtTurn workflow.Version = 1
	// versionCheckinClock (change id "checkin-clock"): the time a session's
	// check-in took is no agent time of the card, and a session that opens
	// with a check-in gets the longest check-in a policy allows on top of
	// its own time (SessionInput.CheckinExtra). Read where a session's time
	// is counted and its activity is scheduled. A run from before counts
	// the check-in's time and gives the session no more.
	versionCheckinClock workflow.Version = 1
	// versionSessionKill (change id "session-kill"): a session's death
	// record rides the card's next stops, as a fact of their cases. Read
	// where a session's result is taken. A run from before carries none.
	versionSessionKill workflow.Version = 1
	// versionAuditDraw (change id "audit-draw"): the audit's gap verdict
	// at a cap — the hold-out settlement's findings, which name no writer —
	// buys its session as the factory's own draw, rung 0 against the pool,
	// refused once the pool is empty, when the card asks a human instead.
	// Read where such a verdict buys a session or time. A run from before
	// buys it ungated.
	versionAuditDraw workflow.Version = 1
	// versionAgentDraw (change id "agent-draw"): a change request at a cap
	// that no person wrote, the project agent's REQUEST_CHANGES review as
	// factory-chat, buys its session as rung 2's draw against the pool,
	// refused once the pool is empty, when the grant goes back and the card
	// asks a human, as the audit's draw does. A person's change request
	// keeps the rung 3 draw. Read where such a request buys a session or
	// time. A run from before draws every writer's request at rung 3,
	// unbounded.
	versionAgentDraw workflow.Version = 1
	// versionCaseQueue (change id "case-queue"): a case_resolved of a
	// case the run does not wait on, as a beside question the review
	// asked beside the checks, answered while the run waits on another
	// case (a session cap, a gate's stop), is kept per case and taken
	// when a wait comes to that case — the repeat guard holds the case
	// for its stop — applied as one taken live, its answer counted once.
	// A run from before drops it, and the comment's words alone answer
	// the question.
	versionCaseQueue workflow.Version = 1
	// versionUpstreamPass (change id "upstream-copy"): drained, the upstream
	// pass (CopyUpstreamHeads) copies the head of every open pull request,
	// so the run makes no copy call.
	versionUpstreamPass workflow.Version = 2
	// versionCheckinJudgment (change id "checkin-judgment"): the check-in
	// moments of a session pay from the project's chat task, the judgment
	// budget, and no card stops for its own check-in share. Its minimum is
	// the version: only a history that carries the marker runs on.
	versionCheckinJudgment workflow.Version = 1
	// versionSizedLeast (change id "sized-least"): the agent time a session
	// needs to start is cases.MinSession, or the card's whole agent time when
	// shorter, as the card's size sets it, so a small card whose class gives
	// under 10 minutes starts its first session. Read where it differs from
	// the class's unsized time. A run from before reads that, and such a
	// card asks the agent-time cap before its first session.
	versionSizedLeast workflow.Version = 1
	// versionCardHold (change id "card-hold"): a card in its dependency wait
	// that a human holds (DepState.Hold) stays in the wait with no
	// dependency open, until the hold ends. Read where the wait would end. A
	// run from before starts the card once no dependency is open.
	versionCardHold workflow.Version = 1
	// versionSessionTime (change id "session-time"): a session's own agent
	// time (SessionInput.AgentTime) is the card's whole agent time, sized
	// and with what was added to it, so a session ends at the card's cap
	// and its wall_clock stop is that cap. Read where it differs from the
	// class's unsized time. A run from before gives a session the class's
	// time, at which a large or an extended card's session stops with time
	// of the card left.
	versionSessionTime workflow.Version = 1
	// versionTripModel (change id "trip-model"): a trip of a run that reads
	// a session's opening floor (the lifecycle's, a report's) carries the
	// model its next session opens on, so the stop's facts weigh the floor
	// of that model, a retry_stronger's the stronger rung's. Read where a
	// trip opens. A run from before carries none, and the facts weigh the
	// card's last session's model.
	versionTripModel workflow.Version = 1
	// versionLastRoundFindings (change id "last-round-findings"): at the
	// last round a stage's findings meant for the agent go back to the loop,
	// whose session cap trips a case the rungs judge, as at any earlier
	// round; a red head at the last round no longer opens an approval. Read
	// where findings meet the last round. A run from before puts them on the
	// approval card as capped.
	versionLastRoundFindings workflow.Version = 1
	// versionCaseFaced (change id "case-faced"): the run learns the comment
	// of a face from the case_faced signal and counts the human's replies
	// after it as it does after a trip's own comment. Read where the
	// signal is taken with a comment (takeFaced), never at the start of a
	// wait, so a run that waited on a case before the change takes it as
	// well. No history from before holds such a signal.
	versionCaseFaced workflow.Version = 1
	// versionEnsureIssueClose (change id "ensure-issue-close"): a close that
	// is pending when the run's issue step refuses its card, a row that
	// never got an issue, ends the card as the close decides it, not
	// failed. Read where that step fails. A run from before ends it failed.
	versionEnsureIssueClose workflow.Version = 1
	// versionRollNothing (change id "roll-nothing"): a RollCommit that
	// answers nothing to roll, its cut's build main's pins in every image,
	// ends the roll done with that reason and no rollout wait, nothing
	// having merged. Read where RollCommit fails. A run from before ends it
	// failed.
	versionRollNothing workflow.Version = 1
	// versionRollRevert (change id "roll-revert"): a rollout the wall-clock
	// cap passes unconfirmed, and one a watch time finds failing, is
	// reverted by a pull request, and the roll ends failed naming it. Read
	// where the rollout wait answers. A run from before ends it failed
	// without a revert and watches nothing.
	versionRollRevert workflow.Version = 1
	// versionChecksFollow (change id "checks-follow"): the checks stage's
	// wait answers a head no check reported on within checksNoRunAfter
	// (ChecksNoRun), which the stage fires once more with an empty commit,
	// and a pull request whose head moved (ChecksMoved), which the stage
	// takes as a moved head (movedPast). Read where the stage calls
	// WaitChecks. A run from before waits on its head to the bound.
	versionChecksFollow workflow.Version = 1
	// versionTrackOnce (change id "track-once"): the filer decides a
	// card's track, the track step (DecideTrack) decides it for a card
	// filed with none, and the card size is gone with its agent time, its
	// push rule and its merge gate check. A run from before replays its
	// sizing (ActivitySizeCard) and its size's agent time, and its session
	// or gate refused over the line bound as it was.
	versionTrackOnce workflow.Version = 1
	// versionPlanSessionTime (change id "plan-session-time"): each session
	// of a planning run gets the plan track's session time, and the card's
	// remaining agent time cuts none of them; the run's window holds
	// policy.PlanRunSessions of them. A run from before shares the card's
	// remaining agent time among its sessions.
	versionPlanSessionTime workflow.Version = 1
	// versionFoldBeforeMerge (change id "fold-before-merge"): a roll reads
	// the images folded into it before each merge, on the merge rule auto
	// as at a human's approval, and cuts again instead of merging the head
	// its gates judged. Read in mergeAtTurn. A run from before merges that
	// head and leaves the fold to the next roll.
	versionFoldBeforeMerge workflow.Version = 1
	// versionPausedTurn (change id "paused-turn"): a merge that a pause held
	// takes its turn again, which merges main in, since main may have moved
	// under the pause. Read in mergeAtTurn. A run from before merges its old
	// head.
	versionPausedTurn workflow.Version = 1
	// versionCheapTurnGreen (change id "cheap-turn-green"): the merge
	// queue's cheap turn reuses the old head's checks only when they passed;
	// red checks that went to the card run again on the synced head. Read in
	// queueTurn. A run from before reads the old head's red as the synced
	// head's.
	versionCheapTurnGreen workflow.Version = 1
	// versionApprovalReverify (change id "approval-reverify"): the approval
	// wait takes the answer "Check the work again" (ActReverify) and runs
	// the gates again from the first stage on its head. Read in
	// awaitApproval. A run from before leaves the answer unread.
	versionApprovalReverify workflow.Version = 1
	// versionSessionClose (change id "session-close"): a session asks its
	// check-in to offer close (SessionInput.Close), and a session the
	// check-in closes ends the card closed (OutcomeClosed). A run from
	// before offers no close.
	versionSessionClose workflow.Version = 1
	// versionCaseHeld (change id "case-held"): a wait on a case whose face
	// it does not know keeps each reply newer than every question, after it
	// read the face from the store (CaseState), so a lost or late case_faced
	// costs nothing once a human replies; the kept replies are taken once
	// the face is known, and filed or recorded when the wait ends. A wait
	// that ends with no answer of its case ends the case (a change request,
	// the run's end, the switch to the planner), and so does a gate beside
	// the checks whose ask rung 1 holds when the head goes back or the run
	// ends: no rung faces a stop the run left. A resolution that carries no
	// comment keys its answer by its case, so the next one's is no copy of
	// it. Read where each first runs (caseHeld): a run from before reads it
	// first where a wait on a case ended, and keeps its case after its
	// waits.
	versionCaseHeld workflow.Version = 1
	// versionPlanCaseHeld (change id "plan-case-held"): the plan loop's wait
	// that ends with no answer of its case (a writer's comment, the plan's
	// questions answered, the cap's own end, the run's end) ends the case,
	// as awaitAnswer's does: no rung faces a stop the loop left. Read where
	// such a wait ended (leavePlanWait). A run from before keeps the case.
	versionPlanCaseHeld workflow.Version = 1
	// versionCheckinMark (change id "checkin-mark"): a check-in stop's mark
	// rides its trip into its case's facts, and a new run starts from the
	// mark of the card's newest check-in stop case, so a stop repeated after
	// a restart is asked as the run that stopped first would ask it. Read
	// where a stop's mark is kept and where a restored one is taken. A run
	// from before keeps the mark in its memory alone.
	versionCheckinMark workflow.Version = 1
	// versionWipStart (change id "wip-start"): a session that pushed and
	// ended without a verdict (no_push, redirect, retry_stronger,
	// provider_refused, day_cap) hands its head to the next
	// session as its start, and a healed card with no pull request starts
	// its first session from the branch's head. A run from before starts
	// each from the base.
	versionWipStart workflow.Version = 1
	// versionClosingIntent (change id "closing-intent", read only by a
	// report card restarted at closing): the card finishes with the end
	// stored with its move to closing. A run from before runs the report,
	// whose move to running the closing card refuses.
	versionClosingIntent workflow.Version = 1
	// versionReportEscalate (change id "report-escalate", read at a report
	// run's gate escalation): the gate supervisor's stop asks the human,
	// whose answer runs the report again. A run from before fails the card
	// with the escalation.
	versionReportEscalate workflow.Version = 1
	// versionReportOpenStop (change id "report-open-stop", read only by a
	// report card restarted while its stop's case is open): the run waits
	// on that case and runs the report once it resolves, or at a cap's own
	// end. A run from before runs the report at once.
	versionReportOpenStop workflow.Version = 1
	// versionProverUnproved (change id "prover-unproved", read at a report
	// run that ended Unproved): a prover whose run ended with no filing
	// standing while its plan owes proofs asks on a case, its own escalate's
	// when it asked, whose answer runs it again and whose close ends it. A
	// run from before finishes done.
	versionProverUnproved workflow.Version = 1
	// versionProverAfterSession (change id "prover-after-session", read at a
	// report run that left a prover's filing waiting for its run at main):
	// the filing runs at main once the session has ended (RunFiledProofs),
	// and a run that leaves a proof owed runs the prover's next session. A
	// run from before finishes done.
	versionProverAfterSession workflow.Version = 1
	// versionReportPodsInARow (change id "report-pods-in-a-row", read when
	// a report session started after one whose pod never did): a session
	// that started ends the row of sessions whose pod never started. A run
	// from before counts every such session of the run.
	versionReportPodsInARow workflow.Version = 1
	// versionAutoMovedHead (change id "auto-moved-head"): a head that moved
	// past its gates, whoever moved it (the merge gate's update, the merge
	// queue's sync, a push), merges after its checks alone only when its
	// change set equals the one stored when the gates passed (ChangeSet,
	// movedPast); any other goes through every gate again, on every merge
	// rule and every path that merges. The gates pass only when every stage
	// passed on one head: a head the checks' re-run finds before then with
	// another change set, and one the review or the audit finds the pull
	// request on, starts every stage again from the first, and so does a
	// head the policy gate finds. Every restart counts toward
	// maxHeadHolds over the run (hold); past it the card waits for a human
	// instead of failing. Before, the merge rule auto asked a human to
	// approve the old head, the approval rule asked again with the old
	// head's verdicts, the queue's sync took any head as main's merge, the
	// checks' re-run kept any head it found for the stages left, and the
	// policy gate's hold ran only the checks and the policy gate on it.
	versionAutoMovedHead workflow.Version = 1
	// versionCheckinDecision (change id "checkin-decision"): the check-in's
	// moments answer with the rungs' action names — a message folded into
	// a continue that carries its guidance, the human ask became hand_up
	// and the dropped-all reverify — so the run reads a moment's decision
	// at one place (momentDecision). A run from before the change carries
	// the old names, whose handover — the one decision the run acts on —
	// kept its value, so its steps record the same.
	versionCheckinDecision workflow.Version = 1
	// versionProviderFreeze (change id "provider-freeze"): a session the
	// provider refused with a named reset holds a provider-limit wait to
	// the reset instead of walking the retry ladder — no ladder climb, no
	// attempt, no session-cap burn, and no count toward the six-refusal
	// escalation. A run from before the change replays the ladder as it
	// was, and a refusal with no reset keeps it.
	versionProviderFreeze workflow.Version = 1
	// versionNoTypedSuccessor (change id "no-typed-successor"): a typed
	// answer that names the successor exit continues the card; the
	// successor is an answer of the case's face. A run from before closes
	// the card into its successor on that answer, as it did.
	versionNoTypedSuccessor workflow.Version = 1
	// versionRetryPressDrop (change id "retry-press-drop"): a session's
	// start drops the retry switch's presses signalled before it, whose
	// probe that session is, so none is left to end a later provider-limit
	// wait at once. A run from before keeps them for its next wait.
	versionRetryPressDrop workflow.Version = 1
	// versionSuccessorReplansItsPlan (change id
	// "successor-replans-its-plan", read at the cut of a plan card's
	// successor): the successor goes back to its plan through ReplanChild,
	// as the plan card it carries on would, and ends closed. A run from
	// before turns the successor plan-track.
	versionSuccessorReplansItsPlan workflow.Version = 1
	// versionSuccessorIsItsKeysCard (change id
	// "successor-is-its-keys-card", read by a plan card's successor at its
	// merge press and at a session that pushed nothing): the successor is
	// its key's card, so its press runs the criteria gate again as the
	// card's does, and a session of it that pushed nothing runs its proofs
	// at main. A run from before merges on the press and goes on to its
	// next session.
	versionSuccessorIsItsKeysCard workflow.Version = 1
	// versionPlanAnswerGrant (change id "plan-answer-grant", read after a
	// plan loop's wait on a revision's answers that a person ended, at the
	// session cap or out of agent time): the person's answer buys the
	// planner session it asks for as their grant (recordGrant), one more
	// session at the session cap, else the agent time. A wait an ask opened
	// grants nothing. A run from before asks the cap, the answer waiting for
	// a draw.
	versionPlanAnswerGrant workflow.Version = 1
	// versionAskedAgainCase (change id "asked-again-case", read by
	// askedAgainCase where a wait takes a case_faced (takeFaced) or a
	// case_resolved (awaitAnswer, planResolution) of a case that is not the
	// wait's own but whose Again is): the case that asks the wait's question again, as the heal pass
	// opens one, becomes the wait's case, its face the escalation and its
	// resolution the answer. A run from before takes such a face as another
	// case's and queues or drops such a resolution.
	versionAskedAgainCase workflow.Version = 1
	// versionRoomWindow (change id "room-window"): a session's activity
	// window, the planner's too, holds 5 sessions' worth of headroom past
	// the card's agent time left (SessionInput.RoomExtra), so a raise of
	// the card's agent time lengthens the running session; and the run's
	// own grant gives the starts and the agent time the card lacks for one
	// more session's worth at its own average session (SessionRoom), a
	// grant of time alone up to that average. Read where a session is
	// scheduled and where the run grants. A run from before schedules a
	// session with its time left alone, and grants an attempt at the
	// session cap, else agent time, up to a quarter of the card's.
	versionRoomWindow workflow.Version = 1
	// versionHoldStop (change id "hold-stop"): a session carries HoldStop,
	// so a human's hold stops it (OutcomeHeld), which runs no gate: the
	// run gives the session's room back (refund), its push is the next
	// start, and the loop's top parks the card (awaitSlot). The waits a
	// running card holds its slot in, the provider's backoff and its
	// freeze, end on the hold's SignalHeld, and awaitSlot drops the presses
	// no wait read. A held stop counts toward no ask of sessions with no
	// model answer. A run from before runs each session to its end.
	versionHoldStop workflow.Version = 1
	// versionRunningClock (change id "running-clock"): a session's activity,
	// the planner's too, passes the card's agent time left (Remaining,
	// RunPlan's remaining), which its sessions share by the time each ran
	// from its pod running; its window holds sessionWaitBound past it for
	// the waits for a node, for the pods' start and between retries, which
	// spend none of it (the wait for a node is a step of its own from
	// versionRoomStep); and the card is charged the running time the
	// activity's sessions recorded (sessionCharge), the same after a failed
	// activity. A run from before charges the wall time since the
	// activity's schedule.
	versionRunningClock workflow.Version = 1
	// versionRoomStep (change id "room-step"): the wait for a node's room is
	// a step of its own, ActivityAwaitRoom, before each session activity
	// (runSession), so no clock of the card runs in it: the activity's
	// window and bound start when the room is held, and its agent time at
	// its pod. The activity claims the room the step held and fails with
	// sessionfacts.ErrRoomLost when it is gone. A run from before it waits inside the
	// activity.
	versionRoomStep workflow.Version = 1
	// versionGateRoom (change id "gate-room"): a gate's runner pod takes
	// room at once or not at all, and a gate whose pod found none ends its
	// activity with sessionfacts.ErrRoomLost before its run; the workflow
	// waits for room in ActivityAwaitRoom, in line from the gate's first
	// run, and runs the gate again, so no gate's activity timeout counts a
	// wait for a node (roomGates; proofs at main runs as a gate, racing the
	// terminal signals). A run from before waits inside the gate's activity.
	versionGateRoom workflow.Version = 1
	// versionThinIssue (change id "thin-issue"): a fresh card a person or
	// the chat filed takes the thin-issue check before its track step, a thin
	// issue's author is asked what a reproduction needs before any session
	// (askThin), and the answer is screened before the track step reads it. A
	// run from before sizes the card at once.
	versionThinIssue workflow.Version = 1
	// versionPlanAnswers (change id "planner-screens-answers"): the plan loop screens
	// the author's answers before its first planner run, the run's own or,
	// in a run that holds none, the healed state's, so the planner reads
	// the passed ones in every path. A run from before gives it what the
	// run passed.
	versionPlanAnswers workflow.Version = 1
	// versionPlanRetry (change id "plan-retry-request"): a failed plan
	// retried after its request of its newest revision failed requests that
	// revision again first, as a healed run does, with no planner session.
	// A run from before runs a planner session.
	versionPlanRetry workflow.Version = 1
	// versionFactoryPRUnbound (change id "factory-pr-unbound"): the card of
	// every pull request factoryd opened takes no person's replan in its waits. A run from before
	// takes one.
	versionFactoryPRUnbound workflow.Version = 1
	// versionGateAsked (change id "gate-asked", read at the gate
	// supervisor's escalation): the stop's reason holds the diagnosis, and
	// the recommendation and the answer ride as typed facts (GateAsked). A
	// run from before writes them as lines of the reason, as its history
	// holds them, and its case shows no suggestion.
	versionGateAsked workflow.Version = 1
	// versionTypedAsk (change id "typed-ask"): drained, a run reads its
	// state as the code wrote it: the floor's refusal as Funding, and a
	// started-again run's last ask as the kind and the facts of its case
	// (RunState.Ask).
	versionTypedAsk workflow.Version = 1
	// versionBesideCase (change id "beside-case", read where a case's
	// resolution meets an ask beside the checks that holds the case): the
	// resolution answers every such ask, as the store keeps one live case
	// for the stops of one head. A run from before waits for the case's
	// resolution once more at each further ask.
	versionBesideCase workflow.Version = 1
	// versionRoomWait (change id "room-wait", read where a wait on a stop
	// that only room ends begins: a cap of sessions, time or money): a
	// writer's comment there gives no room, so it ends neither the wait nor
	// its ask; it waits as an answer for the session the room starts. A run
	// from before takes the comment as the wait's end and asks again.
	versionRoomWait workflow.Version = 1
	// versionAskAgain (change id "ask-again", read where the approval wait
	// takes SignalAskAgain): a wait whose request was withdrawn asks again,
	// on the branch's head when it moved past the wait's. A signal an older
	// worker took in is left unread: the replay finds no marker for it.
	versionAskAgain workflow.Version = 1
	// versionRollRevertAsk (change id "roll-revert-ask"): a roll's revert
	// that does not merge asks a human (RollRevertStop) to merge the revert
	// or keep the roll. Read where the revert pass starts. A run from
	// before ends the roll failed naming what a human does.
	versionRollRevertAsk workflow.Version = 1
	// versionCommentsToSession (change id "comments-to-session", read before
	// each session starts): the human comments signalled so far are taken
	// first (takeComments), so a comment written while a session ran
	// reaches the next. A run from before leaves them for the next wait.
	versionCommentsToSession workflow.Version = 1
	// versionFindingDisputes (change id "finding-disputes", read where the
	// review stage's findings go back): a finding the review kept against a
	// refutation code read goes to a human once, on the findings-repeated
	// ask (dispute). A run from before sends it back to the agent.
	versionFindingDisputes workflow.Version = 1
	// versionPartBaseBackup (change id "part-base-backup", read before the
	// pause of a move of the base layer's part): the move waits for a fresh
	// backup, under a pause when it had none. A run from before merges without.
	versionPartBaseBackup workflow.Version = 1
	// versionPolicyFindingsStage (change id "policy-findings-stage", read
	// where the policy gate's cheat findings go back): they are recorded
	// and counted under the stage policy. A run from before keeps them
	// under checks.
	versionPolicyFindingsStage workflow.Version = 1
	// versionDepAnswerWaits (change id "dependency-answer-waits", read where
	// a dependency's ask takes an answer that sets or removes a
	// dependency): the card goes back in its wait on its edges as that
	// answer left them. A run from before starts the card on that answer.
	versionDepAnswerWaits workflow.Version = 1
)

type taskRun struct {
	ctx, short        workflow.Context
	cfg               activityio.WorkflowConfig
	taskID            string
	lastRoundFindings workflow.Version
	syncedHead        string   // the head the merge queue's last sync made
	judged            []string // the heads a verification took up
	gateFindings      bool     // findings wait for the check-in of the next session (plan D); not rebuilt by Reconcile
	deadFrom          string   // the session that ended without a push and without a check-in (plan E); not rebuilt by Reconcile
	lastGates         gateresults.GateResults
	disputesAsked     map[string]bool  // the findings a human was asked about once (dispute), rebuilt by Reconcile
	screened          int              // how many of posterInfo passed the screening, or need none
	providerFreeze    workflow.Version // versionProviderFreeze: the provider-limit hold to a named reset
	noTypedSuccessor  workflow.Version // versionNoTypedSuccessor: a typed successor answer continues
	retryPressDrop    workflow.Version // versionRetryPressDrop: a session's start drops the presses before it
	// checkedHead is the head whose checks hold for the synced head the
	// cheap turn merges; "" when the merged head's own
	// checks ran
	checkedHead  string
	checkinClock workflow.Version  // a session's check-in is no agent time (versionCheckinClock)
	sessionKill  workflow.Version  // a death record rides the next stops as a fact (versionSessionKill)
	death        *kube.DeathRecord // the last session's death record (versionSessionKill)
	floorModel   *string           // the model the next session opens on, whose floor the run reads and a trip carries (versionTripModel)
	// lastCheckinStop is the last check-in stop's mark, what a repeat
	// compares against; zero keeps a run from before
	// the change silent
	lastCheckinStop activityio.CheckinStopMark
	// tripMark is the mark the next trip carries into its case's facts
	// (versionCheckinMark), nil for none
	tripMark          *activityio.CheckinStopMark
	checkinStop       string              // the check-in spend stop the next trip is (CheckinStop*), "" for any other
	askFacts          *casekinds.AskFacts // the typed facts of the next ask, which its case keeps; nil for none
	autoMovedHead     workflow.Version    // a moved head merges on its checks only with the gated change set, else every gate (versionAutoMovedHead)
	gatedChange       string              // the change set of the head the gates passed (versionAutoMovedHead)
	heldHeads         []string            // the heads the gates restarted on since the count of holds started, in order (versionAutoMovedHead)
	pastGates         bool                // this pass's gates passed, so a head a re-run of the checks finds is decided by movedPast
	wipStart          workflow.Version    // a dead session's pushed head, and a healed branch's, is the next start (versionWipStart)
	checkinDecision   workflow.Version    // the moments' answers come on the rungs' action names (versionCheckinDecision)
	holds             int                 // heads adopted this run
	head              string              // the head the running verification's last stage ran on, which verify returns: the head the loop knows between verifications, which a trip carries
	replanBy          string              // the pending replan's person
	replanNote        string              // the pending replan's note
	planRefused       string              // why the last switch to the plan track was refused (switchToPlan)
	screening         bool                // the card's screening has not passed: no wait takes a replan (screen, screeningWait)
	switched          *programEnd         // the run's end once the card switched to the plan track, which finish returns (switchToPlan)
	gateRuns          map[string]int      // the long gates' runs so far, by activity
	agentTimeBase     time.Duration       // the class's agent time, which the size scales (sizeAgentTime)
	pendingPods       int                 // sessions in a row whose pod never started
	filedNotRun       int                 // runs in a row of a prover's filing that ran no test
	unanswered        int                 // steps in a row whose session got no model answer
	platformDeaths    []kube.DeathRecord  // the deaths of the sessions in a row the platform ended
	pr                gateresults.PullRequest
	approvalRequested time.Time            // the current approval request's time
	answers           []string             // the human's answers, newest first
	escalation        int64                // the escalation comment human answers must be newer than
	infoRequest       int64                // the information request comment the author's answers must be newer than
	posterInfo        []string             // the author's answers, oldest first
	answerComments    []int64              // the comment of each of posterInfo
	standing          string               // the issue author's, for a stage's when
	lastRound         bool                 // the session that pushed the commit in the stages is the task's last
	round             int                  // the stages' pass, from 1
	returns           map[string]int       // how often each stage sent findings to the agent
	history           []string             // every finding sent to the agent, tagged with its stage and round
	reviews           []gateresults.Review // the model reviews so far, oldest first
	source            string               // the task row's arrival
	planCard          bool                 // the task is its key's card in its parent plan (RunState.PlanCard)
	rolling           bool                 // a roll task's run: a fold wakes the approval wait
	orphanPR          bool                 // the card of a pull request factoryd opened outside a card's workflow: verify opens none
	// asksRevert: a human is asked about the revert of a change that merged. The
	// heal pass sends the merge, and a close of the issue, again on every pass
	// while the card waits: neither answers, but for a close newer than closeTaken
	asksRevert bool
	closeTaken time.Time
	ownMove    bool   // the pull request holds an update's move alone (gateresults.PolicyGate.OwnMove) and merges without a human
	bump       bool   // an update card whose pull request holds the update's move alone (RunState.Bump), until its first session
	moveFailed bool   // the failure the run ends on is the change's own, not an error of a step: a gate refused it, or a human closed its pull request
	bumpRerun  string // the head the update card's last re-run of its red checks made
	redHead    string // the last head whose checks failed
	rerunHead  string // the head the last RerunChecks made
	// beside are the gates scheduled beside the checks wait, in their
	// stages' order
	beside []*besideRun
	// drops are the DropTrip calls endTrips joins
	drops []workflow.Future
	// answerKeys name each answer this run took, the head of answers,
	// those Reconcile rebuilt following them (insertAnswer); anchors are
	// the escalations and information requests this run asked (activityio.AnswerOf)
	answerKeys []activityio.AnswerKey
	anchors    []activityio.Anchor
	// planTaken are the answer comments the plan loop took (versionCases):
	// the other copy of one, the webhook's or its case's, is no second
	// answer
	planTaken []int64
	// cases: every stop is a case, and the wait takes its resolution
	// (versionCases). caseID is the case the run waits on, 0 for none.
	// resolution is the one the last wait took, which the waits' callers
	// take (takeResolution). stopFindings are the check-in stop's work
	// state, which a successor chosen at its wait carries. reverify and
	// rerun make the loop take the head through the gates with no session,
	// its checks run again first. nextModel is the model a handover at a
	// gate's wait chose for the next session, "" for none
	auditDraw       workflow.Version
	agentDraw       workflow.Version
	caseQueue       workflow.Version
	caseID          int64
	resolution      *cases.Resolution
	stopFindings    string
	reverify, rerun bool
	nextModel       string
	// resolvedQueue holds the resolutions case_resolved carried for cases
	// this run does not wait on, by their case's id, taken when a wait
	// comes to the case (versionCaseQueue)
	resolvedQueue map[int64]queuedCase
	// inCaseWait: awaitAnswer waits on caseID; kept are the replies it
	// read while it knew no face comment (versionCaseHeld)
	inCaseWait bool
	kept       []activityio.TaskSignal
	// roomWait: awaitAnswer waits on a stop only room ends, where a
	// writer's comment is an answer for the next session and ends nothing
	// (versionRoomWait)
	roomWait bool
	// changesBy is the writer of the newest drain's change requests, whose
	// session a change request at the cap draws (versionCases): the newest
	// person among them, else the newest writer (drainChanges)
	changesBy string
	// checksWait: the checks wait's own timeout follows its bound
	// (versionChecksWait)
	checksWait workflow.Version
	// checksFollow: the checks stage follows a head with no run or a moved
	// head (versionChecksFollow)
	checksFollow workflow.Version
	// trackOnce: the track decided once, no card size (versionTrackOnce)
	trackOnce workflow.Version
	// planSessionTime: each planning session its own time
	// (versionPlanSessionTime)
	planSessionTime workflow.Version
	// refiredHead is the head the last re-fire of a head with no run made
	// (versionChecksFollow): a second head with no run ends the card
	refiredHead string
	// surge: a resumed card's session passes the work bound
	// (versionSurgeResume)
	surge workflow.Version
	// waitEnded is when the wait of a human ended, the time a resumed card
	// queues by for a slot (versionSurgeResume)
	waitEnded time.Time
	// queueWaits: the approval wait is out of the merge queue
	// (versionQueueWaits)
	queueWaits workflow.Version
	// humanWaitQueue: every wait for a human leaves the merge queue
	// (versionHumanWaitQueue). inTurn: the card holds its project's turn;
	// turnLost: it left the queue for a human, and its merge takes the
	// turn again first (holdTurn)
	humanWaitQueue   workflow.Version
	inTurn, turnLost bool
	// asked is the newest merge ask's input, askedCard the card's lines it
	// held before AutoMerge's, which regate's ask again carries
	asked     gateresults.ApprovalInput
	askedCard []string
	// carried are the criteria whose tests the card's last criteria gate
	// ran as their carrier (CriteriaResult.Carried)
	carried []string
	// roomWindow: a session's window holds raise headroom, and a grant is
	// a session's worth at the card's average (versionRoomWindow)
	roomWindow workflow.Version
	// holdStop: a human's hold stops the session and ends the waits a
	// running card holds its slot in (versionHoldStop)
	holdStop workflow.Version
	// sessionClose: the check-in may close a card that needs no change
	// (versionSessionClose)
	sessionClose workflow.Version
	// runningClock: a session's agent time runs from its pod running, and
	// the card is charged what its sessions ran (versionRunningClock)
	runningClock workflow.Version
	// roomStep: the wait for room is its own step (versionRoomStep)
	roomStep workflow.Version
	// gateRoom: a gate waits for its runner pod's room in a step of its own
	// (versionGateRoom)
	gateRoom workflow.Version
	// factoryPRUnbound: no factory pull request's card takes a replan
	// (versionFactoryPRUnbound)
	factoryPRUnbound workflow.Version
}

// program runs the task's program, chosen by its class's session mode: code
// the lifecycle, report the lifecycle's write-up (report), plan the plan
// loop.
func (t *taskRun) program() (string, error) {
	var tc activityio.TaskConfig
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityTaskConfig, t.taskID, t.cfg.PolicyVersion).Get(t.ctx, &tc); err != nil {
		return t.finish("failed", "task config: "+activityio.ErrMessage(err))
	}
	t.cfg.Task, t.cfg.Stages = tc, tc.Stages
	if tc.AgentTime != 0 {
		t.cfg.WallClockCap = tc.AgentTime
	}
	if tc.Sessions != 0 {
		t.cfg.MaxSessions = tc.Sessions
	}
	switch tc.Session {
	case policy.SessionCode, policy.SessionReport:
		return t.lifecycle()
	case policy.SessionPlan:
		return t.planLoop()
	}
	return t.finish("failed", fmt.Sprintf("session %s is not built yet", tc.Session))
}

// isReport tells a report task's run by its session mode.
func (t *taskRun) isReport() bool {
	return t.cfg.Task.Session == policy.SessionReport
}

func (t *taskRun) lifecycle() (string, error) {
	t.agentTimeBase = t.cfg.WallClockCap
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityEnsureIssue, t.taskID).Get(t.ctx, nil); err != nil {
		if workflow.GetVersion(t.ctx, "ensure-issue-close", workflow.DefaultVersion, versionEnsureIssueClose) >= versionEnsureIssueClose {
			if final, reason, ok := t.decided(); ok {
				return t.finish(final, reason)
			}
		}
		return t.finish("failed", "ensure issue: "+activityio.ErrMessage(err))
	}
	model := t.cfg.Models.Start
	if t.cfg.Task.Stronger {
		model = t.cfg.Models.Stronger
	}
	t.floorModel = &model
	// findings come from outside the sessions (a verification, a human, the
	// issue's author); own are the newest unpushed session's own lines,
	// which replace an earlier session's. sources names where each of
	// findings came from — the verification, the changes a human or
	// reviewer asked for — for the check-in's ask.
	var findings, own []string
	var sources []string
	var handoverNote string // a mid-session check-in's note, riding the next ask-less brief (plan E)
	var wipLine string      // the newest interim head's refusal among findings (versionWipStart)
	setFindings := func(fs []string, from string) {
		findings, sources = fs, slices.Repeat([]string{from}, len(fs))
	}
	addFindings := func(fs []string, from string) {
		findings, sources = append(findings, fs...), append(sources, slices.Repeat([]string{from}, len(fs))...)
	}
	// parent is the last session that left a record; parentStop,
	// parentOutcome and parentTrip say how it ended, for its working state
	startRef, parent := "", ""
	var parentStop, parentTrip string
	var parentOutcome activityio.SessionOutcome
	var parentDeadEnd bool
	var u kernel.TaskUsage
	reason := "no session produced a result"
	refusals := 0 // provider_refused sessions in a row
	// least is the agent time a session needs to start:
	// cases.MinSession, or the card's whole agent time when shorter, as a run
	// from before versionTrackOnce's size sets it (versionSizedLeast); a
	// run from before that reads the class's agent time
	unsized := min(cases.MinSession, t.cfg.WallClockCap)
	least := func() time.Duration {
		sized := min(cases.MinSession, t.cfg.WallClockCap)
		if sized != unsized && workflow.GetVersion(t.ctx, "sized-least", workflow.DefaultVersion, versionSizedLeast) >= versionSizedLeast {
			return sized
		}
		return unsized
	}
	// apply takes a verification's findings for the next session. A
	// writer's change request with no session left is the human's answer:
	// it buys the session, answered, and what it bought is the writer's
	// draw against the pool: on rung 3 for a person (recordGrant), on rung
	// 2 for the project agent (recordAgentDraw, versionAgentDraw), refused
	// once the pool is empty
	apply := func(v verdict) (answered bool) {
		if v.wip {
			// what the next session was told stays beside the fact, which
			// replaces an earlier interim head's
			if i := slices.Index(findings, wipLine); wipLine != "" && i >= 0 {
				findings = slices.Clone(findings)
				findings[i] = v.findings[0]
			} else {
				addFindings(v.findings, "review")
			}
			wipLine, reason = v.findings[0], v.reason
			return false
		}
		if v.stronger {
			model = t.cfg.Models.Stronger
		}
		from := "review"
		if v.requested {
			from = "changes"
		}
		setFindings(v.findings, from)
		if len(v.findings) > 0 && !v.conflict {
			t.gateFindings = true
		}
		own, reason = nil, v.reason
		if v.requested &&
			(u.Attempts >= t.cfg.MaxSessions+u.SessionsAdded() || t.cfg.WallClockCap+u.TimeAdded()-u.AgentTime < least()) {
			before := u
			t.capGrant(&u)
			draw := policy.Draw{Sessions: u.ExtraAttempts - before.ExtraAttempts, AgentTime: u.ExtraTime - before.ExtraTime}
			refused := false
			switch {
			case v.by != "" && (gateresults.IsPerson(v.by) || t.agentDraw < versionAgentDraw):
				t.recordGrant(v.by, draw, u)
			case v.by != "":
				refused = !t.recordAgentDraw(v.by, draw, u)
			case t.auditDraw >= versionAuditDraw:
				refused = !t.recordAuditDraw(draw, u)
			}
			if refused {
				// the pool (or the card) is empty: the grant goes back and
				// the card asks a human
				u = before
				t.recordUsage(u)
				return false
			}
			return true
		}
		return false
	}
	// refund is an attempt, or agent time alone after a session that took
	// no number (u.LastUncounted): what a park on an image gives back for
	// the session that asked for its tool, and a hold for the session it
	// stopped
	refund := func() {
		if u.LastUncounted {
			t.grantTime(&u)
			return
		}
		t.grant(&u)
	}
	// buy is what an answer after a session buys: refund's. A draw is the
	// row's: the slice after a session that took no number alone stays the
	// run's
	buy := func() {
		if u.LastUncounted {
			refund()
		}
	}
	// took acts on the resolution the last wait took (versionCases): a
	// successor closes the card into one with the check-in stop's work
	// state, a close waits for the issue's close Act made, a handover sets
	// the next session's model, a re-verification takes the head through
	// the gates at the loop's top. The rest need nothing more: the raises
	// are the row's, the note is in t.answers
	took := func() (final, why string) {
		res, findings := t.takeResolution(), t.stopFindings
		t.stopFindings = ""
		if res == nil {
			return "", ""
		}
		switch res.Action {
		case cases.ActSuccessor:
			return t.closeIntoSuccessor(findings)
		case cases.ActClose:
			return t.awaitClose()
		case cases.ActHandover:
			model = t.handoverModel(model, res.Args)
		case cases.ActReverify, cases.ActRouteApproval, cases.ActRerunChecks, cases.ActConfirmAudit:
			t.reverify, t.rerun = true, res.Action == cases.ActRerunChecks
		}
		return "", ""
	}
	// held ends every wait for a human of this loop: the task's final state
	// when the wait decided one, else the console's raises are read from
	// the row, the change requests that answered
	// it join the next session's findings (the human's comments are in
	// t.answers) and its resolution is taken (versionCases)
	held := func(final, why string, answer []string) (string, string) {
		t.waitEnded = workflow.Now(t.ctx)
		if final == "" {
			t.readRaise(&u)
			addFindings(answer, "changes")
			if len(answer) > 0 {
				t.gateFindings = true
			}
			return took()
		}
		return final, why
	}
	// unanswered is how many sessions in a row got no model answer;
	// at unansweredSessions of them askUnanswered
	// asks a human, whose answer buys agent time, and counts again
	unanswered := 0
	askUnanswered := func() (final, why string) {
		if unanswered < unansweredSessions {
			return "", ""
		}
		ask := NoAnswerReason(unanswered, reason)
		unanswered = 0
		if final, why := held(t.awaitHuman(ask, nil)); final != "" {
			return final, why
		}
		buy()
		return "", ""
	}
	// verifyAtCap takes the branch's head past the base through verify
	// when no verification judged it: head "" for none.
	verifyAtCap := func() (head string, v verdict, answered bool) {
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityBranchHead, t.taskID).Get(t.ctx, &head); err != nil {
			return "", verdict{final: "failed", reason: "branch head: " + activityio.ErrMessage(err)}, false
		}
		if head == "" || slices.Contains(t.judged, head) || head == t.rerunHead || head == t.syncedHead {
			return head, verdict{}, false
		}
		// the cap card, not the approval card, takes the findings
		t.lastRound, startRef = false, head
		if v = t.verify(head); v.final == "" {
			startRef = t.adopted(v, head)
			answered = apply(v)
		}
		return head, v, answered
	}
	// timeCap is the agent-time cap: findings on its head go
	// to the cap card, whose answer buys time. The card asks with or without
	// a head: an extend draws the time.
	timeCap := func() (final, why string) {
		_, v, answered := verifyAtCap()
		switch {
		case v.final != "":
			return v.final, v.reason
		case answered:
			return "", ""
		}
		capHead := t.timeCapHead()
		if u.Attempts >= t.cfg.MaxSessions+u.SessionsAdded() {
			capHead = t.capHead()
		}
		if final, why := held(t.awaitHuman(t.sessionCapCard(capHead, reason, slices.Concat(findings, own)), nil)); final != "" {
			return final, why
		}
		return "", ""
	}
	var st activityio.RunState
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityReconcile, t.taskID).Get(t.ctx, &st); err != nil {
		return t.finish("failed", "reconcile: "+activityio.ErrMessage(err))
	}
	u = st.Usage
	if t.wipStart < versionWipStart && st.PR.Number == 0 {
		st.Head = ""
	}
	if t.trackOnce < versionTrackOnce {
		t.sizeAgentTime(st.Size)
	}
	t.answers = st.Answers
	t.posterInfo, t.answerComments = st.PosterAnswers()
	t.infoRequest = st.InfoRequest
	t.standing, t.source, t.planCard = st.Standing, st.Source, st.PlanCard
	t.orphanPR = st.FactoryPR && st.PR.Number != 0
	t.bump = st.Bump
	if st.PR.Number != 0 && (t.wipStart < versionWipStart || !st.Unfinished) {
		t.judged = append(t.judged, st.Head)
	}
	t.returns, t.history, t.reviews, t.round = st.Returns, st.History, st.Reviews, st.Round
	for _, id := range st.DisputesAsked {
		if t.disputesAsked == nil {
			t.disputesAsked = map[string]bool{}
		}
		t.disputesAsked[id] = true
	}
	if st.CheckinMark != nil && t.marksKept() {
		// the repeat guard goes on from the stop the card's cases keep
		t.lastCheckinStop = *st.CheckinMark
	}
	// a person's replan pending at the start of a card with work: a
	// reopened final card switches before its closed pull request ends
	// it. A merge not yet recorded on the row, a closed issue and the
	// screening's wait take none; a fresh card takes it at the loop
	// top, after its screening and its track step.
	if t.replans() && (u.Attempts > 0 || st.PR.Number != 0 || st.PRClosed) &&
		!st.Skip && !st.Merged && !st.IssueClosed && !st.Screening && st.Status != "closing" {
		if sw, step, ok := t.takeToPlan(); ok {
			if final, why, done := t.switchFromWait(sw, step, st.Status); done {
				return t.finish(final, why)
			}
		}
	}
	// a fresh card's whole time before its screening passed is the
	// screening's: no wait takes a replan
	t.screening = u.Attempts == 0 && st.PR.Number == 0 && !st.ScreeningPassed && t.screens()
	if t.waitsForDependencies(st, u) {
		final, why, answer := t.awaitDependencies(st)
		if final != "" {
			return t.finish(final, why)
		}
		// the card starts: the first session's path below
		setFindings(answer, "changes")
		st.Status = "queued"
	}
	// alert-precheck (roadmap 181, Stage 18 item 3.12): an alert card
	// whose alert no longer fires closes itself before its first model
	// call; a transient burst files no work. A dependency wait that ran
	// here is over: only a card that would start or resume work checks.
	if st.Source == kernel.SourceAlert && !st.Skip && !st.Merged &&
		!st.IssueClosed && !st.PRClosed && !st.Roll && st.Status != "closing" &&
		st.Status != "waiting-human" && st.Status != "waiting-poster" && st.Status != "waiting-image" && st.PR.Number == 0 {
		var firing bool
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityAlertPreCheck, t.taskID).Get(t.ctx, &firing); err != nil {
			return t.finish("failed", "alert pre-check: "+activityio.ErrMessage(err))
		}
		if !firing {
			return t.finish("failed", cases.AlertNoLongerFires)
		}
	}
	if t.climbed(st.Climbed) {
		model = t.cfg.Models.Stronger
	}
	// the stop the run's last ask is, as its case names it (RunState.Ask)
	ask := st.Ask
	switch {
	case st.Skip:
		return st.Status, nil
	case st.Status == "closing" && t.isReport() &&
		workflow.GetVersion(t.ctx, "closing-intent", workflow.DefaultVersion, versionClosingIntent) >= versionClosingIntent:
		return t.finish(st.ClosingEnd())
	case t.isReport() && st.Question != "" &&
		workflow.GetVersion(t.ctx, "report-open-stop", workflow.DefaultVersion, versionReportOpenStop) >= versionReportOpenStop:
		var final, why string
		if st.Cap != "" {
			// the cap's wait, its own end included
			d := st.CapDecision
			final, why, _ = t.awaitCapWait(capWaitStop(d, st.Cap), &capWait{until: st.CapUntil, model: t.reportModel(st.Stronger), decision: d, restored: true})
		} else {
			final, why, _ = t.awaitHumanAgain(st.Question, st.Choices)
		}
		if final != "" {
			return t.finish(final, why)
		}
		return t.report(st.Stronger, 0)
	case t.isReport():
		return t.report(st.Stronger, 0)
	case st.Part && st.Status != "closing":
		return t.part(st)
	case st.Merged:
		// a healed run of a roll whose pull request merged waits its
		// rollout like a run that merged it: the
		// wait needs the pull request and the roll's marks
		if st.Roll {
			t.pr, t.rolling = st.PR, true
		}
		return t.finish("done", "pull request merged")
	case st.Status == "closing":
		return t.finish(st.ClosingEnd())
	case st.IssueClosed:
		return t.finish(t.closedWithoutMerge(), alerts.ReasonIssueClosed+" without merge")
	case st.PRClosed:
		t.moveFailed = true
		return t.finish("failed", "pull request closed without merge")
	case st.Roll:
		t.pr = st.PR
		return t.roll(st.Head)
	case st.FactoryPR:
		// a card for a pull request factoryd opened outside any card's
		// workflow (roadmap 187) has no session work in any state: its
		// work is the pull request linked to it, so one without it
		// (FileFactoryPRTask files none) fails
		if st.PR.Number == 0 {
			return t.finish("failed", "factory pull request: none is linked to the card")
		}
		t.pr = st.PR
		return t.factoryPR(st.Head)
	case st.Bump && st.PR.Number == 0:
		// the update card starts: the factory makes the move, and the pull
		// request opens
		commit, final, why := t.bumpMove()
		if final != "" {
			return t.finish(final, why)
		}
		v := t.verify(commit)
		if v.final != "" {
			return t.finish(v.final, v.reason)
		}
		startRef = t.adopted(v, commit)
		apply(v)
	case st.Status == "waiting-human" && st.Screening:
		// the screening's human, asked again; the answer runs the next
		// session, whose rebuilt answers are screened again. One who
		// answered before the run ended is not asked again: the answer,
		// in the rebuilt ones, judges the screening
		t.pr, startRef = st.PR, st.Head
		wait := func() (string, string, []string) { return t.awaitHumanAgain(st.Question, nil) }
		if st.ScreeningAnswered {
			wait = func() (string, string, []string) { return "", "", nil }
		}
		final, why, answer := t.screeningWait(wait)
		if final == "" {
			final, why = took()
		}
		if final != "" {
			return t.finish(final, why)
		}
		setFindings(answer, "changes")
	case st.Status == "waiting-human" && st.Cap != "":
		// the cap's wait, its own end included
		t.pr, startRef = st.PR, st.Head
		d := st.CapDecision
		final, why, answer := t.awaitCapWait(capWaitStop(d, st.Cap), &capWait{until: st.CapUntil, model: model, decision: d, restored: true})
		if final == "" {
			final, why = took()
		}
		if final != "" {
			return t.finish(final, why)
		}
		setFindings(answer, "changes")
	case st.Park != nil &&
		(st.Status == "waiting-image" || st.Status == "waiting-human" && ask.Kind == casekinds.CaseImageWait):
		// a card parked on its image waits on, asked again where it asked
		t.pr, startRef = st.PR, st.Head
		asked := ""
		if st.Status == "waiting-human" {
			asked = st.Question
		}
		final, why, answer, notes := t.awaitImage(*st.Park, st.Park.CreatedAt, asked)
		if final, why := held(final, why, answer); final != "" {
			return t.finish(final, why)
		}
		addFindings(notes, "image")
		if st.Park.Tool != "" {
			refund()
		}
	case st.Status == "waiting-human":
		t.pr, startRef = st.PR, st.Head
		final, why, answer := t.awaitHumanAgain(st.Question, st.Choices)
		if final == "" {
			final, why = took()
		}
		if final != "" {
			return t.finish(final, why)
		}
		t.readRaise(&u)
		setFindings(answer, "changes")
		switch {
		case t.reverify:
			// the loop's top takes the head through the gates
		case ask.Served():
			// the live loop answers these waits with the next
			// session alone
		case ask.Spend():
			stop := checkinStop{spend: true, callCap: ask.CallCapped()}
			if _, verify := t.checkinAnswer(&u, stop, st.PR.Number != 0, "", st.Head); !verify {
				buy()
				break
			}
			// a head the agent moved past the gates is held, not died
			// on
			t.lastRound = u.Attempts >= t.cfg.MaxSessions+u.SessionsAdded()
			v := t.resumeVerify(&st.Head)
			startRef = st.Head
			if v.final != "" {
				return t.finish(v.final, v.reason)
			}
			apply(v)
		case st.PR.Number != 0 && ask.Verifies():
			// a gate's answer verifies again, as the live gate does:
			// here from the first stage, change requests back to the
			// agent. A head the agent moved past the gates is held,
			// not died on
			if len(answer) > 0 {
				apply(verdict{findings: answer, reason: "changes requested", requested: true, by: t.changesBy})
				break
			}
			t.lastRound = u.Attempts >= t.cfg.MaxSessions+u.SessionsAdded()
			v := t.resumeVerify(&st.Head)
			startRef = st.Head
			if v.final != "" {
				return t.finish(v.final, v.reason)
			}
			apply(v)
		case ask.ScreenStop():
			// the screening gate's stop: its answer runs the screening
			// again below, as the live gate's does, and buys no session
		default:
			buy()
		}
	case st.Status == "waiting-poster":
		t.pr, startRef = st.PR, st.Head
		// an answer signalled before this run is in st.PosterInfo, and
		// its buffered signal is not counted twice: the run goes on
		if !st.InfoAnswered {
			final, why, answer := t.waitPoster(st.InfoRequestedAt)
			if final != "" {
				return t.finish(final, why)
			}
			setFindings(answer, "changes")
		}
		// a card asked before its first session spent none: the answer
		// buys none
		if u.Attempts > 0 {
			t.grantPoster(&u)
		}
	case t.wipStart >= versionWipStart && st.PR.Number != 0 && st.Unfinished:
		// the pull request's head is a session's interim push: the work
		// goes on from it in a session, not to the gates
		t.pr, startRef = st.PR, st.Head
		setFindings(append(slices.Clone(st.Findings), "the pull request's head is a session's work in progress, which ended unfinished: continue from the branch as it is"), "changes")
	case st.PR.Number != 0 && len(st.Findings) > 0:
		// the reviewer asked for changes on the pushed head and no
		// session took them up: start one
		t.pr, startRef = st.PR, st.Head
		setFindings(st.Findings, "changes")
	case st.PR.Number != 0:
		// the task's work is pushed and in review: verify it, no new session
		t.pr = st.PR
		t.lastRound = u.Attempts >= t.cfg.MaxSessions+u.SessionsAdded()
		v := t.verify(st.Head)
		if v.final != "" {
			return t.finish(v.final, v.reason)
		}
		startRef = t.adopted(v, st.Head)
		apply(v)
	case u.Attempts == 0 && (!st.ScreeningPassed):
		final, why, more := t.screen()
		if final != "" {
			return t.finish(final, why)
		}
		addFindings(more, "changes")
	}
	if t.wipStart >= versionWipStart && st.PR.Number == 0 {
		startRef = cmp.Or(startRef, st.Head)
	}
	if t.screening {
		// a healed fresh card answered a wait before its screening
		// passed: it is screened now, as a live one before its first
		// session
		final, why, more := t.screen()
		if final != "" {
			return t.finish(final, why)
		}
		addFindings(more, "changes")
	}
	if u.Attempts == 0 && st.PR.Number == 0 && slices.Contains(issueSources, st.Source) &&
		workflow.GetVersion(t.ctx, "thin-issue", workflow.DefaultVersion, versionThinIssue) >= versionThinIssue {
		if st.InfoRequest == 0 {
			if final, why := held(t.askThin()); final != "" {
				return t.finish(final, why)
			}
		}
		// an outsider's answer is screened before the track step or the planner
		// reads it
		if final, why := held(t.screenAnswers()); final != "" {
			return t.finish(final, why)
		}
	}
	if fresh := u.Attempts == 0 && st.PR.Number == 0 && t.cfg.Task.PlanShape != nil; fresh && (t.trackOnce < versionTrackOnce && slices.Contains(issueSources, st.Source) || st.TrackOpen) {
		var final, why string
		var more []string
		var toPlan *plans.PlanSwitch
		if t.trackOnce < versionTrackOnce {
			final, why, more, toPlan = t.size()
		} else {
			final, why, toPlan = t.decideTrack()
		}
		if final != "" {
			return t.finish(final, why)
		}
		addFindings(more, "changes")
		if toPlan != nil {
			// running: the plan loop reads a waiting-human row as its own
			// healed wait, and an answered screening leaves the row there
			sw := *toPlan
			if asked, _, ok := t.takeToPlan(); ok {
				sw = sw.And(asked)
			}
			if final, why, done := t.switchFromWait(sw, plans.ReplanStep{}, "running"); done {
				return t.finish(final, why)
			}
		}
	}
	for {
		t.readRaise(&u)
		if t.nextModel != "" {
			model, t.nextModel = t.nextModel, ""
		}
		if startRef != "" {
			// the head a trip of this pass stops at
			t.head = startRef
		}
		if t.reverify {
			// an answer took the head through the gates again, with no
			// session: its checks first when it ran them again
			// (versionCases)
			head := cmp.Or(startRef, t.head)
			t.reverify = false
			if t.surge >= versionSurgeResume && workflow.GetVersion(t.ctx, "reverify-slot", workflow.DefaultVersion, versionReverifySlot) >= versionReverifySlot {
				if final, why := t.awaitSlot(); final != "" {
					return t.finish(final, why)
				}
			}
			if t.rerun {
				t.rerun = false
				if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRerunChecks, t.taskID, head).Get(t.ctx, &head); err != nil {
					return t.finish("failed", "re-run the checks: "+activityio.ErrMessage(err))
				}
				t.rerunHead = head
			}
			if head != "" {
				t.lastRound = u.Attempts >= t.cfg.MaxSessions+u.SessionsAdded()
				v := t.verify(head)
				if v.final != "" {
					return t.finish(v.final, v.reason)
				}
				startRef = t.adopted(v, head)
				apply(v)
				continue
			}
		}
		attempt := u.Attempts + 1
		// the session is refused before it starts: no session, no key,
		// no failure round, and the card says why an answer will not run
		if floor := t.unfunded(model); floor.Why != "" {
			if d := floor.Decision; d != "" {
				// a spent cap resets on its own: the cap's wait, not a
				// human's, and no session ran
				_, state, _ := strings.Cut(floor.Why, "\n")
				until := money.CapTurn(d, workflow.Now(t.ctx))
				if final, end := held(t.awaitCapWait(capWaitStop(d, money.CapWaitReason(d, money.CapFloor(d), state, until)), &capWait{until: until, model: model, decision: d})); final != "" {
					return t.finish(final, end)
				}
				continue
			}
			if final, end := held(t.awaitHuman(floor.Stop(slices.Concat(findings, own)), nil)); final != "" {
				return t.finish(final, end)
			}
			continue
		}
		if attempt > t.cfg.MaxSessions+u.SessionsAdded() {
			answered := false
			var v verdict
			if _, v, answered = verifyAtCap(); v.final != "" {
				return t.finish(v.final, v.reason)
			}
			if !answered {
				if final, why := held(t.awaitHuman(t.sessionCapCard(t.capHead(), reason, slices.Concat(findings, own)), nil)); final != "" {
					return t.finish(final, why)
				}
				// a draw is the row's: the loop's top reads the cap again
				continue
			}
		}
		if final, why, ok := t.decided(); ok {
			return t.finish(final, why)
		}
		for _, f := range t.drainChanges() {
			if !slices.Contains(findings, f) {
				addFindings([]string{f}, "changes")
				t.gateFindings = true
			}
		}
		if workflow.GetVersion(t.ctx, "comments-to-session", workflow.DefaultVersion, versionCommentsToSession) >= versionCommentsToSession {
			t.takeComments()
		}
		remaining := t.cfg.WallClockCap + u.TimeAdded() - u.AgentTime
		if remaining < least() {
			if final, why := timeCap(); final != "" {
				return t.finish(final, why)
			}
			// a draw is the row's: the loop's top reads the time again
			continue
		}
		if remaining <= 0 {
			return t.finish("failed", "wall-clock cap reached")
		}
		// the screening is no wait: the card queues by the answer's time
		answered := t.waitEnded
		if final, why := held(t.screenAnswers()); final != "" {
			return t.finish(final, why)
		}
		if !answered.IsZero() {
			t.waitEnded = answered
		}
		if t.reverify {
			continue
		}
		if t.surge >= versionSurgeResume {
			if final, why := t.awaitSlot(); final != "" {
				return t.finish(final, why)
			}
		}
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivitySetState, t.taskID, "running").Get(t.ctx, nil); err != nil {
			return t.finish("failed", "set running: "+activityio.ErrMessage(err))
		}
		// only here is the card running, a status BecomePlan accepts: a
		// to_plan that waited behind a person's wait is not refused
		if sw, step, ok := t.takeToPlan(); ok {
			if final, switched, err := t.replanToPlan(step, sw); switched {
				return final, err
			}
		}
		// a second to_plan, pending behind one refused, goes before the
		// session as well
		if sw, step, ok := t.takeToPlan(); ok {
			if final, switched, err := t.replanToPlan(step, sw); switched {
				return final, err
			}
		}
		began := workflow.Now(t.ctx)
		var res activityio.SessionResult
		agentTime := t.cfg.Task.AgentTime
		if card := t.cfg.WallClockCap + u.TimeAdded(); card != agentTime &&
			workflow.GetVersion(t.ctx, "session-time", workflow.DefaultVersion, versionSessionTime) >= versionSessionTime {
			agentTime = card
		}
		info, comments := t.passedAnswers()
		in := activityio.SessionInput{
			TaskID: t.taskID, Attempt: attempt, Sessions: t.cfg.MaxSessions + u.SessionsAdded(), Model: model,
			Findings: slices.Concat(findings, own), Answers: t.answers, PosterInfo: info, AnswerComments: comments, StartRef: startRef, ParentSessionID: parent,
			ParentStop: parentStop, ParentOutcome: parentOutcome, ParentTrip: parentTrip, ParentDeadEnd: parentDeadEnd,
			PolicyVersion: t.cfg.PolicyVersion, AgentTime: agentTime, CheckIn: t.cfg.Task.CheckIn, HoldStop: t.holdStop >= versionHoldStop,
			Close: t.sessionClose >= versionSessionClose,
		}
		checkinPending := (t.gateFindings || t.deadFrom != "") && t.cfg.Task.CheckIn > 0
		var gates *gateresults.GateResults
		if len(t.reviews) > 0 {
			g := t.lastGates
			gates = &g
		}
		in.LastGates = gates
		window := remaining
		if t.runningClock >= versionRunningClock {
			in.Remaining = remaining
			window += sessionWaitBound
		}
		in.RoomWaited = t.roomStep >= versionRoomStep
		if t.roomWindow >= versionRoomWindow {
			in.RoomExtra, in.TimeAdded, in.Remaining = t.roomExtra(u), u.TimeAdded(), remaining
			window += in.RoomExtra
		}
		if checkinPending {
			if t.checkinClock >= versionCheckinClock {
				in.CheckinExtra, in.Remaining = policy.MaxCheckinTime, remaining
				window += in.CheckinExtra
			}
			switch {
			case t.gateFindings:
				in.CheckInAsk = t.checkinAsk(parent, slices.Concat(findings, own),
					append(slices.Clone(sources), slices.Repeat([]string{"session"}, len(own))...), t.lastGates)
			default:
				in.CheckInAsk = t.deadAsk(reason, gates)
			}
		} else {
			in.Handover = handoverNote
		}
		t.bump = false // from here the branch holds a session's work too
		t.dropRetryPresses()
		v, decided, err := t.runSession(t.sessionOptions(window), &res, stepnames.ActivityRunSession, in)
		t.gateFindings, t.deadFrom, handoverNote = false, "", ""
		if !decided && imageNotPinned(err) {
			// no sandbox started: no attempt, no agent time, the same input
			// once the image is pinned
			final, why, answer, notes := t.parkOnImage("", "")
			if final, why := held(final, why, answer); final != "" {
				return t.finish(final, why)
			}
			addFindings(notes, "image")
			continue
		}
		if err == nil && !decided && res.Outcome == activityio.OutcomeNotStarted {
			// no agent ran: no attempt, no agent time, the same input after
			if ask := t.notStarted(res.Summary); ask.Reason != "" {
				if final, why := held(t.awaitHuman(ask, nil)); final != "" {
					return t.finish(final, why)
				}
			}
			continue
		}
		t.pendingPods = 0
		platformKilled := err == nil && !decided && res.Outcome == activityio.OutcomePlatformKilled
		if !platformKilled {
			t.platformDeaths = nil
		}
		if t.wipStart >= versionWipStart && err == nil && !decided && res.Commit != "" {
			switch res.Outcome {
			case activityio.OutcomeNoPush, activityio.OutcomeRedirect, activityio.OutcomeRetryStronger, activityio.OutcomeProviderRefused, activityio.OutcomePlatformKilled, activityio.OutcomeDayCap, activityio.OutcomeWallClock, activityio.OutcomeHeld:
				startRef = res.Commit
				if res.Outcome == activityio.OutcomeProviderRefused || res.Outcome == activityio.OutcomePlatformKilled {
					parent, parentStop, parentOutcome, parentTrip, parentDeadEnd = res.SessionID, textutil.Truncate(res.Summary, sessionfacts.CarryStopBytes), res.Outcome, res.Trip, res.DeadEnd
				}
			}
		}
		if err == nil && !decided && res.Outcome == activityio.OutcomeProviderRefused {
			if ask := t.providerRefused(&refusals, plans.ProviderWait{Status: res.Status, Reason: res.Reason, Until: res.Until, Words: res.Words}, model); ask.Reason != "" {
				if final, why := held(t.awaitHuman(ask, nil)); final != "" {
					return t.finish(final, why)
				}
			}
			continue
		}
		if platformKilled {
			// the platform ended the session: no attempt, no agent time, no
			// step to the stronger model; the next starts at once on the
			// session's model, told what ended this one. A check-in that ran
			// in it is recorded, though the platform's end wins.
			t.providerAnswered(&refusals, nil)
			if res.Model != "" {
				model = res.Model
			}
			if t.sessionKill >= versionSessionKill {
				t.death = res.Death
			}
			t.takeCheckin(res)
			if ask := t.platformDied(res.Death); ask.Reason != "" {
				if final, why := held(t.awaitHuman(ask, nil)); final != "" {
					return t.finish(final, why)
				}
			}
			own = nil
			if res.Death != nil {
				own = res.Death.Lines
			}
			continue
		}
		// a month's or a project's cap takes the day cap's path, before
		// the escalation its outcome is
		capped := err == nil && !decided && res.Capped != nil

		if capped && !res.Capped.Allowed {
			// refused at its first call: no attempt, the same input after
			if final, why := held(t.awaitCap(*res.Capped, model)); final != "" {
				return t.finish(final, why)
			}
			continue
		}
		if !res.StartFailed {
			t.providerAnswered(&refusals, err)
			u.AgentTime += t.sessionCharge(began, t.checkinTime(res))
		}
		u.LastUncounted = !t.sessionAnswered(res, began, attempt, model)
		switch {
		case !u.LastUncounted:
			u.Attempts, unanswered = attempt, 0
		case res.Outcome != activityio.OutcomeHeld:
			// a hold's stop is a human's, not the model's silence
			unanswered++
		}
		t.recordUsage(u)
		if decided && v.escalate.Reason != "" {
			// a human's answer to a stopped session buys the next one
			t.askFacts = v.escalate.Asked
			if final, why := held(t.awaitHuman(v.escalate, nil)); final != "" {
				return t.finish(final, why)
			}
			buy()
			continue
		}
		if decided {
			return t.finish(v.final, v.reason)
		}
		// under the running clock the card's agent time decides the cap at
		// the loop's top: an activity out of its window waited, and fails
		if isWallClockTimeout(err) && t.runningClock < versionRunningClock {
			reason = "wall-clock cap reached"
			if final, why := timeCap(); final != "" {
				return t.finish(final, why)
			}
			continue
		}
		if activityio.IsTerminal(err) {
			return t.finish("failed", "session: "+activityio.ErrMessage(err))
		}
		last := attempt >= t.cfg.MaxSessions+u.SessionsAdded()
		if err != nil {
			reason = "session failed: " + activityio.ErrMessage(err)
			if final, why := askUnanswered(); final != "" {
				return t.finish(final, why)
			}
			continue
		}
		ran := res.Outcome == activityio.OutcomeCheckinHuman && res.CheckIn != nil && res.CheckIn.Record != nil && res.CheckIn.Record.Moment == sessionfacts.CheckInSession
		if !res.StartFailed && (res.Outcome != activityio.OutcomeCheckinHuman && res.Outcome != activityio.OutcomeCheckinDropped ||
			ran) {
			parent, parentStop, parentOutcome, parentTrip, parentDeadEnd = res.SessionID, textutil.Truncate(res.Summary, sessionfacts.CarryStopBytes), res.Outcome, res.Trip, res.DeadEnd
		}
		if res.Model != "" {
			model = res.Model
		}
		reason = res.Summary
		if t.sessionKill >= versionSessionKill {
			t.death = res.Death
		}
		t.takeCheckin(res)
		// a session that ends without a push hands on the findings it was
		// given with its own lines: the next one may be the first to act on
		// them, and an earlier session's lines are stale. One that never
		// started has no lines of its own; a pushed one's commit goes to
		// verification, whose apply drops them.
		midNote := res.CheckIn != nil && res.CheckIn.Record != nil && res.CheckIn.Record.Moment == sessionfacts.CheckInSession
		if !res.StartFailed {
			own = res.Findings
			if !checkinPending && !midNote {
				// the check-in read these; its judgment replaces them
				own = slices.Concat(own, t.handoverLines(res))
			}
			if res.Death != nil {
				// the pod's end came after any check-in: its lines always pass
				own = slices.Concat(own, res.Death.Lines)
			}
			if res.CheckIn == nil {
				// the check-in did not run: the round ended dead, and its
				// stop reason asks the next session's check-in (plan E)
				switch res.Outcome {
				case activityio.OutcomeNoPush, activityio.OutcomeRedirect, activityio.OutcomeRetryStronger, activityio.OutcomeWallClock:
					t.deadFrom = res.SessionID
				case activityio.OutcomeDayCap:
					if res.Capped == nil || res.Capped.Allowed {
						t.deadFrom = res.SessionID
					}
				case activityio.OutcomeEscalate:
					if capped {
						// a month's or a project's cap stopped a session
						// that made calls, as the day's does
						t.deadFrom = res.SessionID
					}
				}
			} else if midNote {
				handoverNote = res.CheckIn.Handover
			}
		}
		if res.Outcome == activityio.OutcomeNoPush && t.keysCard() {
			var atMain gateresults.ProofsAtMain
			if t.gateRoom >= versionGateRoom {
				v, decided, err := t.gateActivity(true, reproOptions(), &atMain, stepnames.ActivityProofsAtMain, t.taskID)
				for noted := false; !decided && err == nil && atMain.Waits != ""; noted = true {
					if !noted {
						if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, "proofs_wait", map[string]any{"why": atMain.Waits}).Get(t.ctx, nil); err != nil {
							workflow.GetLogger(t.ctx).Warn("record the wait of the proofs at main", "task", t.taskID, "error", err)
						}
					}
					atMain = gateresults.ProofsAtMain{}
					if v, stop := t.awaitWake(); stop {
						if v.final != "" {
							return t.finish(v.final, v.reason)
						}
						own = append(own, v.findings...) // a change request goes to the next session
						break
					}
					v, decided, err = t.gateActivity(true, reproOptions(), &atMain, stepnames.ActivityProofsAtMain, t.taskID)
				}
				if decided {
					return t.finish(v.final, v.reason)
				}
				if err != nil {
					workflow.GetLogger(t.ctx).Warn("proofs at main", "task", t.taskID, "error", err)
				}
			} else if err := workflow.ExecuteActivity(workflow.WithActivityOptions(t.ctx, reproOptions()), stepnames.ActivityProofsAtMain, t.taskID).Get(t.ctx, &atMain); err != nil {
				workflow.GetLogger(t.ctx).Warn("proofs at main", "task", t.taskID, "error", err)
			}
			if atMain.Met && !midNote {
				// a round its session-moment check-in judged is not closed
				// PR-less on proofs at main: the check-in read the card's
				// pull request facts and the changeless-round rule, and its
				// handover runs the round on to the push and the merge
				// press the criteria gate runs at. The met close is the
				// fallback for a round that ended without its check-in.
				return t.finish("done", atMain.Reason)
			}
			own = append(own, atMain.Findings...)
		}
		if capped {
			// it made calls before the cap refused one: an attempt
			if final, why := held(t.awaitCap(*res.Capped, model)); final != "" {
				return t.finish(final, why)
			}
			continue
		}
		switch res.Outcome {
		case activityio.OutcomeWallClock:
			if final, why := timeCap(); final != "" {
				return t.finish(final, why)
			}
			continue
		case activityio.OutcomeRetryStronger:
			// at the top rung this is a redirect: Stronger stays Stronger
			model = t.cfg.Models.Stronger
			t.sessionReturn(res, attempt, last)
			if final, why := askUnanswered(); final != "" {
				return t.finish(final, why)
			}
			continue
		case activityio.OutcomeCheckinHuman:
			var moment string
			if res.CheckIn.Record != nil {
				moment = res.CheckIn.Record.Moment
			}
			// the work state rides the ask when no judgment ran, so the
			// card's question holds the findings and the review verdict
			ask := CheckinReason(cmp.Or(res.CheckIn.ReasonKind, cmp.Or(moment, "gate")), res.Reason, res.CheckIn.Cap, res.CheckIn.Findings, res.CheckIn.Review)
			mark := activityio.CheckinStopMark{Kind: res.CheckIn.ReasonKind, Tip: cmp.Or(res.Commit, startRef),
				RaisedSessions: u.RaisedSessions}
			if prev := t.lastCheckinStop; stopFamily(prev.Kind) == stopFamily(mark.Kind) {
				if again := RepeatAsk(prev, mark); again.Reason != "" {
					ask = again
				}
			}
			t.lastCheckinStop = mark
			if t.marksKept() {
				t.tripMark = &mark
			}
			t.stopFindings = workStateLines(res.CheckIn.Findings, res.CheckIn.Review)
			t.head = cmp.Or(res.Commit, startRef, t.head)
			t.checkinStop = checkinStopOf(res)
			if final, why := held(t.awaitHuman(ask, nil)); final != "" {
				return t.finish(final, why)
			}
			if t.reverify {
				// the session's push is the head the answer takes through
				// the gates
				startRef = cmp.Or(res.Commit, startRef)
				continue
			}
			if t.noTypedSuccessor < versionNoTypedSuccessor && len(t.answers) > 0 && strings.Contains(t.answers[0], ": Close into a successor") {
				return t.finish(t.closeIntoSuccessor(workStateLines(res.CheckIn.Findings, res.CheckIn.Review)))
			}
			spend := checkinSpendKind(res.CheckIn.ReasonKind)
			stop := checkinStop{spend: spend,
				callCap: spend && checkinStopOf(res) != ""}
			var verify bool
			if startRef, verify = t.checkinAnswer(&u, stop, t.pr.Number != 0 && startRef != "", res.Commit, startRef); verify {
				// verified below, as a dropped check-in's head is
				res.Commit = startRef
				break
			}
			buy()
			continue
		case activityio.OutcomeCheckinDropped:
			// a history from before the check-in gave no verdicts: its
			// check-in dropped every finding, and the head verifies again
			// below. The check-in's pod pushed nothing: the head it judged
			// is startRef.
			res.Commit = startRef
		case activityio.OutcomeNoPush, activityio.OutcomeRedirect, activityio.OutcomeProviderRefused, activityio.OutcomeDayCap, activityio.OutcomeNotStarted:
			if t.sessionReturn(res, attempt, last) {
				model = t.cfg.Models.Stronger
			}
			if t.trackOnce < versionTrackOnce && res.Outcome == activityio.OutcomeNoPush && res.OverBound != nil {
				// the merge of main cannot fit the card's line bound: the
				// card closes into a successor that starts from main's tip
				// and carries the patch and the findings
				packed, _ := activityio.PackCardLines(slices.Clone(res.Findings))
				return t.finish(t.closeIntoSuccessor(packed))
			}
			if final, why := askUnanswered(); final != "" {
				return t.finish(final, why)
			}
			continue
		case activityio.OutcomeMissingTool:
			final, why, answer, notes := t.parkOnImage(res.Tool, res.Need)
			if final, why := held(final, why, answer); final != "" {
				return t.finish(final, why)
			}
			addFindings(notes, "image")
			refund()
			continue
		case activityio.OutcomeNeedsInfo, activityio.OutcomeEscalate:
			t.askFacts = res.Asked
			if res.Outcome == activityio.OutcomeNeedsInfo {
				if final, why := held(t.awaitPoster(res.Reason)); final != "" {
					return t.finish(final, why)
				}
				t.grantPoster(&u)
				continue
			}
			// a run from before request_info takes it as an escalation
			if final, why := held(t.awaitHuman(cases.Stop{Reason: res.Reason, Kind: res.Kind}, res.Choices)); final != "" {
				return t.finish(final, why)
			}
			buy()
			continue
		case activityio.OutcomeReplan:
			final, ask, done, err := t.replanCut(res)
			if done {
				return final, err
			}
			if final, why := held(t.awaitHuman(cases.Stop{Reason: ask, Kind: casekinds.CaseOther}, nil)); final != "" {
				return t.finish(final, why)
			}
			buy()
			continue
		case activityio.OutcomeHeld:
			refund()
			continue
		case activityio.OutcomeClosed:
			return t.finish("closed", kernel.ClosedNoChange+res.Reason)
		}
		startRef = res.Commit
		if final, why, ok := t.decided(); ok {
			return t.finish(final, why)
		}
		t.lastRound = last
		v = t.verify(res.Commit)
		if v.final != "" {
			return t.finish(v.final, v.reason)
		}
		startRef = t.adopted(v, res.Commit)
		apply(v)
	}
}

// report is a report task's run: one session in report mode
// whose last message becomes the issue comment, then done; a session the
// provider refused runs again after the wait, refusals the ones in a row,
// and one the gate supervisor stopped runs again on the human's answer, as
// does a prover's run that left its plan's proofs owed.
func (t *taskRun) report(stronger bool, refusals int) (string, error) {
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivitySetState, t.taskID, "running").Get(t.ctx, nil); err != nil {
		return t.finish("failed", "set running: "+activityio.ErrMessage(err))
	}
	var res activityio.ReportResult
	model := t.reportModel(stronger)
	t.floorModel = &model
	args := []any{t.taskID, model, t.cfg.PolicyVersion}
	switch {
	case t.roomStep >= versionRoomStep:
		args = append(args, t.answers, true)
	case len(t.answers) > 0:
		// the answers to the card's stops are the guidance the stops
		// promised; a run with none schedules the inputs it always did
		args = append(args, t.answers)
	}
	t.dropRetryPresses()
	v, decided, err := t.runSession(t.sessionOptions(t.cfg.WallClockCap), &res, stepnames.ActivityRunReport, args...)
	if !decided && err == nil && res.NotStarted == "" && t.pendingPods > 0 &&
		workflow.GetVersion(t.ctx, "report-pods-in-a-row", workflow.DefaultVersion, versionReportPodsInARow) >= versionReportPodsInARow {
		t.pendingPods = 0
	}
	switch {
	case decided && v.escalate.Reason != "" &&
		workflow.GetVersion(t.ctx, "report-escalate", workflow.DefaultVersion, versionReportEscalate) < versionReportEscalate:
		return t.finish("failed", v.escalate.Reason)
	case decided && v.escalate.Reason != "":
		// the gate supervisor's stop asks the human, whose answer runs the
		// report again
		t.askFacts = v.escalate.Asked
		if final, why, _ := t.awaitHuman(v.escalate, nil); final != "" {
			return t.finish(final, why)
		}
		return t.report(stronger, refusals)
	case decided:
		return t.finish(v.final, v.reason)
	case err != nil:
		return t.finish("failed", "report session: "+activityio.ErrMessage(err))
	case res.NotStarted != "":
		if ask := t.notStarted(res.NotStarted); ask.Reason != "" {
			if final, why, _ := t.awaitHuman(ask, nil); final != "" {
				return t.finish(final, why)
			}
		} else if final, why, ok := t.decided(); ok {
			return t.finish(final, why)
		}
		return t.report(stronger, refusals)
	case res.Capped != nil:
		if final, why, _ := t.awaitCap(*res.Capped, model); final != "" {
			return t.finish(final, why)
		}
		return t.report(stronger, refusals)
	case res.Refused.Status != 0:
		if ask := t.providerRefused(&refusals, res.Refused, model); ask.Reason != "" {
			if final, why, _ := t.awaitHuman(ask, nil); final != "" {
				return t.finish(final, why)
			}
		} else if final, why, ok := t.decided(); ok {
			return t.finish(final, why)
		}
		return t.report(stronger, refusals)
	}
	t.providerAnswered(&refusals, nil)
	if res.Unproved != nil &&
		workflow.GetVersion(t.ctx, "prover-unproved", workflow.DefaultVersion, versionProverUnproved) >= versionProverUnproved {
		// the plan still owes the proofs: the case's answer runs the prover
		// again, and its close ends it
		t.askFacts = res.Unproved.Asked
		if final, why, _ := t.awaitHuman(ProverUnprovedReason(*res.Unproved), res.Unproved.Choices); final != "" {
			return t.finish(final, ProverEndReason(*res.Unproved, why))
		}
		return t.report(stronger, refusals)
	}
	if res.Filed &&
		workflow.GetVersion(t.ctx, "prover-after-session", workflow.DefaultVersion, versionProverAfterSession) >= versionProverAfterSession {
		return t.runFiled(stronger, refusals)
	}
	return t.finish("done", "report kept on the task, no issue comment")
}

// runFiled runs a prover's filing at main after its session, once a node
// has room for its runner pod (runSession's wait step). A run that ran no
// test runs again, and the podWaits-th in a row asks a human; a run
// that leaves a proof owed, one no session filed, runs the prover's next
// session, which reads the store.
func (t *taskRun) runFiled(stronger bool, refusals int) (string, error) {
	var res activityio.FiledRun
	v, decided, err := t.runSession(reproOptions(), &res, stepnames.ActivityRunFiledProofs, t.taskID, t.roomStep >= versionRoomStep)
	switch {
	case decided && v.escalate.Reason != "":
		t.askFacts = v.escalate.Asked
		if final, why, _ := t.awaitHuman(v.escalate, nil); final != "" {
			return t.finish(final, why)
		}
		return t.runFiled(stronger, refusals)
	case decided:
		return t.finish(v.final, v.reason)
	case err != nil:
		return t.finish("failed", "the run of the prover's filing at main: "+activityio.ErrMessage(err))
	}
	if res.NotStarted == "" {
		t.filedNotRun = 0
	}
	switch {
	case res.NotStarted != "":
		if t.filedNotRun++; t.filedNotRun == podWaits {
			t.filedNotRun = 0
			if final, why, _ := t.awaitHuman(FiledNotRunReason(podWaits, res.NotStarted), nil); final != "" {
				return t.finish(final, why)
			}
		} else if final, why, ok := t.decided(); ok {
			return t.finish(final, why)
		}
		return t.runFiled(stronger, refusals)
	case res.Again:
		return t.report(stronger, refusals)
	}
	return t.finish("done", "report kept on the task, no issue comment")
}

// reportModel is the model a report session runs on: the stronger one for
// a report that starts there.
func (t *taskRun) reportModel(stronger bool) string {
	if stronger {
		return t.cfg.Models.Stronger
	}
	return t.cfg.Models.Start
}
