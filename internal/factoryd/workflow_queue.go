package factoryd

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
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

// GateMergeQueue is the gate of a task waiting behind others in its
// project's merge queue.

// queueRecheck is how long a waiting task waits for queue_turn before it
// asks for its place again.
const queueRecheck = 5 * time.Minute

// queuePrefix heads the findings of red checks on the head the queue's
// sync made, in every round that checks that head.
const queuePrefix = "after main was merged in: "

// QueueSpot is a task's place in its project's merge queue.
type QueueSpot struct {
	Ahead     int // entries before it; 0 holds the turn
	EnteredAt time.Time
	New       bool // this call put it there
}

// workflowStore is the workflow part's store: its SQL on the base's pool.
type workflowStore struct{ *storeBase }

// EnterQueue puts taskID at the end of project's merge queue unless it is
// in it, and answers its place.
func (s *workflowStore) EnterQueue(ctx context.Context, project, taskID string) (QueueSpot, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO merge_queue (project, task_id) VALUES ($1, $2) ON CONFLICT (task_id) DO NOTHING`, project, taskID)
	if err != nil {
		return QueueSpot{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return QueueSpot{}, err
	}
	spot := QueueSpot{New: n == 1}
	err = s.db.QueryRowContext(ctx, `SELECT me.entered_at, (SELECT count(*) FROM merge_queue o WHERE o.project = me.project
		AND (o.entered_at, o.task_id) < (me.entered_at, me.task_id)) FROM merge_queue me WHERE me.task_id = $1`, taskID).Scan(&spot.EnteredAt, &spot.Ahead)
	return spot, err
}

// QueueHead is the task holding project's turn.
func (s *workflowStore) QueueHead(ctx context.Context, project string) (string, bool, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT task_id FROM merge_queue WHERE project = $1 ORDER BY entered_at, task_id LIMIT 1`, project).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return id, err == nil, err
}

// QueuePlace is a task's place in its project's merge queue: the entries
// ahead of it, and the task, with its issue, that holds the turn.
type QueuePlace struct {
	Ahead     int
	HeadTask  string
	HeadIssue int64
}

// MergeQueuePlaces answers the place of every task in any project's merge
// queue, as EnterQueue gives the turn: ordered as QueueHead orders them,
// except that a paused queue puts its pause's own cards first and holds
// every other task behind them.
func (s *workflowStore) MergeQueuePlaces(ctx context.Context) (map[string]QueuePlace, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT r.task_id, r.ahead, r.head, COALESCE(h.issue_number, 0) FROM (
		SELECT q.task_id,
			CASE WHEN q.is_pause THEN 0
			     ELSE row_number() OVER (PARTITION BY q.project, q.is_pause ORDER BY q.entered_at, q.task_id) - 1 + q.paused::int END AS ahead,
			CASE WHEN q.paused THEN q.pause_head ELSE first_value(q.task_id) OVER (PARTITION BY q.project ORDER BY q.entered_at, q.task_id) END AS head
		FROM (SELECT mq.project, mq.task_id, mq.entered_at, p.project IS NOT NULL AS paused,
			COALESCE(mq.task_id IN (p.fix_task, p.revert_task), false) AS is_pause,
			CASE WHEN EXISTS (SELECT 1 FROM merge_queue f WHERE f.task_id = p.fix_task) THEN p.fix_task
			     WHEN EXISTS (SELECT 1 FROM merge_queue f WHERE f.task_id = p.revert_task) THEN p.revert_task
			     WHEN p.fix_task <> '' THEN p.fix_task ELSE COALESCE(p.revert_task, '') END AS pause_head
			FROM merge_queue mq LEFT JOIN queue_pauses p ON p.project = mq.project) q) r
		LEFT JOIN tasks h ON h.id = r.head`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]QueuePlace{}
	for rows.Next() {
		var id string
		var p QueuePlace
		if err := rows.Scan(&id, &p.Ahead, &p.HeadTask, &p.HeadIssue); err != nil {
			return nil, err
		}
		out[id] = p
	}
	return out, rows.Err()
}

// LeaveQueue takes taskID out of its project's merge queue; left: it was
// in one.
func (s *workflowStore) LeaveQueue(ctx context.Context, taskID string) (project string, left bool, err error) {
	err = s.db.QueryRowContext(ctx, `DELETE FROM merge_queue WHERE task_id = $1 RETURNING project`, taskID).Scan(&project)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return project, err == nil, err
}

// WaitingQueueHeads are the heads of every merge queue still in gate
// merge-queue: their turn came and no signal has woken them yet.
func (s *workflowStore) WaitingQueueHeads(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT h.task_id FROM (SELECT DISTINCT ON (project) task_id FROM merge_queue
		ORDER BY project, entered_at, task_id) h JOIN tasks t ON t.id = h.task_id WHERE t.gate = $1 ORDER BY h.task_id`, gateresults.GateMergeQueue)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// EnterQueue is the activity that puts the task into its project's merge
