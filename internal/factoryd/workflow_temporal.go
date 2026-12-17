package factoryd

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"

	"bytes"
	"sync"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// DeliveryRetention is how long a processed webhook delivery id is kept
// for redelivery dedupe.
const DeliveryRetention = 30 * 24 * time.Hour

// HealPass starts a workflow for every agent task not yet done or
// failed, except a queued card under the work bound: those start through
// the admission only, one pull per project below in filing order. Main runs it
// at boot and every minute. Starting is idempotent, so
// this heals an intake that stored its task row but failed to start the
// workflow, and a task whose workflow died (in review, or mid-completion)
// before finishing it. For a task waiting on Forgejo (in review or on a
// human) it also re-reads the pull request, issue and comments through
// in.Resync, so a webhook lost while factoryd was down still reaches the
// workflow, and takes in the agent and human issues no webhook turned
// into a task (in.ResyncIssues), and finishes the factory closes it did
// not confirm (in.HealFactoryCloses). It wakes every merge queue's head still
// waiting for its turn, so a lost queue_turn costs at most a pass. A
// project's chat task runs no workflow: the pass leaves it be, and
// neither restarts a merged card, whose workflow ended at its merge: the
// chain poller ends it. An open card whose last run completed (completed)
// gets a new run through Reopen, which Start would refuse: a reopen that
// moved the row but did not start the run.
//
// It also forgets webhook deliveries older than DeliveryRetention, sends
// the case signals no send delivered (ResendCaseSignals) and reconciles
// every project's cases (ReconcileCases). A card of a running kind that
// waits on a human with no live ask older than the repository's at_human
// bound gets its ask back (HealParkedAsk) through runner. An open report
// task whose card is gone is ended (endOrphanReport).
func HealPass(ctx context.Context, store Store, wf Workflows, in *Intake, completion *Completion, completed func(ctx context.Context, taskID string) (bool, error), runner *Runner) {
	// first, so an answer's own signal reaches its run before the comments
	// the resyncs send again: a run that took the comment first would take it
	// as a plain continue and lose the answer's action
	ResendCaseSignals(ctx, store, wf, time.Now())
	if err := store.PruneDeliveries(ctx, DeliveryRetention); err != nil {
		log.Printf("heal pass: prune deliveries: %s", MaskedErr(err))
	}
	if err := in.ResyncIssues(ctx); err != nil {
		log.Printf("heal pass: issues: %s", MaskedErr(err))
	}
	if err := in.HealFactoryCloses(ctx); err != nil {
		log.Printf("heal pass: factory closes: %s", MaskedErr(err))
	}
	// pulls are the projects with queued cards under the work bound: their
	// oldest queued cards start below, once per project, the sweep that
	// re-derives what a missed pull would have started
	pulls := map[string]bool{}
	for _, status := range []string{"queued", "waiting-deps", "running", "in-review", "waiting-agent", "waiting-human", "waiting-poster", "waiting-image", "closing"} {
		tasks, err := store.ListTasksByStatus(ctx, status)
		if err != nil {
			log.Printf("start open workflows: list %s: %s", status, MaskedErr(err))
			continue
		}
		for _, t := range tasks {
			if t.Kind == kernel.KindChat {
				continue
			}
			if t.Kind == "human" {
				// no workflow: only a close to take in
				if err := in.Resync(ctx, t); err != nil {
					log.Printf("heal pass: resync task %s: %s", t.ID, MaskedErr(err))
				}
				continue
			}
			// a report task whose card is gone ends here, and gets no run
			if kernel.IsReport(t) && t.Parent != "" {
				gone, err := CardGone(ctx, store, t)
				if err != nil {
					log.Printf("heal pass: the card of %s task %s: %s", t.Source, t.ID, MaskedErr(err))
					continue
				}
				if gone != "" {
					endOrphanReport(ctx, store, wf, in, completion, completed, t, gone)
					continue
				}
			}
			// a task no workflow can run (its repository is not owner/name)
			// is completed failed here like any failure (credentials
			// revoked, keys blocked, the label mirrored where the repository
			// allows), or it would be restarted every pass
			if _, err := kernel.SplitRepo(t.Repository); err != nil {
				log.Printf("heal pass: task %s failed: %s", t.ID, MaskedErr(err))
				if err := completion.Complete(ctx, t.ID, "failed", "failed", err.Error()); err != nil {
					log.Printf("heal pass: fail task %s: %s", t.ID, MaskedErr(err))
					continue
				}
				TaskEnded(ctx, in.Timeline, store, in.Forgejo, wf, t, "failed", err.Error())
				continue
			}
			if status == "queued" {
				if moved, err := in.humanLaneWithoutAgents(ctx, t); err != nil || moved {
					if err != nil {
						log.Printf("heal pass: task %s: %s", t.ID, MaskedErr(err))
					}
					continue
				}
			}
			if !ReopenCompleted(ctx, store, wf, completed, t) {
				if status == "queued" && !plans.IsUnbound(t) {
					pulls[t.Repository] = true
					if t.ResumedAt == nil {
						continue
					}
				}
				if err := wf.Start(ctx, t.ID); err != nil {
					log.Printf("start open workflows: task %s: %s", t.ID, MaskedErr(err))
					continue
				}
			}
			if status == "waiting-deps" || status == "in-review" || status == "waiting-human" || status == "waiting-poster" || status == "waiting-image" {
				if err := in.Resync(ctx, t); err != nil {
					log.Printf("heal pass: resync task %s: %s", t.ID, MaskedErr(err))
				}
			}
			if status == "waiting-human" {
				HealParkedAsk(ctx, store, runner, in.Policy, t)
			}
			if status == "waiting-deps" {
				HealDependencyWait(ctx, store, wf, t)
			}
		}
	}
	for repository := range pulls {
		PullQueued(ctx, store, wf, repository)
	}
	SignalQueueHeads(ctx, store, wf)
	HealBumpRuns(ctx, store, wf)
	EndStrayRuns(ctx, store, wf, in.Policy, time.Now())
	ReconcileCases(ctx, store, in.Projects)
}

