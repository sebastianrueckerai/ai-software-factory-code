package taskflow

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// The merge queue (stage11-design.md 1.4, merge: {queue: project}): one
// pull request of a project merges at a time. A task enters at the
// approval stage; the oldest entry of a project holds the turn. The
// project is the task's repository, as an approval request's is. The turn
// merges main in and runs the checks of a head that moved. A task leaves
// the queue while it waits for a human, its approval or any other wait
// (versionHumanWaitQueue), and every merge happens at a turn it holds: an
// approval, or a merge after another wait, enters it again first, and
// that turn merges main in once more and holds through the merge
// (versionQueueWaits, holdTurn). A failed merge keeps the turn through its
// retries, and a refused merge or exhausted retries leave the queue until
// the next approval. A run from before human-wait-queue holds its turn
// through a gate's wait, and one from before queue-waits through the
// approval wait and the merge too.

// queued: the task's process merges one pull request of the project at a
// time; a roll takes no turn.
func (t *taskRun) queued() bool {
	if t.rolling {
		return false
	}
	return t.cfg.Task.Queue == policy.QueueProject
}

// waitsOutOfQueue: the task leaves its merge queue while its approval
// waits for a human, and an approval takes a turn again before the merge
// (versionQueueWaits).
func (t *taskRun) waitsOutOfQueue() bool {
	return t.queueWaits >= versionQueueWaits && t.queued()
}

// turn waits, at no cost, for the task's turn in its project's merge
// queue, then merges main into head (SyncWithMain). stop ends the stages
// with v (a terminal signal, a change request, a person's replan,
// a conflict, a failed activity).
func (t *taskRun) turn(head string) (sync activityio.SyncResult, v verdict, stop bool) {
	for {
		var ahead int
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityEnterQueue, t.taskID).Get(t.ctx, &ahead); err != nil {
			return sync, verdict{final: "failed", reason: "enter the merge queue: " + activityio.ErrMessage(err)}, true
		}
		t.inTurn = ahead == 0
		if t.inTurn {
			t.turnLost = false
			break
		}
		if v, stop := t.awaitWake(); stop {
			return sync, v, true
		}
	}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivitySyncWithMain, t.taskID, t.pr.Number, head).Get(t.ctx, &sync); err != nil {
		return sync, verdict{final: "failed", reason: "merge main into the pull request: " + activityio.ErrMessage(err)}, true
	}
	if sync.Conflict != "" {
		return sync, t.conflictVerdict(sync.Conflict, sync.Branch), true
	}
	return sync, verdict{}, false
}

// awaitWake waits until the queue's turn may have come: the signal of it,
// a signal that decides the card, or queueRecheck. stop ends the stages with
// v (a terminal signal, a change request, a person's replan).
func (t *taskRun) awaitWake() (v verdict, stop bool) {
	timerCtx, cancel := workflow.WithCancel(t.ctx)
	sel := workflow.NewSelector(t.ctx)
	for _, n := range []string{stepnames.SignalQueueTurn, stepnames.SignalPRMerged, stepnames.SignalPRClosed, stepnames.SignalIssueClosed, stepnames.SignalChangesRequested} {
		sel.AddReceive(workflow.GetSignalChannel(t.ctx, n), func(workflow.ReceiveChannel, bool) {})
	}
	if t.replans() {
		sel.AddReceive(workflow.GetSignalChannel(t.ctx, stepnames.SignalToPlan), func(workflow.ReceiveChannel, bool) {})
	}
	sel.AddFuture(workflow.NewTimer(timerCtx, queueRecheck), func(workflow.Future) {})
	sel.Select(t.ctx)
	cancel()
	for workflow.GetSignalChannel(t.ctx, stepnames.SignalQueueTurn).ReceiveAsync(nil) {
	}
	if final, why, ok := t.decided(); ok {
		return verdict{final: final, reason: why}, true
	}
	if changes := t.drainChanges(); len(changes) > 0 {
		return verdict{findings: changes, reason: "changes requested", requested: true, by: t.changesBy}, true
	}
	if t.replans() {
		if sw, step, ok := t.takeToPlan(); ok {
			if final, why, done := t.switchFromWait(sw, step, "in-review"); done {
				return verdict{final: final, reason: why}, true
			}
		}
	}
	return verdict{}, false
}