// queue and answers how many entries are ahead of it. A task behind
// others is in gate merge-queue since it began to wait; the head records
// its turn. A plan's card that groupWait holds back leaves the queue and
// answers 1, in gate merge-queue too.
func (r *flow) EnterQueue(ctx context.Context, taskID string) (int, error) {
	t, _, err := r.task(ctx, taskID)
	if err != nil {
		return 0, err
	}
	if g, wait, err := r.groupWait(ctx, t); err != nil {
		return 0, err
	} else if wait {
		left, err := r.leaveQueue(ctx, t.ID, fmt.Sprintf("waits for plan #%d to close on main: merge.groups is one_at_a_time", g.Issue))
		if err != nil {
			return 0, err
		}
		if left || t.Gate != gateresults.GateMergeQueue {
			r.record(ctx, t.ID, "queue_group_wait", map[string]any{"project": t.Repository, "plan": g.Plan, "issue": g.Issue})
		}
		if t.Gate == gateresults.GateMergeQueue {
			return 1, nil
		}
		return 1, r.store.SetGate(ctx, t.ID, gateresults.GateMergeQueue, time.Now())
	}
	spot, err := r.store.EnterQueue(ctx, t.Repository, t.ID)
	if err != nil {
		return 0, err
	}
	if spot.New {
		r.record(ctx, t.ID, "queue_entered", map[string]any{"project": t.Repository, "ahead": spot.Ahead})
	}
	// a paused queue (main is red, roll_mainfix.go, or a plan's revert,
	// roll_grouprevert.go) counts as one entry ahead of every task but the
	// pause's own cards
	if p, paused, err := r.store.QueuePause(ctx, t.Repository); err != nil {
		return 0, err
	} else if paused && (t.ID == p.FixTask || t.ID == p.RevertTask) {
		spot.Ahead = 0
	} else if paused {
		if t.Gate != gateresults.GateMergeQueue {
			r.record(ctx, t.ID, "queue_paused", map[string]any{"project": t.Repository, "run": p.RunID, "sha": p.SHA, "fix": p.FixTask, "plan": p.Plan})
		}
		spot.Ahead++
	}
	if spot.Ahead > 0 {
		if t.Gate == gateresults.GateMergeQueue {
			return spot.Ahead, nil
		}
		return spot.Ahead, r.store.SetGate(ctx, t.ID, gateresults.GateMergeQueue, spot.EnteredAt)
	}
	r.record(ctx, t.ID, "queue_turn", gateresults.GateEnd(t, gateresults.GateMergeQueue, map[string]any{"project": t.Repository, "entered": textutil.RFC3339(spot.EnteredAt)}))
	if t.Gate == gateresults.GateMergeQueue {
		return 0, r.store.SetGate(ctx, t.ID, "", time.Now())
	}
	return 0, nil
}

// groupWait answers the open group a plan's card t waits for under
// merge.groups one_at_a_time: the project's earliest open group, while
// t's own group is not open on main. A card whose own group is open is
// never held back, so two open groups never wait for each other.
func (r *flow) groupWait(ctx context.Context, t kernel.Task) (gateresults.Group, bool, error) {
	if gateresults.GroupOf(t) == t.ID {
		return gateresults.Group{}, false, nil
	}
	v := r.cfg.Policy()
	name := t.Process
	if name == "" {
		_, project, _ := v.ProjectOf(t.Repository)
		name = project.Process
	}
	if v.Processes[name].Merge.Groups != policy.GroupsOneAtATime {
		return gateresults.Group{}, false, nil
	}
	groups, err := r.store.OpenGroups(ctx)
	if err != nil {
		return gateresults.Group{}, false, err
	}
	open := groups[t.Repository]
	if len(open) == 0 || slices.ContainsFunc(open, func(g gateresults.Group) bool { return g.Plan == gateresults.GroupOf(t) }) {
		return gateresults.Group{}, false, nil
	}
	return open[0], true, nil
}