// HealBumpRuns keeps the loop of each bump run in flight alive: its
// execution, which the run's activity named, is started again when it
// ended without ending the run, a failure or a termination of the
// workflow. The loop's activities are safe to run twice, so the new
// execution walks the cards the old one filed, by their IDs, and goes on.
// A loop that completed left no run in flight; one it left is ended
// failed, as no start reaches a completed ID.
func HealBumpRuns(ctx context.Context, store Store, wf Workflows) {
	runs, err := store.BumpRunsInFlight(ctx)
	if err != nil {
		log.Printf("heal pass: the bump runs in flight: %s", MaskedErr(err))
		return
	}
	for _, run := range runs {
		if run.LoopWorkflowID == "" {
			continue
		}
		status, err := wf.ExecutionStatus(ctx, run.LoopWorkflowID, run.LoopRunID)
		if err != nil {
			log.Printf("heal pass: routine %s/%s run %d: the status of its loop: %s", run.Project, run.Routine, run.Run, MaskedErr(err))
			continue
		}
		if status == ExecutionRunning {
			continue
		}
		in := activityio.RoutineRunInput{Project: run.Project, Routine: run.Routine, Trigger: run.Trigger, Due: run.Due}
		if status == ExecutionDone {
			// the workflow completed and ended its run: a row still in
			// flight is one it wrote nothing to
			if err := store.EndRoutineRun(ctx, run.Project, run.Routine, run.Run, "failed", "the loop's workflow completed without ending the run", run.TaskID, run.Issue, 0); err != nil {
				log.Printf("heal pass: routine %s/%s run %d: end the run its loop left: %s", run.Project, run.Routine, run.Run, MaskedErr(err))
			}
			continue
		}
		if err := wf.StartRoutineRun(ctx, in); err != nil {
			log.Printf("heal pass: routine %s/%s run %d: start the loop again: %s", run.Project, run.Routine, run.Run, MaskedErr(err))
			continue
		}
		log.Printf("heal pass: routine %s/%s run %d: its loop's workflow %s, started again", run.Project, run.Routine, run.Run, status)
	}
}

