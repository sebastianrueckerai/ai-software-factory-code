package factoryd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// GateMergeQueue is the gate of a task waiting behind others in its
// project's merge queue.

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

// MergeQueuePlaces answers the place of every task in any project's merge
// queue, as EnterQueue gives the turn: ordered as QueueHead orders them,
// except that a paused queue puts its pause's own cards first and holds
// every other task behind them.
func (s *workflowStore) MergeQueuePlaces(ctx context.Context) (map[string]activityio.QueuePlace, error) {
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
	out := map[string]activityio.QueuePlace{}
	for rows.Next() {
		var id string
		var p activityio.QueuePlace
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

// SyncWithMain merges main into the head branch of the task's pull
// request pr as the bot, unless its merge base is main's head. from is the
// head the task's stages passed: a retry after an update that went
// through finds the branch up to date and still answers the move.
func (r *flow) SyncWithMain(ctx context.Context, taskID string, pr int64, from string) (activityio.SyncResult, error) {
	t, repo, err := r.task(ctx, taskID)
	if err != nil {
		return activityio.SyncResult{}, err
	}
	main, err := r.forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, kernel.MainBranch)
	if err != nil {
		return activityio.SyncResult{}, fmt.Errorf("main's head: %w", err)
	}
	st, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, pr)
	if err != nil {
		return activityio.SyncResult{}, err
	}
	res := activityio.SyncResult{From: from, To: st.HeadSHA, Main: main, Base: st.MergeBase}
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
			return activityio.SyncResult{}, err
		}
		if st, err = r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, pr); err != nil {
			return activityio.SyncResult{}, err
		}
		res.To = st.HeadSHA
	}
	if res.To != from {
		if res.Overlap, err = r.syncOverlap(ctx, repo, pr, res.Base, main); err != nil {
			return activityio.SyncResult{}, err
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
	if err := r.cfg.Workflows.Signal(ctx, head, stepnames.SignalQueueTurn, activityio.TaskSignal{}); err != nil {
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
		if err := wf.Signal(ctx, id, stepnames.SignalQueueTurn, activityio.TaskSignal{}); err != nil {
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
		if err := r.cfg.Workflows.Signal(ctx, c.ID, stepnames.SignalQueueTurn, activityio.TaskSignal{}); err != nil {
			// the card asks again within queueRecheck
			log.Printf("wake held card %s: %s", c.ID, MaskedErr(err))
		}
	}
}

// approvalWithdrawn is the note of a merge approval request the
// re-stage of its red head withdrew.
const approvalWithdrawn = "withdrawn: the checks were red at the merge; the merge queue runs them again, and a green head gets a new request"

// WithdrawApproval withdraws the task's pending merge approval request
// while the merge queue re-stages its red head:
// an approval sent meanwhile finds no request open, and a green head gets
// a new one.
func (r *flow) WithdrawApproval(ctx context.Context, taskID string) error {
	return r.store.ResolveApprovals(ctx, taskID, kernel.ApprovalMerge, "denied", kernel.FactoryDecider, approvalWithdrawn)
}