// SyncResult is SyncWithMain's answer: the head From the task passed its
// stages on, the head To after main (at Main) was merged in, equal when
// nothing moved; Conflict is Forgejo's refusal of a main that conflicts.
// Overlap lists the pull request's files that main's new commits (from
// Base, the merge base before the sync) changed too: none, and the
// checks of From hold for To (the cheap turn, roadmap 222, item 4).
type SyncResult struct {
	From, To, Main string
	Conflict       string
	Base           string
	Overlap        []string
}

// SyncWithMain merges main into the head branch of the task's pull
// request pr as the bot, unless its merge base is main's head. from is the
// head the task's stages passed: a retry after an update that went
// through finds the branch up to date and still answers the move.
func (r *flow) SyncWithMain(ctx context.Context, taskID string, pr int64, from string) (SyncResult, error) {
	t, repo, err := r.task(ctx, taskID)
	if err != nil {
		return SyncResult{}, err
	}
	main, err := r.forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, kernel.MainBranch)
	if err != nil {
		return SyncResult{}, fmt.Errorf("main's head: %w", err)
	}
	st, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, pr)
	if err != nil {
		return SyncResult{}, err
	}
	res := SyncResult{From: from, To: st.HeadSHA, Main: main, Base: st.MergeBase}
	// Forgejo recomputes the merge base in the background: a stale one
	// costs an update that moves nothing
	if st.MergeBase != main {
		err := r.forgejo.UpdatePullRequest(ctx, repo.Owner, repo.Name, pr)
		if errors.Is(err, forge.ErrUpdateConflict) {
			res.Conflict = textutil.Truncate(r.Scrub.String(err.Error()), 500)
			r.record(ctx, t.ID, cases.StepMergeConflict, map[string]any{"pr": pr, "commit": from, "refusal": res.Conflict})
			return res, nil
		}
		if err != nil {
			return SyncResult{}, err
		}
		if st, err = r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, pr); err != nil {
			return SyncResult{}, err
		}
		res.To = st.HeadSHA
	}
	if res.To != from {
		if res.Overlap, err = r.syncOverlap(ctx, repo, pr, res.Base, main); err != nil {
			return SyncResult{}, err
		}
		r.record(ctx, t.ID, "queue_synced", map[string]any{"from": from, "to": res.To, "main": main, "overlap": res.Overlap})
	}
	return res, nil
}

// maxOverlapNames bounds the file names syncOverlap asks main's commits
// about, one read each.
const maxOverlapNames = 100