// HealParkedAsk gives card t its ask back when it waits on a human with
// none: the residue an answer row that named no action left when it ended
// a reply-alone ask, or an ask a lost write never opened. Any live case
// but a monitor flag, which sits beside the run and asks nothing, is the
// card's ask: a plan's question and confirmation and a merge approval
// included. A plan whose newest revision still waits on its questions
// gets their cases back from their own rows (restorePlanAsk). Else once
// the wait is older than the repository's at_human bound, healedTrip's
// no-case arm opens the stop the card asked last again as a case that
// names the case it asks again and climbs the rungs to its face, so the
// console's answer paths find an ask to press and the waiting run hears
// its answer.
func HealParkedAsk(ctx context.Context, store Store, r *Runner, tree func() policy.Tree, t kernel.Task) {
	if t.Kind == "human" || t.Kind == kernel.KindChat {
		return
	}
	if r == nil || tree == nil {
		return
	}
	open, err := store.OpenCasesOf(ctx, t.ID)
	if err != nil {
		log.Printf("heal pass: the live cases of task %s: %s", t.ID, MaskedErr(err))
		return
	}
	if slices.ContainsFunc(open, func(c cases.Case) bool { return c.Kind != casekinds.CaseMonitorFlag }) {
		return
	}
	if t.Track == policy.TrackPlan {
		restored, err := restorePlanAsk(ctx, store, r, t)
		if err != nil {
			log.Printf("heal pass: the plan questions of task %s: %s", t.ID, MaskedErr(err))
			return
		}
		if restored > 0 {
			log.Printf("heal pass: plan task %s waited on %d questions with no case: their cases are opened again", t.ID, restored)
			return
		}
	}
	since, err := asklessSince(ctx, store, t.ID)
	if err != nil {
		log.Printf("heal pass: the wait of task %s: %s", t.ID, MaskedErr(err))
		return
	}
	if time.Since(since) <= tree().WaitsOf(t.Repository).AtHuman {
		return
	}
	if _, err := r.healedTrip(ctx, t, cases.TripInput{TaskID: t.ID, Reason: AsklessReason, Again: AgainAskless}, ""); err != nil {
		log.Printf("heal pass: re-ask task %s: %s", t.ID, MaskedErr(err))
		return
	}
	log.Printf("heal pass: task %s waited on a human with no ask since %s: the ask is opened again", t.ID, since.UTC().Format(time.RFC3339))
}