// holdTurn takes the turn again for a merge after the card left the
// queue for a human (turnLost), as an approval's turn does: head is the
// one to merge, commit when the turn did not move it, the synced head on
// the cheap turn. A head that moved past the gated change, or merged main
// in on a file of the pull request (synced), stops with v. A card that
// holds its turn merges commit.
func (t *taskRun) holdTurn(commit string) (head string, v verdict, stop bool) {
	if !t.turnLost || !t.queued() {
		return commit, verdict{}, false
	}
	sync, v, stop := t.turn(commit)
	if stop {
		return commit, v, true
	}
	if sync.To == commit {
		return commit, verdict{}, false
	}
	if v, again := t.movedPast(sync.To, t.gatedChange); again {
		return commit, v, true
	}
	if len(sync.Overlap) > 0 {
		return commit, verdict{synced: true, head: sync.To}, true
	}
	// the cheap turn: main's new commits share no file with the pull
	// request, so Forgejo keeps an approval on the head the sync made, and
	// the checks that held for commit hold
	t.checkedHead = cmp.Or(t.checkedHead, commit)
	t.syncedHead, t.head = sync.To, sync.To
	return sync.To, verdict{}, false
}

// queueTurn takes the task's turn (turn) and runs the checks stage again
// on a head that moved, recorded as factoryd's own move like a re-run's.
// findings are the red checks on the synced head; stop ends the stages
// with v. The caller leaves the queue.
func (t *taskRun) queueTurn(head *string, g *gateresults.GateResults, review *gateresults.Review) (findings []string, v verdict, stop bool) {
	sync, v, stop := t.turn(*head)
	if stop {
		return nil, v, true
	}
	if sync.To == *head {
		return nil, verdict{}, false
	}
	if v, again := t.movedPast(sync.To, t.gatedChange); again {
		return nil, v, true
	}
	cheap := g.ChecksPassed || workflow.GetVersion(t.ctx, "cheap-turn-green", workflow.DefaultVersion, versionCheapTurnGreen) < versionCheapTurnGreen
	if len(sync.Overlap) == 0 && cheap {
		// the cheap turn: main's new commits touch no file of the pull
		// request, so the checks that passed on the old head hold, and
		// the merge reads their green there (checkedHead); red checks
		// that went to the card hold for no head, so the synced one runs
		// its own
		t.checkedHead, *head, t.syncedHead = *head, sync.To, sync.To
		return nil, verdict{}, false
	}
	*head, t.rerunHead, t.syncedHead = sync.To, sync.To, sync.To
	g.ChecksPassed = false
	return t.runStage(policy.StageChecks, head, g, review)
}

// restageable: a queue head red at its merge goes back through its turn,
// whatever its re-runs: restage bounds them.
func (t *taskRun) restageable() bool {
	return t.queued()
}

// restage takes a queue head whose checks were red at its merge back
// through its turn; the approval request the red merge left open is
// withdrawn first. The turn merges main in: a red main pauses the queue,
// so the turn comes back once a fix made main green, and a head that
// moved runs its checks. With nothing new from main the head's own checks
// are waited on and the red ones run again on an empty commit
// (RerunChecks); red checks that pass there, on the same tree, are flaky
// (checks_flaky), never findings. A green head goes to the approval again.
// A turn on which main did not move is a re-run, one that merged main in a
// move. A head still red on an unmoved main after its maxRestages re-runs,
// its checks red or green there though its merge read red again, or any
// head after maxTurns turns, leaves the queue, so the
// cards behind it merge, and waits outside it for a human, the escalation
// naming its red checks or the merge's refusal: an answer puts it back at
// the queue's end, a new entry with its turns afresh, and a change request
// sends it to the agent, whose fix enters the queue anew. The re-staged
// head's own checks decide its merge (no checkedHead).
func (t *taskRun) restage(commit string, g gateresults.GateResults, review gateresults.Review, reviewed bool, capped, card, covered []string) verdict {
	refusal := ""     // the red merge that began this turn, "" after red checks
	var last []string // what ended the last turn red: its checks, or its merge's refusal
	moves, reruns := 0, 0
	for n := 1; ; n++ {
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityWithdrawApproval, t.taskID).Get(t.ctx, nil); err != nil {
			return verdict{final: "failed", reason: "withdraw the approval request: " + activityio.ErrMessage(err)}
		}
		if n > maxTurns {
			if v, stop := t.leaveRed(n-1, moves, reruns, last); stop {
				return v
			}
			n, refusal, moves, reruns = 0, "", 0, 0
			continue
		}
		sync, v, stop := t.turn(commit)
		if stop {
			return v
		}
		from, moved := commit, sync.To != commit
		if moved {
			if v, again := t.movedPast(sync.To, t.gatedChange); again {
				return v
			}
			moves++
		}
		t.checkedHead = ""
		var red []string
		if !moved {
			// the turn re-runs the head's red checks itself, not the
			// checks stage
			t.redHead = ""
			if red, v, stop = t.runStage(policy.StageChecks, &commit, &g, &review); stop {
				return v
			}
		}
		spent := reruns >= maxRestages
		if !moved && spent && (len(red) > 0 || refusal != "") {
			if len(red) == 0 {
				red = []string{refusal}
			}
			if v, stop := t.leaveRed(n, moves, reruns, red); stop {
				return v
			}
			n, refusal, moves, reruns = 0, "", 0, 0
			continue
		}
		if !moved {
			reruns++
		}
		refusal = ""
		if moved || len(red) > 0 {
			if moved {
				commit, t.syncedHead = sync.To, sync.To
			} else if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRerunChecks, t.taskID, commit).Get(t.ctx, &commit); err != nil {
				return verdict{final: "failed", reason: "re-run the checks: " + activityio.ErrMessage(err)}
			} else if v, again := t.movedPast(commit, t.gatedChange); again {
				return v
			}
			t.rerunHead, g.ChecksPassed = commit, false
			findings, v, stop := t.runStage(policy.StageChecks, &commit, &g, &review)
			switch {
			case stop:
				return v
			case len(findings) > 0:
				last = findings
				continue
			case len(red) > 0:
				checks := make([]string, len(red))
				for i, f := range red {
					checks[i] = textutil.FirstLine(f)
				}
				detail := map[string]any{"commit": from, "head": commit, "checks": checks}
				if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, "checks_flaky", detail).Get(t.ctx, nil); err != nil {
					workflow.GetLogger(t.ctx).Warn("record flaky checks", "task", t.taskID, "error", err)
				}
			}
		}
		if v = t.approval(commit, g, review, reviewed, capped, card, covered); !v.restage {
			return v
		}
		if t.waitsOutOfQueue() {
			// the head the approval's turn merged on
			commit = t.head
		}
		refusal, last = v.reason, []string{v.reason}
	}
}