// syncOverlap lists the pull request's files (a rename's old name too)
// that main changed between base and main. A pull request with more than
// maxOverlapNames names is not read: every name counts as overlapping, so
// the head's checks run again.
func (r *flow) syncOverlap(ctx context.Context, repo kernel.Repo, pr int64, base, main string) ([]string, error) {
	files, err := r.forgejo.PullRequestFiles(ctx, repo.Owner, repo.Name, pr)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, f := range files {
		for _, name := range []string{f.Filename, f.PreviousFilename} {
			if name != "" && !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	if len(names) > maxOverlapNames {
		return names, nil
	}
	overlap := []string{}
	for _, name := range names {
		changed, err := r.forgejo.ChangedBetween(ctx, repo.Owner, repo.Name, base, main, name)
		if err != nil {
			return nil, err
		}
		if changed {
			overlap = append(overlap, name)
		}
	}
	return overlap, nil
}

// LeaveQueue is the activity that takes the task out of its project's
// merge queue, why being the way out, and wakes the new head.
func (r *flow) LeaveQueue(ctx context.Context, taskID, why string) error {
	_, err := r.leaveQueue(ctx, taskID, why)
	return err
}

// leaveQueue answers whether the task left: it was in a queue.
func (r *flow) leaveQueue(ctx context.Context, taskID, why string) (bool, error) {
	project, left, err := r.store.LeaveQueue(ctx, taskID)
	if err != nil || !left {
		return false, err
	}
	r.record(ctx, taskID, "queue_left", map[string]any{"project": project, "why": why})
	head, ok, err := r.store.QueueHead(ctx, project)
	if err != nil || !ok {
		return true, err
	}
	if err := r.cfg.Workflows.Signal(ctx, head, stepnames.SignalQueueTurn, TaskSignal{}); err != nil {
		// the heal pass signals a waiting head within the minute
		log.Printf("task %s: signal the queue's new head %s: %v", taskID, head, err)
	}
	return true, nil
}

// signalQueueHeads wakes every queue head still waiting for its turn (a
// lost queue_turn); a head at its turn is not signalled, so its history
// takes no signal a minute through a long approval wait.
func signalQueueHeads(ctx context.Context, store interface {
	WaitingQueueHeads(ctx context.Context) ([]string, error)
}, wf Workflows) {
	heads, err := store.WaitingQueueHeads(ctx)
	if err != nil {
		log.Printf("heal pass: queue heads: %s", MaskedErr(err))
		return
	}
	for _, id := range heads {
		if err := wf.Signal(ctx, id, stepnames.SignalQueueTurn, TaskSignal{}); err != nil {
			log.Printf("heal pass: signal queue head %s: %s", id, MaskedErr(err))
		}
	}
}

// wakeHeld signals queue_turn to every card of repository in review in
// gate merge-queue: a plan of it closed or its revert ended, so a card
// held out of the queue for it asks again. A card behind others asks for
// its place and waits on. The heal pass does not signal held cards: they
// are no queue's head.
func (r *flow) wakeHeld(ctx context.Context, repository string) {
	cards, err := r.store.ListTasksByStatus(ctx, "in-review")
	if err != nil {
		log.Printf("wake the held cards of %s: %s", repository, MaskedErr(err))
		return
	}
	for _, c := range cards {
		if c.Repository != repository || c.Gate != gateresults.GateMergeQueue {
			continue
		}
		if err := r.cfg.Workflows.Signal(ctx, c.ID, stepnames.SignalQueueTurn, TaskSignal{}); err != nil {
			// the card asks again within queueRecheck
			log.Printf("wake held card %s: %s", c.ID, MaskedErr(err))
		}
	}
}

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
func (t *taskRun) turn(head string) (sync SyncResult, v verdict, stop bool) {
	for {
		var ahead int
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityEnterQueue, t.taskID).Get(t.ctx, &ahead); err != nil {
			return sync, verdict{final: "failed", reason: "enter the merge queue: " + errMessage(err)}, true
		}
		t.inTurn = ahead == 0
		if t.inTurn {
			t.turnLost = false
			break
		}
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
			return sync, verdict{final: final, reason: why}, true
		}
		if changes := t.drainChanges(); len(changes) > 0 {
			return sync, verdict{findings: changes, reason: "changes requested", requested: true, by: t.changesBy}, true
		}
		if t.replans() {
			if sw, step, ok := t.takeToPlan(); ok {
				if final, why, done := t.switchFromWait(sw, step, "in-review"); done {
					return sync, verdict{final: final, reason: why}, true
				}
			}
		}
	}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivitySyncWithMain, t.taskID, t.pr.Number, head).Get(t.ctx, &sync); err != nil {
		return sync, verdict{final: "failed", reason: "merge main into the pull request: " + errMessage(err)}, true
	}
	if sync.Conflict != "" {
		return sync, conflictVerdict(sync.Conflict), true
	}
	return sync, verdict{}, false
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
	if len(sync.Overlap) == 0 {
		// the cheap turn: main's new commits touch no file of the pull
		// request, so the checks that passed on the old head hold, and
		// the merge reads their green there (checkedHead)
		t.checkedHead, *head, t.syncedHead = *head, sync.To, sync.To
		return nil, verdict{}, false
	}
	*head, t.rerunHead, t.syncedHead = sync.To, sync.To, sync.To
	g.ChecksPassed = false
	return t.runStage(policy.StageChecks, head, g, review)
}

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

// approvalWithdrawn is the note of a merge approval request the
// re-stage of its red head withdrew.
const approvalWithdrawn = "withdrawn: the checks were red at the merge; the merge queue runs them again, and a green head gets a new request"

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
			return verdict{final: "failed", reason: "withdraw the approval request: " + errMessage(err)}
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
				return verdict{final: "failed", reason: "re-run the checks: " + errMessage(err)}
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

// WithdrawApproval withdraws the task's pending merge approval request
// while the merge queue re-stages its red head:
// an approval sent meanwhile finds no request open, and a green head gets
// a new one.
func (r *flow) WithdrawApproval(ctx context.Context, taskID string) error {
	return r.store.ResolveApprovals(ctx, taskID, kernel.ApprovalMerge, "denied", kernel.FactoryDecider, approvalWithdrawn)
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
