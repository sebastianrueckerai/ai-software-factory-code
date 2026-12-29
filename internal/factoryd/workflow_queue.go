package factoryd

import (
	"cmp"
	"context"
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

// EnterQueue is the activity that puts the task into its project's merge
// queue and answers how many entries are ahead of it. A task behind
// others is in gate merge-queue since it began to wait; the head records
// its turn. A plan's card that groupWait holds back, a card on hold and one
// whose plan closed leave the queue and answer 1, in gate merge-queue too. A
// card that ended, whose run may outlive it, takes no place and answers 1.
func (r *flow) EnterQueue(ctx context.Context, taskID string) (int, error) {
	t, _, err := r.Task(ctx, taskID)
	if err != nil {
		return 0, err
	}
	if line, err := closedPlanWait(ctx, r.store, t); err != nil {
		return 0, err
	} else if line != "" {
		return 1, r.waitOutOfQueue(ctx, t, line, "queue_plan_closed", map[string]any{"project": t.Repository, "why": line})
	}
	if g, wait, err := r.groupWait(ctx, t); err != nil {
		return 0, err
	} else if wait {
		return 1, r.waitOutOfQueue(ctx, t, fmt.Sprintf("waits for plan #%d to close on main: merge.groups is one_at_a_time", g.Issue),
			"queue_group_wait", map[string]any{"project": t.Repository, "plan": g.Plan, "issue": g.Issue})
	}
	// a held card merges nothing, and main does not come into its branch
	if line, err := cardHoldWait(ctx, r.store, t); err != nil {
		return 0, err
	} else if line != "" {
		return 1, r.waitOutOfQueue(ctx, t, line, "queue_hold_wait", map[string]any{"project": t.Repository, "why": line})
	}
	spot, err := r.store.EnterQueue(ctx, t.Repository, t.ID)
	if errors.Is(err, kernel.ErrNotFound) {
		_, err := r.leaveQueue(ctx, t.ID, "the card ended")
		return 1, err
	}
	if err != nil {
		return 0, err
	}
	if spot.New {
		r.record(ctx, t.ID, "queue_entered", map[string]any{"project": t.Repository, "ahead": spot.Ahead})
	}
	// main's queue paused (main is red, internal/roll's mainfix.go, or a plan's revert,
	// roll_grouprevert.go) counts as one entry ahead of every task but the
	// pause's own cards
	if p, paused, err := r.store.QueuePause(ctx, t.Repository); err != nil {
		return 0, err
	} else if paused && t.MergesInto() != kernel.MainBranch {
		// a stage's queue goes on while main is red
	} else if paused && !p.Holds(t) {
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
// never held back, so two open groups never wait for each other, nor is one
// whose merge opens none, since it goes into its stage's branch.
func (r *flow) groupWait(ctx context.Context, t kernel.Task) (gateresults.Group, bool, error) {
	if gateresults.GroupOf(t) == t.ID || t.MergesInto() != kernel.MainBranch {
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

// waitOutOfQueue takes t out of its queue for why, recorded as step once, and
// keeps it in gate merge-queue, where it asks for its turn again.
func (r *flow) waitOutOfQueue(ctx context.Context, t kernel.Task, why, step string, detail map[string]any) error {
	left, err := r.leaveQueue(ctx, t.ID, why)
	if err != nil {
		return err
	}
	if left || t.Gate != gateresults.GateMergeQueue {
		r.record(ctx, t.ID, step, detail)
	}
	if t.Gate == gateresults.GateMergeQueue {
		return nil
	}
	return r.store.SetGate(ctx, t.ID, gateresults.GateMergeQueue, time.Now())
}

// SyncWithMain merges the branch the task's pull request pr merges into,
// main or its stage's, into its head branch
// as the owner of its head's fork, unless its merge base is that branch's head. from is the
// head the task's stages passed: a retry after an update that went
// through finds the branch up to date and still answers the move. A card that
// takes nothing from main now (mainWait) keeps its head as it stands, and Waits
// says why: each caller's next wait holds it.
func (r *flow) SyncWithMain(ctx context.Context, taskID string, pr int64, from string) (activityio.SyncResult, error) {
	t, repo, err := r.Task(ctx, taskID)
	if err != nil {
		return activityio.SyncResult{}, err
	}
	st, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, pr)
	if err != nil {
		return activityio.SyncResult{}, err
	}
	conflict, waits := "", ""
	if t.MergesInto() != kernel.MainBranch {
		// work that t waited for on hold may have reached main since t started
		if conflict, waits, err = r.bringMain(ctx, t, repo, st.HeadSHA); err != nil {
			return activityio.SyncResult{}, err
		}
	}
	main, err := r.forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, t.MergesInto())
	if err != nil {
		return activityio.SyncResult{}, fmt.Errorf("the head of %s: %w", t.MergesInto(), err)
	}
	res := activityio.SyncResult{From: from, To: st.HeadSHA, Main: main, Base: st.MergeBase}
	if conflict != "" {
		res.Conflict, res.Branch = "main and "+t.Base+" conflict in "+conflict, kernel.MainBranch
		r.record(ctx, t.ID, cases.StepMergeConflict, map[string]any{"pr": pr, "commit": from, "refusal": res.Conflict})
		return res, nil
	}
	if res.Waits, err = mainWait(ctx, r.store, t); err != nil {
		return activityio.SyncResult{}, err
	}
	res.Waits = cmp.Or(res.Waits, waits)
	// Forgejo recomputes the merge base in the background: a stale one
	// costs an update that moves nothing
	if st.MergeBase != main && res.Waits == "" {
		fork, err := kernel.SplitRepo(st.HeadRepo)
		if err != nil {
			return activityio.SyncResult{}, activityio.TerminalError("pull request #%d's head repository %q: %v", pr, st.HeadRepo, err)
		}
		f, err := r.forkOwner(fork)
		if err != nil {
			return activityio.SyncResult{}, activityio.TerminalError("pull request #%d's head is on %s, %v: %s cannot be merged into it. Its author updates the branch from the pull request's page", pr, st.HeadRepo, err, t.MergesInto())
		}
		err = f.UpdatePullRequest(ctx, repo.Owner, repo.Name, pr)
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
		if res.Overlap, err = r.syncOverlap(ctx, t, repo, pr, res.Base, main); err != nil {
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
// maxOverlapNames names is not read, nor one that merges into a stage's branch,
// which no run of its own checks, nor one with a migration, whose name the
// checks hold against main's newest: every name counts as overlapping, so the
// head's checks run again.
func (r *flow) syncOverlap(ctx context.Context, t kernel.Task, repo kernel.Repo, pr int64, base, main string) ([]string, error) {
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
	if len(names) > maxOverlapNames || t.MergesInto() != kernel.MainBranch || len(r.cfg.Policy().Document.Risk.Classify(names).Migrations) > 0 {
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
	project, base, left, err := r.store.LeaveQueue(ctx, taskID)
	if err != nil || !left {
		return false, err
	}
	r.record(ctx, taskID, "queue_left", map[string]any{"project": project, "why": why})
	head, ok, err := r.store.QueueHead(ctx, project, base)
	if err != nil || !ok {
		return true, err
	}
	if err := r.cfg.Workflows.Signal(ctx, head, stepnames.SignalQueueTurn, activityio.TaskSignal{}); err != nil {
		// the heal pass signals a waiting head within the minute
		log.Printf("task %s: signal the queue's new head %s: %v", taskID, head, err)
	}
	return true, nil
}

// SignalQueueHeads wakes every queue head still waiting for its turn (a
// lost queue_turn); a head at its turn is not signalled, so its history
// takes no signal a minute through a long approval wait.
func SignalQueueHeads(ctx context.Context, store interface {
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