// restorePlanAsk writes the question_asked row of each unanswered question
// of plan t's newest revision again, while no replan stands at that
// revision and the plan's request waits for answers: each case opens from
// its row with the key its answer finds it by, so the waiting run takes
// the answer. It tells how many it wrote.
func restorePlanAsk(ctx context.Context, store Store, r *Runner, t kernel.Task) (int, error) {
	rev, ok, err := store.PlanRevision(ctx, t.ID, 0)
	if err != nil || !ok {
		return 0, err
	}
	if open, err := store.OpenPlanQuestions(ctx, t.ID, rev.Revision); err != nil || open == 0 {
		return 0, err
	}
	step, pending, err := r.pendingReplan(ctx, t)
	if err != nil || pending && step.Revision >= rev.Revision {
		return 0, err
	}
	switch _, err := pendingPlan(ctx, store, t.ID); {
	case errors.Is(err, ErrNoPlanWaiting):
		return 0, nil // nothing would take an answer
	case err != nil:
		return 0, err
	}
	qs, err := store.PlanQuestions(ctx, t.ID, rev.Revision)
	if err != nil {
		return 0, err
	}
	n := 0
	for i, q := range qs {
		if q.Answered() {
			continue
		}
		if err := r.timeline.WriteRow(ctx, t.ID, kernel.EventQuestionAsked, kernel.FactoryDecider, kernel.ViaFactoryd, PlanAskRow(q, rev.Revision, i+1)); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// asklessSince is when card taskID's wait with no live ask began: the
// latest end of an ended case that is not a monitor flag, else the time of
// its last ask's face, else the zero time — no ask ever stood, so the wait
// is as old as the card.
func asklessSince(ctx context.Context, store Store, taskID string) (time.Time, error) {
	cases, err := store.CasesOf(ctx, taskID)
	if err != nil {
		return time.Time{}, err
	}
	var since time.Time
	for _, c := range cases {
		if c.Kind != casekinds.CaseMonitorFlag && c.ResolvedAt != nil && c.ResolvedAt.After(since) {
			since = *c.ResolvedAt
		}
	}
	if !since.IsZero() {
		return since, nil
	}
	asks, err := store.AskAnchors(ctx, taskID)
	if err != nil {
		return time.Time{}, err
	}
	if len(asks) > 0 {
		return asks[len(asks)-1].Asked, nil
	}
	return time.Time{}, nil
}

// EndStrayRuns terminates the run of every card that has been final for
// longer than its project's run_quiet wait: one list of the running
// workflows, read against the cards. A run still finishing its card's end
// is inside the bound and left be.
func EndStrayRuns(ctx context.Context, store Store, wf Workflows, tree func() policy.Tree, now time.Time) {
	scrub := redact.New()
	runs, err := wf.RunningRuns(ctx)
	if err != nil {
		log.Printf("heal pass: running workflows: %s", scrub.String(err.Error()))
		return
	}
	for _, run := range runs {
		id := run.TaskID
		t, ok, err := store.Task(ctx, id)
		if err != nil || !ok || !kernel.Final(t.Status) || t.FinishedAt == nil {
			if err != nil {
				log.Printf("heal pass: task %s: %s", id, scrub.String(err.Error()))
			}
			continue
		}
		bound := policy.DefaultWaits.RunQuiet
		if tree != nil {
			bound = tree().WaitsOf(t.Repository).RunQuiet
		}
		if now.Sub(*t.FinishedAt) <= bound {
			continue
		}
		reason := "the card ended " + t.FinishedAt.UTC().Format(time.RFC3339) + "; its run outlived it"
		if err := wf.Terminate(ctx, id, run.RunID, reason); err != nil {
			log.Printf("heal pass: end the run of task %s: %s", id, scrub.String(err.Error()))
			continue
		}
		log.Printf("heal pass: task %s: %s", id, scrub.String(reason))
	}
}

// endOrphanReport ends report task c, whose card is gone for reason: no
// report runs for a card that is gone. The heal pass ends the row itself,
// closed for that reason, whatever became of c's run, so a run that
// completed, died or never started leaves no open row; a card that lives
// again reads the reason and runs the report again (openReport). A run
// that did not complete gets the factory's own close, issue_closed, which
// a report task takes in any wait, a provider limit's hold too: it stops,
// and its finish finds the row ended. The end is read from the rows in
// every heal pass, so no crash at a card's end and no stopped activity
// loses it. A failure is logged and the next pass tries again.
func endOrphanReport(ctx context.Context, store Store, wf Workflows, in *Intake, completion *Completion, completed func(context.Context, string) (bool, error), c kernel.Task, reason string) {
	done, err := completed(ctx, c.ID)
	if err != nil {
		log.Printf("heal pass: %s task %s: its run: %s", c.Source, c.ID, MaskedErr(err))
		return
	}
	if err := completion.Complete(ctx, c.ID, "closed", "closed", reason); err != nil {
		log.Printf("heal pass: end %s task %s (%s): %s", c.Source, c.ID, reason, MaskedErr(err))
		return
	}
	TaskEnded(ctx, in.Timeline, store, in.Forgejo, wf, c, "closed", reason)
	if done {
		return
	}
	if err := wf.Signal(ctx, c.ID, stepnames.SignalIssueClosed, activityio.TaskSignal{Author: kernel.FactoryDecider}); err != nil {
		log.Printf("heal pass: stop the run of %s task %s (%s): %s", c.Source, c.ID, reason, MaskedErr(err))
	}
}

// ReopenCompleted starts a new run of open card t when its last run
// completed, and tells whether that run completed: Start would refuse it.
// The row is read again after the check, since a run that just ended its
// card leaves it final or merged: a card that moved is left to the next
// pass.
func ReopenCompleted(ctx context.Context, store Store, wf Workflows, completed func(context.Context, string) (bool, error), t kernel.Task) bool {
	done, err := completed(ctx, t.ID)
	if err != nil {
		log.Printf("heal pass: task %s: its run: %s", t.ID, MaskedErr(err))
		return false
	}
	if !done {
		return false
	}
	now, ok, err := store.Task(ctx, t.ID)
	switch {
	case err != nil:
		log.Printf("heal pass: task %s: %s", t.ID, MaskedErr(err))
	case ok && now.Status == t.Status:
		if err := wf.Reopen(ctx, t.ID, "", activityio.TaskSignal{}); err != nil {
			log.Printf("heal pass: reopen task %s: %s", t.ID, MaskedErr(err))
		}
	}
	return true
}

// StaleWindow is how long a live card may stay quiet — no event, no
// timeline step — before the console's ring wears it and the stale sweep
// acts on it.
const StaleWindow = 30 * time.Minute

// StaleCards is what the stale sweep reads: the cards of its statuses and
// their newest events.
type StaleCards interface {
	ListTasksByStatus(ctx context.Context, status string) ([]kernel.Task, error)
	NewestTaskEvents(ctx context.Context, tasks []string) (map[string]kernel.Event, error)
}

// StaleSweep restarts the dead runs among the cards the console's ring
// names. A card of a live status (running, waiting-deps, waiting-poster,
// never the queue, whose wait owes no work) quiet for the stale window,
// whose workflow Temporal reports dead, is nudged: SignalWithStart starts
// the workflow again. One still quiet a window after its nudge is nudged
// again. The sweep asks no human. The monitor faces a quiet running card
// with its run_quiet flag and a waiting-deps card with its dependency
// bound. A waiting-poster card has no wait the monitor owns: the poster's
// reply reaches its run by SignalWithStart, this sweep's restart heals a
// dead run, and the board's stale ring shows it. A card whose workflow
// runs is never nudged, in any state, since a quiet wait is by design.
// objects holds the timelines whose newest step counts as the card's
// work. nudged is the sweep's memory of its signals (task id to when),
// owned by the caller's pass. A card that reports again is forgotten, and
// so is one the sweep no longer lists, once every list was read.
func StaleSweep(ctx context.Context, store StaleCards, wf Workflows, objects objects.ObjectStore, alive func(ctx context.Context, taskID string) (bool, error), nudged map[string]time.Time) {
	listed, complete := map[string]bool{}, true
	for _, status := range []string{"running", "waiting-deps", "waiting-poster"} {
		tasks, err := store.ListTasksByStatus(ctx, status)
		if err != nil {
			log.Printf("stale sweep: list %s: %s", status, MaskedErr(err))
			complete = false
			continue
		}
		ids := make([]string, 0, len(tasks))
		for _, t := range tasks {
			ids = append(ids, t.ID)
			listed[t.ID] = true
		}
		newest, err := store.NewestTaskEvents(ctx, ids)
		if err != nil {
			log.Printf("stale sweep: newest events of %s: %s", status, MaskedErr(err))
			newest = map[string]kernel.Event{}
		}
		for _, t := range tasks {
			if t.Kind == kernel.KindChat || t.Kind == "human" {
				continue
			}
			at := t.CreatedAt
			if e, ok := newest[t.ID]; ok && e.At.After(at) {
				at = e.At
			}
			if stepAt := newestStepAt(ctx, objects, t.ID); stepAt.After(at) {
				at = stepAt
			}
			quiet := time.Since(at)
			if quiet >= StaleWindow {
				up, err := alive(ctx, t.ID)
				if err != nil {
					log.Printf("stale sweep: is the workflow of task %s alive: %s", t.ID, MaskedErr(err))
					continue
				}
				if up {
					delete(nudged, t.ID)
					continue
				}
			}
			nudge, ok := nudged[t.ID]
			switch {
			case quiet < StaleWindow:
				// it reported: the ring comes off and the memory with it
				delete(nudged, t.ID)
			case ok && time.Since(nudge) < StaleWindow:
				// the nudge's grace: the workflow has a window to answer
			default:
				sig := activityio.TaskSignal{Author: kernel.FactoryDecider, Body: fmt.Sprintf("quiet for %s while %s", staleDuration(quiet), staleState(t.Status))}
				if err := wf.Signal(ctx, t.ID, stepnames.SignalStaleNudge, sig); err != nil {
					log.Printf("stale sweep: nudge task %s: %s", t.ID, MaskedErr(err))
					continue
				}
				nudged[t.ID] = time.Now()
			}
		}
	}
	if complete {
		maps.DeleteFunc(nudged, func(id string, _ time.Time) bool { return !listed[id] })
	}
}

// staleState is the sweep's words for how a card of status spends its
// wait.
func staleState(status string) string {
	switch status {
	case "waiting-deps":
		return "waiting on its dependencies"
	case "waiting-poster":
		return "waiting on the issue's author"
	}
	return "running"
}

// staleDuration is a quiet span in the ring's words.
func staleDuration(d time.Duration) string {
	m := int(d.Minutes())
	if m < 60 {
		return fmt.Sprintf("%d min", m)
	}
	return fmt.Sprintf("%d h %d min", m/60, m%60)
}

// newestStepAt is taskID's newest timeline step's time, the card's own
// work as the sweep reads it; an unreadable timeline, or one whose lines
// carry no time, leaves the zero time.
func newestStepAt(ctx context.Context, objects objects.ObjectStore, taskID string) time.Time {
	if objects == nil {
		return time.Time{}
	}
	body, err := objects.Get(ctx, "sessions/"+taskID+"/timeline.jsonl")
	if err != nil {
		log.Printf("stale sweep: timeline of %s: %s", taskID, MaskedErr(err))
		return time.Time{}
	}
	return newestLine(body, "").Time
}

// allDoneMu holds TaskEnded's check and record of all_children_done
// together: the last two cards ending side by side both find every card
// done (one factoryd replica).
var allDoneMu sync.Mutex

// CardGone tells why report task c's card is gone, "" while it is not:
// closed, or failed for a screening, whose gate belongs to the card's
// run. A failed plan keeps its prover, which a replan of the
// plan takes up again, and a done plan's prover still writes its proofs.
func CardGone(ctx context.Context, store Store, c kernel.Task) (string, error) {
	parent, ok, err := store.Task(ctx, c.Parent)
	switch {
	case err != nil:
		return "", err
	case !ok:
		return ReasonCardGone + c.Parent + " is not there", nil
	case parent.Status == "closed" || parent.Status == "failed" && c.Source != kernel.SourceProver:
		return ReasonCardGone + cases.ShownName(parent) + " ended " + parent.Status, nil
	}
	return "", nil
}

// TaskEnded records task t's end in state final, with why when one is
// told (a failure's reason as its issue comment carries it, which its
// poke tells), and on each card a hold keeps until t that a failed or
// closed t strands, ends the run of a routine's card and wakes the cards
// waiting on it (wf nil wakes none). When t is the last of a plan's cards
// to turn done, a card cut into a successor done through it, and the
// plan's newest revision leaves no part to a later round, the plan records
// all_children_done and its issue says so.
func TaskEnded(ctx context.Context, tl *Timeline, store Store, forgejo *forge.Forgejo, wf Workflows, t kernel.Task, final, why string) {
	detail := map[string]any{"state": final}
	if why != "" {
		detail["reason"] = why
	}
	tl.RecordEvent(ctx, t.ID, kernel.EventTaskEnded, detail)
	if final == "failed" || final == "closed" {
		strandedHolds(ctx, tl, store, t, final)
	}
	if t.Source == kernel.SourceRoutine {
		endRoutineRun(ctx, store, t, final)
	}
	signalDependents(ctx, store, wf, t.ID)
	// the freed slot goes to the oldest queued card of the same project
	PullQueued(ctx, store, wf, t.Repository)
	if !kernel.IsPlanCard(t) || final != "done" {
		return
	}
	allDoneMu.Lock()
	defer allDoneMu.Unlock()
	if tl != nil {
		if b, err := tl.Objects.Get(ctx, "sessions/"+t.Parent+"/timeline.jsonl"); err != nil || bytes.Contains(b, []byte(`"event":"`+kernel.EventAllChildrenDone+`"`)) {
			if err != nil {
				log.Printf("task %s: timeline of plan %s: %v", t.ID, t.Parent, err)
			}
			return
		}
	}
	cards, err := PlanWaits(ctx, store, t.Parent)
	if err != nil {
		log.Printf("task %s: the cards of plan %s: %v", t.ID, t.Parent, err)
		return
	}
	if len(cards) == 0 || slices.ContainsFunc(cards, func(c kernel.Task) bool { return c.Status != "done" }) {
		return
	}
	switch later, err := LeavesRounds(ctx, store, t.Parent); {
	case err != nil:
		log.Printf("task %s: the newest revision of plan %s: %v", t.ID, t.Parent, err)
		return
	case later:
		return
	}
	tl.RecordEvent(ctx, t.Parent, kernel.EventAllChildrenDone, map[string]any{"cards": len(cards)})
	plan, ok, err := store.Task(ctx, t.Parent)
	if err != nil || !ok || plan.IssueNumber == 0 {
		log.Printf("task %s: plan %s has no issue to tell (%v)", t.ID, t.Parent, err)
		return
	}
	repo, err := kernel.SplitRepo(plan.Repository)
	if err == nil {
		_, err = forgejo.CreateIssueComment(ctx, repo.Owner, repo.Name, plan.IssueNumber, fmt.Sprintf("All %d cards of this plan are done.", len(cards)))
	}
	if err != nil {
		log.Printf("task %s: comment all_children_done on plan %s: %v", t.ID, t.Parent, err)
	}
}

// endRoutineRun ends the run that filed routine card t, which ended in
// state final: the state is the run's outcome, the card's spend its cost.
// A failure is logged, as TaskEnded's are.
func endRoutineRun(ctx context.Context, store Store, t kernel.Task, final string) {
	run, ok, err := store.RoutineRunOfTask(ctx, t.ID)
	if err == nil && ok {
		err = store.EndRoutineRun(ctx, run.Project, run.Routine, run.Run, final, run.Note, t.ID, t.IssueNumber, t.SpentEUR)
	}
	if err != nil {
		log.Printf("task %s: the run of its routine: %v", t.ID, err)
	}
}

// ResendCaseSignals sends each case signal still pending caseSignalWait
// after it was written again (a send that failed, or one factoryd's exit cut
// off), and ends it once a send delivers it, or its card's run is over, or a
// send no retry cures fails it once it failed caseSignalTries times. A run
// takes a second copy of either signal as a no-op.
func ResendCaseSignals(ctx context.Context, store Store, wf Workflows, now time.Time) {
	rows, err := store.PendingCaseSignals(ctx, now.Add(-CaseSignalWait), caseSignalBatch)
	if err != nil {
		log.Printf("heal pass: pending case signals: %s", MaskedErr(err))
		return
	}
	scrub := redact.New()
	for _, p := range rows {
		done := kernel.Final(p.Status) || p.Kind == "human"
		if !done {
			err := wf.Signal(ctx, p.TaskID, p.Name, p.Signal)
			done = err == nil
			switch {
			case err == nil:
			case !retryableSignal(err) && p.Tries+1 >= CaseSignalTries:
				log.Printf("heal pass: case %d's %s to task %s: no send delivered it in %d tries, it ends: %s", p.CaseID, p.Name, p.TaskID, p.Tries+1,
					scrub.String(err.Error()))
				done = true
			case p.Tries%CaseSignalLogEvery == 0:
				log.Printf("heal pass: case %d's %s to task %s failed %d times, now: %s", p.CaseID, p.Name, p.TaskID, p.Tries+1, scrub.String(err.Error()))
			}
		}
		if err := store.SettleCaseSignal(ctx, p.CaseID, p.Name, done); err != nil {
			log.Printf("heal pass: case %d's %s: %s", p.CaseID, p.Name, MaskedErr(err))
		}
	}
}

// ReconcileCases runs the store's ReconcileCases on every project's repository and
// logs what it changed.
func ReconcileCases(ctx context.Context, store Store, projects interface {
	Projects(ctx context.Context) ([]kernel.Project, error)
}) {
	if projects == nil {
		return
	}
	ps, err := projects.Projects(ctx)
	if err != nil {
		log.Printf("heal pass: cases: projects: %s", MaskedErr(err))
		return
	}
	for _, p := range ps {
		if p.Repository == "" {
			continue
		}
		r, err := store.ReconcileCases(ctx, p.Repository)
		if err != nil {
			log.Printf("heal pass: cases of %s: %s", p.Repository, MaskedErr(err))
			continue
		}
		if r != (CaseHealReport{}) {
			log.Printf("heal pass: cases of %s: %d withdrawn, %d resolved, %d moved on, %d opened, %d merge requests of ended cards denied",
				p.Repository, r.Withdrawn, r.Resolved, r.Moved, r.Opened, r.Denied)
		}
	}
}

// HealDependencyWait signals dep_ended to waiting card t when its wait
// would end: every dependency done, or one ended closed, and no hold
// keeps it but one its release card ended.
func HealDependencyWait(ctx context.Context, store Store, wf Workflows, t kernel.Task) {
	if t.Held() {
		v, err := holdView(ctx, store, t)
		if err != nil {
			log.Printf("heal pass: the hold of %s: %s", t.ID, MaskedErr(err))
		}
		if err != nil || !v.Released {
			return
		}
	}
	deps, err := store.OpenDependencies(ctx, t.ID)
	if err != nil {
		log.Printf("heal pass: dependencies of %s: %s", t.ID, MaskedErr(err))
		return
	}
	if len(deps) > 0 && ended(deps) == nil {
		return
	}
	if err := wf.Signal(ctx, t.ID, plans.SignalDepEnded, activityio.TaskSignal{}); err != nil {
		log.Printf("heal pass: signal %s to %s: %s", plans.SignalDepEnded, t.ID, MaskedErr(err))
	}
}