// leaveRed takes a queue head still red after its turns out of the queue
// and waits for a human: the escalation's first line says on how many of
// them main moved and how many were re-runs, red follows it; stop ends the
// stages with v.
func (t *taskRun) leaveRed(turns, moves, reruns int, red []string) (v verdict, stop bool) {
	why := fmt.Sprintf("%s: main moved on %d of %d turns, and the red checks ran again on %d, so the pull request left the queue until a human answers",
		leftQueue, moves, turns, reruns)
	t.leaveQueue(why)
	return t.gateEscalated(cases.Stop{Reason: why + "\n\n" + strings.Join(red, "\n\n"), Kind: casekinds.CaseGateStop, Facts: map[string]any{cases.FactLeftQueue: true}})
}

// leaveQueue takes the task out of its project's merge queue on its way
// out of the turn; a failure is logged: Finish leaves the queue too, and
// a card still in its turn leaves at its next wait for a human.
func (t *taskRun) leaveQueue(why string) {
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityLeaveQueue, t.taskID, why).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("leave the merge queue", "task", t.taskID, "error", err)
		return
	}
	t.inTurn = false
}

// leaveForHuman takes the card out of its merge queue while it waits for
// a human. At versionHumanWaitQueue a card that left its turn already
// leaves nothing, and its merge takes the turn again first (holdTurn).
func (t *taskRun) leaveForHuman(why string) {
	if t.humanWaitQueue < versionHumanWaitQueue {
		t.leaveQueue(why)
		return
	}
	if t.inTurn {
		t.leaveQueue(why)
	}
	t.turnLost = true
}

// queueRecheck is how long a waiting task waits for queue_turn before it
// asks for its place again.
const queueRecheck = 5 * time.Minute

// queuePrefix heads the findings of red checks on the head the queue's
// sync made, in every round that checks that head.
const queuePrefix = "after main was merged in: "

// maxRestages bounds the re-runs a queue head red at its merge takes per
// queue entry, whatever main did on its other turns: a
// turn on which main did not move is one, whether RerunChecks runs the red
// checks again or the head's merge reads them anew. Before, it bounded the
// turns, each with at most one re-run.
const maxRestages = 3

// maxTurns bounds every turn a queue head red at its merge takes per queue
// entry, whether or not its sync moved the head: its
// maxRestages re-runs leave three turns of room for main moving. Main
// moves under a held turn only by what takes no turn, a roll or a push
// past the queue, about once an hour on a busy night, while a turn lasts
// one checks run of 3 to 12 minutes: three moves beside the re-runs is
// main moving on, not chance, and the head has spent six checks runs.
const maxTurns = maxRestages + 3

// leftQueue opens the escalation of a queue head still red after its
// turns (leaveRed).
const leftQueue = "the checks are still red after the merge queue's turns"

// approvalWaitLeft is why a card leaves the merge queue when its approval
// waits for a human (versionQueueWaits).
const approvalWaitLeft = "the approval waits for a human"

// humanWaitLeft is why a card at its turn leaves the merge queue when any
// other wait for a human begins (versionHumanWaitQueue).
const humanWaitLeft = "the card waits for a human"
