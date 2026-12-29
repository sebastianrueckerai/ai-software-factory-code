package intake

import (
	"context"
	"log"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// DeliveryRetention is how long a processed webhook delivery id is kept
// for redelivery dedupe.
const DeliveryRetention = 30 * 24 * time.Hour

// HealPass starts a workflow for every agent task not yet done or
// failed, except a queued card under the work bound: those start through
// the admission only, one pull of the queue's line below. Main runs it
// at boot and every minute. Starting is idempotent, so
// this heals an intake that stored its task row but failed to start the
// workflow, and a task whose workflow died (in review, or mid-completion)
// before finishing it. For a task that can take words from Forgejo, a
// queued and a running one among them, it also re-reads the pull request,
// issue and comments through in.Resync (a queued or running one only when they
// changed, in.ResyncChanged), so a webhook lost while factoryd was down still
// reaches the workflow, and takes in the agent and human issues no webhook turned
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
// bound gets its ask back (HealParkedAsk) through runner, and one in review
// at its approval whose merge request was withdrawn with none after it is
// asked again (HealWithdrawnAsk). An open report
// task whose card is gone is ended (endOrphanReport).
func HealPass(ctx context.Context, store factoryd.CaseHealStore, wf factoryd.Workflows, in *Intake, completion *factoryd.Completion, completed func(ctx context.Context, taskID string) (bool, error), runner *factoryd.Runner) {
	// first, so an answer's own signal reaches its run before the comments
	// the resyncs send again: a run that took the comment first would take it
	// as a plain continue and lose the answer's action
	factoryd.ResendCaseSignals(ctx, store, wf, time.Now())
	if err := store.PruneDeliveries(ctx, DeliveryRetention); err != nil {
		log.Printf("heal pass: prune deliveries: %s", factoryd.MaskedErr(err))
	}
	if err := in.ResyncIssues(ctx); err != nil {
		log.Printf("heal pass: issues: %s", factoryd.MaskedErr(err))
	}
	if err := in.HealFactoryCloses(ctx); err != nil {
		log.Printf("heal pass: factory closes: %s", factoryd.MaskedErr(err))
	}
	// pull is whether a card waits queued under the work bound: the queue's
	// line is pulled below, once, the sweep that re-derives what a missed
	// pull would have started
	pull := false
	resync := func(t kernel.Task) {
		read := in.Resync
		if t.Kind != "human" && (t.Status == "queued" || t.Status == "running") {
			read = in.ResyncChanged
		}
		if err := read(ctx, t); err != nil {
			log.Printf("heal pass: resync task %s: %s", t.ID, factoryd.MaskedErr(err))
		}
	}
	for _, status := range []string{"queued", "waiting-deps", "running", "in-review", "waiting-agent", "waiting-human", "waiting-poster", "waiting-image", "closing"} {
		tasks, err := store.ListTasksByStatus(ctx, status)
		if err != nil {
			log.Printf("start open workflows: list %s: %s", status, factoryd.MaskedErr(err))
			continue
		}
		for _, t := range tasks {
			if t.Kind == kernel.KindChat {
				continue
			}
			if t.Kind == "human" {
				// no workflow: only a close to take in
				resync(t)
				continue
			}
			// a report task whose card is gone ends here, and gets no run
			if kernel.IsReport(t) && t.Parent != "" {
				gone, err := factoryd.CardGone(ctx, store, t)
				if err != nil {
					log.Printf("heal pass: the card of %s task %s: %s", t.Source, t.ID, factoryd.MaskedErr(err))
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
				log.Printf("heal pass: task %s failed: %s", t.ID, factoryd.MaskedErr(err))
				if err := completion.Complete(ctx, t.ID, "failed", "failed", err.Error()); err != nil {
					log.Printf("heal pass: fail task %s: %s", t.ID, factoryd.MaskedErr(err))
					continue
				}
				factoryd.TaskEnded(ctx, in.Timeline, store, in.Forgejo, wf, t, "failed", err.Error())
				continue
			}
			if status == "queued" {
				if moved, err := in.humanLaneWithoutAgents(ctx, t); err != nil || moved {
					if err != nil {
						log.Printf("heal pass: task %s: %s", t.ID, factoryd.MaskedErr(err))
					}
					continue
				}
			}
			if !factoryd.ReopenCompleted(ctx, store, wf, completed, t) {
				if status == "queued" && !plans.IsUnbound(t) {
					pull = true
					if t.ResumedAt == nil {
						resync(t)
						continue
					}
				}
				if err := wf.Start(ctx, t.ID); err != nil {
					log.Printf("start open workflows: task %s: %s", t.ID, factoryd.MaskedErr(err))
					continue
				}
			}
			if status != "waiting-agent" && status != "closing" {
				resync(t)
			}
			if status == "in-review" {
				factoryd.HealWithdrawnAsk(ctx, store, wf, t)
			}
			if status == "waiting-human" {
				factoryd.HealParkedAsk(ctx, store, runner, in.Policy, t)
			}
			if status == "waiting-deps" {
				factoryd.HealDependencyWait(ctx, store, wf, t)
			}
		}
	}
	if pull {
		factoryd.PullQueued(ctx, store, wf)
	}
	factoryd.SignalQueueHeads(ctx, store, wf)
	factoryd.EndStrayRuns(ctx, store, wf, in.Policy, time.Now())
	factoryd.ReconcileCases(ctx, store, in.Projects)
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
func endOrphanReport(ctx context.Context, store factoryd.Store, wf factoryd.Workflows, in *Intake, completion *factoryd.Completion, completed func(context.Context, string) (bool, error), c kernel.Task, reason string) {
	done, err := completed(ctx, c.ID)
	if err != nil {
		log.Printf("heal pass: %s task %s: its run: %s", c.Source, c.ID, factoryd.MaskedErr(err))
		return
	}
	if err := completion.Complete(ctx, c.ID, "closed", "closed", reason); err != nil {
		log.Printf("heal pass: end %s task %s (%s): %s", c.Source, c.ID, reason, factoryd.MaskedErr(err))
		return
	}
	factoryd.TaskEnded(ctx, in.Timeline, store, in.Forgejo, wf, c, "closed", reason)
	if done {
		return
	}
	if err := wf.Signal(ctx, c.ID, stepnames.SignalIssueClosed, activityio.TaskSignal{Author: kernel.FactoryDecider}); err != nil {
		log.Printf("heal pass: stop the run of %s task %s (%s): %s", c.Source, c.ID, reason, factoryd.MaskedErr(err))
	}
}
