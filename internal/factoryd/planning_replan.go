package factoryd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sanitize"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// stepOffMainFailed ends a replan whose revert could not start.
const stepOffMainFailed = "off_main_failed"

// replanClosers are the steps that end a pending replan.
var replanClosers = []string{"replanned", "to_plan_refused", stepOffMainFailed}

// replanRuns are the statuses of a plan whose replan runs.
var replanRuns = []string{"queued", "running", "waiting-human"}

// pendingReplan is the last replan step on p's timeline while neither
// closer follows it; a plan with no timeline has none.
func (r *planning) pendingReplan(ctx context.Context, p kernel.Task) (plans.ReplanStep, bool, error) {
	tl, err := r.timeline.Objects.Get(ctx, "sessions/"+p.ID+"/timeline.jsonl")
	if errors.Is(err, kernel.ErrNotFound) {
		return plans.ReplanStep{}, false, nil
	}
	if err != nil {
		return plans.ReplanStep{}, false, fmt.Errorf("the timeline of %s: %w", p.ID, err)
	}
	return pendingIn(tl, p.ID)
}

// pendingIn is pendingReplan of plan id's timeline tl. Its Stops hold
// those of each group revert's end since: an off-main revert's end stops
// the cards that started while it ran too.
func pendingIn(tl []byte, id string) (plans.ReplanStep, bool, error) {
	line := openStep(tl, plans.StepReplan, replanClosers...)
	if line == nil {
		return plans.ReplanStep{}, false, nil
	}
	var step plans.ReplanStep
	if err := json.Unmarshal(line, &step); err != nil {
		return plans.ReplanStep{}, false, fmt.Errorf("the replan step of %s: %w", id, err)
	}
	for l := range bytes.SplitSeq(tl[bytes.LastIndex(tl, line)+len(line):], []byte("\n")) {
		var end struct {
			Step  string   `json:"step"`
			Stops []string `json:"stops"`
		}
		if json.Unmarshal(l, &end) != nil || end.Step != stepGroupReverted && end.Step != stepGroupRevertEnded {
			continue
		}
		for _, k := range end.Stops {
			if !slices.Contains(step.Stops, k) {
				step.Stops = append(step.Stops, k)
			}
		}
	}
	return step, true, nil
}

// revertWaits tells whether pending replan step of plan timeline tl waits
// for its revert: it has off_main, and no group revert ended since.
func revertWaits(tl []byte, step plans.ReplanStep, pending bool) bool {
	return pending && step.OffMain && openStep(tl, plans.StepReplan, stepGroupReverted, stepGroupRevertEnded) != nil
}

// fundPlanner tops card id up to the default card budget left for the
// planner's session; a card with that much left gets nothing. It reads
// the row itself: a caller's copy may predate another replan's funding.
func (r *planning) fundPlanner(ctx context.Context, id string) error {
	t, _, err := r.Task(ctx, id)
	if err != nil {
		return err
	}
	v := r.cfg.Policy()
	_, project, _ := v.ProjectOf(t.Repository)
	short := kernel.Cents(policy.CardBudget(v.Document.Budget, project.Budget, policy.TrackPlan, 0)) - (kernel.Cents(t.BudgetEUR) - kernel.Cents(t.EnforcedSpent()))
	if short <= 0 {
		return nil
	}
	_, _, err = r.store.FundCard(ctx, t.ID, float64(short)/100, 0, kernel.Event{Repository: t.Repository, TaskID: t.ID, IssueNumber: t.IssueNumber,
		Kind: kernel.EventCardFunded, Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: map[string]any{"reason": "the planner's session"}})
	return err
}

// planReplannable says plan p may go back to its planner: done, or failed
// with a revision stored (a replan whose planner failed leaves its cards
// on the board), and not closed; closed tells such a plan whose criteria
// closed it.
func (r *planning) planReplannable(ctx context.Context, p kernel.Task) (replannable, closed bool, err error) {
	switch p.Status {
	case "done":
	case "failed":
		if _, ok, err := r.store.PlanRevision(ctx, p.ID, 0); err != nil || !ok {
			return false, false, err
		}
	default:
		return false, false, nil
	}
	_, closed, err = r.store.PlanClosed(ctx, p.ID)
	return !closed, closed, err
}

// reopenFrom are the statuses reopenPlan moves a plan from.
var reopenFrom = []string{"done", "failed", "queued"}

// reopenPlan sends plan p back to its planner: queued with its counters at
// zero, money for a session, its issue open and labelled queued, and a
// new run of its workflow. Each step is safe to repeat.
func (r *planning) reopenPlan(ctx context.Context, p kernel.Task) error {
	return r.requeuePlan(ctx, p, true)
}

// requeuePlan is reopenPlan; without openIssue it leaves p's issue as it
// is, as a stage's start does: it never opens an issue a person closed.
func (r *planning) requeuePlan(ctx context.Context, p kernel.Task, openIssue bool) error {
	if err := r.store.TransitionTask(ctx, p.ID, reopenFrom, "queued"); err != nil {
		return err
	}
	if err := r.store.ResetTaskUsage(ctx, p.ID); err != nil {
		return err
	}
	if err := r.fundPlanner(ctx, p.ID); err != nil {
		return err
	}
	if openIssue {
		if err := r.reopenIssue(ctx, p); err != nil {
			return err
		}
	}
	forge.MirrorTaskState(ctx, r.forgejo, p, "queued")
	return r.cfg.Workflows.Reopen(ctx, p.ID, "", activityio.TaskSignal{})
}

// reopenIssue opens card t's issue again when it is closed.
func (r *planning) reopenIssue(ctx context.Context, t kernel.Task) error {
	if t.IssueNumber == 0 {
		return nil
	}
	repo, err := kernel.SplitRepo(t.Repository)
	if err != nil {
		return activityio.TerminalError("%v", err)
	}
	closed, err := r.forgejo.IssueClosed(ctx, repo.Owner, repo.Name, t.IssueNumber)
	if err != nil || !closed {
		return err
	}
	return r.forgejo.ReopenIssue(ctx, repo.Owner, repo.Name, t.IssueNumber)
}

// goOnWith is what a refusal tells card k's human to do: a failed card has no
// run to answer, so it is retried on the board or closed.
func goOnWith(k kernel.Task) string {
	if k.Status == "failed" {
		return "retry the card on the board, or close it."
	}
	return "answer to go on with the card, or close it."
}

// ReplanChild sends the work of plan card childID (Task.PlanCard), cut at
// its session, back to its plan's planner: the plan's cards that wait on
// the child wait on the plan, and the plan replans, or its running replan
// takes the child in. A child still open ends with its plan once that closed;
// any other plan that can take no replan refuses, and nothing
// is recorded or moved. Safe to repeat: the join of a queued plan reopens
// it again, so a reopen that failed before its run started is healed.
func (r *planning) ReplanChild(ctx context.Context, childID, work string) (plans.ReplanChildResult, error) {
	k, _, err := r.Task(ctx, childID)
	if err != nil {
		return plans.ReplanChildResult{}, err
	}
	if !kernel.IsPlanCard(k) {
		return plans.ReplanChildResult{}, activityio.TerminalError("task %s belongs to no plan", childID)
	}
	p, _, err := r.Task(ctx, k.Parent)
	if err != nil {
		return plans.ReplanChildResult{}, err
	}
	work = sanitize.Inbound(work)
	// a card the newest revision drops stops for that revision, whose
	// plan may have ended since: it closes, and no second stage follows
	if newest, n, err := r.planAt(ctx, p.ID, 0); err != nil {
		return plans.ReplanChildResult{}, err
	} else if newest != nil {
		if drop, err := r.dropped(ctx, p.ID, k, *newest, map[int]*plans.Plan{}); err != nil {
			return plans.ReplanChildResult{}, err
		} else if drop {
			if _, err := r.timeline.AppendOnce(ctx, k.ID, "replan_stop", map[string]any{"work": work}); err != nil {
				return plans.ReplanChildResult{}, fmt.Errorf("record replan_stop: %w", err)
			}
			if err := r.moveDependents(ctx, k, p); err != nil {
				return plans.ReplanChildResult{}, err
			}
			return plans.ReplanChildResult{Reason: droppedReason(n)}, nil
		}
	}
	if over, err := planOver(ctx, r.store, p); err != nil {
		return plans.ReplanChildResult{}, err
	} else if over && Stoppable(k) {
		return plans.ReplanChildResult{Reason: planClosedReason(p)}, nil
	}
	replannable, closed, err := r.planReplannable(ctx, p)
	if err != nil {
		return plans.ReplanChildResult{}, err
	}
	if !replannable && !slices.Contains(replanRuns, p.Status) {
		status := p.Status
		if closed {
			status = "closed"
		}
		refusal := fmt.Sprintf("Plan #%d is %s, so this card's work cannot go back to its planner: %s",
			p.IssueNumber, status, goOnWith(k))
		gated, err := r.gateChildRefusal(ctx, k, p, refusal)
		if err != nil {
			return plans.ReplanChildResult{}, err
		}
		return plans.ReplanChildResult{Refused: gated}, nil
	}
	switch wait, err := r.revertCard(ctx, p); {
	case err != nil:
		return plans.ReplanChildResult{}, err
	case wait != "":
		return plans.ReplanChildResult{Refused: wait}, nil
	}
	_, newestRev, err := r.planAt(ctx, p.ID, 0)
	if err != nil {
		return plans.ReplanChildResult{}, err
	}
	tl, err := r.timeline.Objects.Get(ctx, "sessions/"+p.ID+"/timeline.jsonl")
	if err != nil {
		return plans.ReplanChildResult{}, fmt.Errorf("the timeline of %s: %w", p.ID, err)
	}
	step, pending, err := pendingIn(tl, p.ID)
	if err != nil {
		return plans.ReplanChildResult{}, err
	}
	if replannable && revertWaits(tl, step, pending) {
		return plans.ReplanChildResult{Refused: fmt.Sprintf("Plan #%d's merged cards are coming off main, so this card's work cannot go back to its planner until the revert ends: %s",
			p.IssueNumber, goOnWith(k))}, nil
	}
	// the replan whose step names this card a stop reopened the plan and
	// asked this session to stop: its stop is decided there, and the plan
	// waits for it
	trigger := false
	if !pending || !slices.Contains(step.Stops, k.ID) {
		spared, refused, err := r.gateSpared(ctx, k, p)
		switch {
		case err != nil:
			return plans.ReplanChildResult{}, err
		case refused != "":
			return plans.ReplanChildResult{Refused: refused}, nil
		}
		trigger = spared
	}
	if trigger && (!pending || newestRev <= step.Revision) {
		// the gate-trigger guard: a card whose open pull request is the
		// plan's criteria-gate trigger stops only once the plan's replan
		// completes with a filed revision naming the change. Until then
		// the replan is refused and the card is left alive, held for a
		// person or its merge press; the step is written so a replannable
		// plan files that revision, and names no stop, so the planner
		// does not wait for the card it holds
		if replannable || pending && step.Card == k.ID {
			if replannable && !pending {
				detail := CutReplanDetail(k.ID, work, newestRev)
				delete(detail, "stops")
				if _, err := r.timeline.AppendUnlessPending(ctx, p.ID, plans.StepReplan, detail, replanClosers...); err != nil {
					return plans.ReplanChildResult{}, fmt.Errorf("record %s: %w", plans.StepReplan, err)
				}
			}
			if replannable || p.Status == "queued" {
				if err := r.reopenPlan(ctx, p); err != nil {
					return plans.ReplanChildResult{}, err
				}
			}
			return plans.ReplanChildResult{Refused: fmt.Sprintf("Plan #%d goes back to its planner for the change this card's cut names, and its next revision files it. %s, so the card is not stopped until the revision files: hold it for a person or let it run to its merge press.",
				p.IssueNumber, gateTriggerNote(k))}, nil
		}
		refusal, err := r.gateChildRefusal(ctx, k, p, fmt.Sprintf("Plan #%d is %s, so this card's work cannot go back to its planner: %s",
			p.IssueNumber, p.Status, goOnWith(k)))
		if err != nil {
			return plans.ReplanChildResult{}, err
		}
		return plans.ReplanChildResult{Refused: refusal}, nil
	}
	detail := map[string]any{"work": work}
	if trigger {
		// the revision naming the change has filed, so the stop may be
		// taken; its record names the pull request and the gate
		// consequence it releases
		detail["pr"] = k.PRNumber
		detail["gate"] = "the criteria gate runs at this pull request's merge press"
	}
	if _, err := r.timeline.AppendOnce(ctx, k.ID, "replan_stop", detail); err != nil {
		return plans.ReplanChildResult{}, fmt.Errorf("record replan_stop: %w", err)
	}
	answer := plans.ReplanChildResult{Reason: fmt.Sprintf("stopped for the replan of plan #%d", p.IssueNumber)}
	if replannable {
		wrote, err := r.timeline.AppendUnlessPending(ctx, p.ID, plans.StepReplan, CutReplanDetail(k.ID, work, newestRev), replanClosers...)
		if err != nil {
			return plans.ReplanChildResult{}, fmt.Errorf("record %s: %w", plans.StepReplan, err)
		}
		if wrote {
			answer.Reason = fmt.Sprintf("cut: plan #%d replans its work", p.IssueNumber)
		}
	}
	if trigger {
		answer.Reason += fmt.Sprintf("; the plan's revision %d files the change, and pull request #%d, the criteria-gate trigger, ends with it",
			newestRev, k.PRNumber)
	}
	// the plan is open again before the waits move onto it, or they read
	// as met; a queued plan may be a reopen that failed before its run
	// started
	if replannable || p.Status == "queued" {
		if err := r.reopenPlan(ctx, p); err != nil {
			return plans.ReplanChildResult{}, err
		}
	}
	if err := r.moveDependents(ctx, k, p); err != nil {
		return plans.ReplanChildResult{}, err
	}
	return answer, nil
}

// gateChildRefusal folds the gate-trigger guard into a ReplanChild
// refusal: when card k holds its plan's criteria-gate pull request, the
// refusal names the pull request and the gate consequence, and a forge
// read that fails refuses the replan until the read lands.
func (r *planning) gateChildRefusal(ctx context.Context, k, p kernel.Task, refusal string) (string, error) {
	spared, refused, err := r.gateSpared(ctx, k, p)
	if err != nil {
		return refusal, err
	}
	if refused != "" {
		return refused, nil
	}
	if !spared {
		return refusal, nil
	}
	return fmt.Sprintf("%s %s.", refusal, textutil.Capitalize(gateTriggerNote(k))), nil
}

// cutStops tells whether replan step of plan planID is a cut whose card's
// work goes to the planner: a direct card cut as itself, or a plan's card
// it stops; the cut of a card held for its plan's criteria-gate trigger
// stops none.
func cutStops(step plans.ReplanStep, planID string) bool {
	return step.Origin == kernel.ReplanCut && (step.Card == planID || slices.Contains(step.Stops, step.Card))
}

// CutReplanDetail is the replan step a plan child's cut writes on its plan's
// timeline: the child, the work that goes back to the planner and the
// revision it follows.
func CutReplanDetail(child, work string, revision int) map[string]any {
	return map[string]any{"origin": kernel.ReplanCut, "card": child, "work": work, "stops": []string{child}, "revision": revision}
}

// stepImpasse marks a failed card sent to its plan's planner for the
// cards that wait on it; written once, so no pass sends it twice.
const stepImpasse = "impasse"

// impasseWork is the work an impasse sends back to the planner.
const impasseWork = "the card failed and its dependents wait on it"

// impasse sends failed card t to its plan's planner when a card still
// live waits on it: a failed card is neither done nor closed, so its
// dependents would wait forever. A failed plan has no planner above it: it
// opens its own case (failedPlan), whether or not a card waits on it.
// ReplanChild does the sending, once per card: the marker records the send
// whatever its outcome, so a refusal comments on the card's issue once and
// no pass repeats it, while an error that ended nothing leaves no marker
// and the next pass tries again. The card's timeline is read only once a
// card waits on it.
func (r *planning) impasse(ctx context.Context, t kernel.Task) error {
	// the row, not the caller's copy: a card retried between a pass's
	// list and its send is no impasse
	k, ok, err := r.store.Task(ctx, t.ID)
	if err != nil || !ok || k.Status != "failed" {
		return err
	}
	if k.Track == policy.TrackPlan {
		return r.failedPlan(ctx, k)
	}
	live, err := r.liveDependents(ctx, t.ID)
	if err != nil || len(live) == 0 {
		return err
	}
	tl, err := r.timeline.Objects.Get(ctx, "sessions/"+t.ID+"/timeline.jsonl")
	if err != nil {
		return fmt.Errorf("the timeline of %s: %w", t.ID, err)
	}
	if openStep(tl, stepImpasse) != nil {
		return nil
	}
	answer, cerr := r.ReplanChild(ctx, t.ID, impasseWork)
	if cerr != nil && !activityio.IsTerminal(cerr) {
		return cerr
	}
	if _, err := r.timeline.AppendOnce(ctx, t.ID, stepImpasse, map[string]any{"dependents": live}); err != nil {
		return fmt.Errorf("record %s: %w", stepImpasse, err)
	}
	if answer.Refused == "" && cerr == nil {
		return nil
	}
	return r.commentImpasse(ctx, t, answer, cerr)
}

// failedPlan gives failed plan p one owner: one dependency_failed case on
// the plan, keyed by the plan itself, as a plan's wait on its failed card
// is (cases.PlanWaitCase). It names why the plan failed in its run's own
// words (its timeline's final step), and its Retry starts the plan's last
// step again (retryPlan), its Close ends the plan. A case of it still open
// stands, and a plan whose plan_closed row stands gets none: it ends
// closed.
func (r *planning) failedPlan(ctx context.Context, p kernel.Task) error {
	open, err := r.store.OpenCasesOf(ctx, p.ID)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(open, func(c cases.Case) bool { return cases.PlanWaitCase(c, p) && c.StateKey == p.ID }) {
		return nil
	}
	if _, closed, err := r.store.PlanClosed(ctx, p.ID); err != nil || closed {
		return err
	}
	tl, err := r.timeline.Objects.Get(ctx, "sessions/"+p.ID+"/timeline.jsonl")
	if err != nil {
		return fmt.Errorf("the timeline of %s: %w", p.ID, err)
	}
	reason, _ := alerts.LastStep(tl, "final")["reason"].(string)
	_, err = r.OpenTrip(ctx, cases.TripInput{TaskID: p.ID, Reason: PlanFailedReason(p, reason), Kind: casekinds.CaseDependencyFailed, StateKey: p.ID}, TripAttempt{})
	return err
}

// PlanFailedReason is the case of failed plan p, whose run ended on reason.
func PlanFailedReason(p kernel.Task, reason string) string {
	return fmt.Sprintf("Plan #%d failed: %s. Retry starts its last step again; Close ends the plan.",
		p.IssueNumber, cmp.Or(strings.TrimSuffix(strings.TrimSpace(reason), "."), "its run recorded no reason"))
}

// ImpassePass is the impasse sweep, run beside the criteria sweep, over
// the failed cards: each with a card still live waiting on it goes to
// its plan's planner, and a failed plan opens its own case (impasse).
func (r *planning) ImpassePass(ctx context.Context) {
	ids, err := r.store.ListTasksByStatus(ctx, "failed")
	if err != nil {
		log.Printf("impasse pass: the failed cards: %v", err)
		return
	}
	for _, t := range ids {
		if err := r.impasse(ctx, t); err != nil {
			log.Printf("impasse pass: task %s: %v", t.ID, err)
		}
	}
}

// replanPressOwns is how long after a replan step ReplanPass leaves the
// step to the press that wrote it.
const replanPressOwns = 2 * time.Minute

// ReplanPass heals, each minute, the replan of every open plan that stands
// done with its replan step pending: the press that wrote the step stopped
// before the plan went back to its planner, and the plan's cards that never
// started wait for the revision (replanWait). It does nothing under the
// pause of a part's move.
func (r *planning) ReplanPass(ctx context.Context) {
	if why, err := r.Placer.paused(ctx, ""); err != nil || why != "" {
		if err != nil {
			log.Printf("replan pass: the factory's pause: %v", err)
		}
		return
	}
	for _, project := range r.cfg.Policy().Tree.Projects {
		open, err := r.store.OpenPlans(ctx, project.Repository)
		if err != nil {
			log.Printf("replan pass: the open plans of %s: %v", project.Repository, err)
			continue
		}
		for _, p := range open {
			if p.Status != "done" {
				continue
			}
			if err := r.healReplan(ctx, p); err != nil && !errors.As(err, new(plans.ErrNoReplan)) {
				log.Printf("replan pass: plan %s: %v", p.ID, err)
			}
		}
	}
}

// healReplan carries out done plan p's pending replan step. A stage's step
// is its own start's to retry, and a revert whose pause names p is
// RevertPausePass's; one that has not begun waits for any other pause to
// lift.
func (r *planning) healReplan(ctx context.Context, p kernel.Task) error {
	tl, err := r.timeline.Objects.Get(ctx, "sessions/"+p.ID+"/timeline.jsonl")
	if err != nil {
		return fmt.Errorf("the timeline of %s: %w", p.ID, err)
	}
	step, pending, err := pendingIn(tl, p.ID)
	if err != nil || !pending || step.Origin == kernel.ReplanStage || time.Since(step.Time) < replanPressOwns {
		return err
	}
	waits := revertWaits(tl, step, pending)
	pause, paused, err := r.store.QueuePause(ctx, p.Repository)
	if err != nil || paused && (waits || pause.Plan == p.ID) {
		return err
	}
	if waits {
		_, err = r.awaitOffMain(ctx, p, step)
	} else {
		_, err = r.completeReplan(ctx, p, step)
	}
	return err
}

// liveDependents are the ids of the cards that wait on task id and are
// still live: not ended, and not merged either.
func (r *planning) liveDependents(ctx context.Context, id string) ([]string, error) {
	deps, err := r.store.Dependents(ctx, id)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, d := range deps {
		if !kernel.Final(d.Status) && d.Status != "merged" {
			out = append(out, d.TaskID)
		}
	}
	return out, nil
}

// commentImpasse writes the refusal of a failed card's impasse on its
// issue, naming the state and the fitting action.
func (r *planning) commentImpasse(ctx context.Context, t kernel.Task, answer plans.ReplanChildResult, err error) error {
	if t.IssueNumber == 0 {
		return nil
	}
	note := answer.Refused
	if err != nil {
		note = "this card belongs to no plan, so no planner can take its work: clear the cards that wait on it, or close it."
	}
	repo, serr := kernel.SplitRepo(t.Repository)
	if serr != nil {
		return activityio.TerminalError("%v", serr)
	}
	body := "This card failed and its dependents wait on it. " + note
	return r.forgejo.CommentOnce(ctx, repo.Owner, repo.Name, t.IssueNumber, r.untrusted(t, body))
}

// ReplanStopped tells whether the cards plan planID's pending replan stops,
// and its started cards its newest revision drops (dropped), each card cut
// into a successor read as that successor, have ended, so its planner may
// run on what they left and a revision may file on their last pushes. Once they
// have, a replan that takes the plan's work off main drops the branch of its
// running stage (dropStage).
func (r *planning) ReplanStopped(ctx context.Context, planID string) (plans.ReplanWait, error) {
	p, _, err := r.Task(ctx, planID)
	if err != nil {
		return plans.ReplanWait{}, err
	}
	step, pending, err := r.pendingReplan(ctx, p)
	if err != nil {
		return plans.ReplanWait{}, err
	}
	var w plans.ReplanWait
	if pending {
		w.By, w.Comment = step.By, step.Comment
	}
	for _, id := range step.Stops {
		k, ok, err := r.store.Task(ctx, id)
		if err != nil {
			return plans.ReplanWait{}, err
		}
		if ok && Stoppable(k) {
			w.Open = append(w.Open, id)
		}
	}
	newest, _, err := r.planAt(ctx, p.ID, 0)
	if err != nil {
		return plans.ReplanWait{}, err
	}
	if newest != nil {
		cards, err := PlanWaits(ctx, r.store, p.ID)
		if err != nil {
			return plans.ReplanWait{}, err
		}
		revisions := map[int]*plans.Plan{}
		for _, k := range cards {
			if slices.Contains(w.Open, k.ID) {
				continue
			}
			if drop, err := r.dropped(ctx, p.ID, k, *newest, revisions); err != nil {
				return plans.ReplanWait{}, err
			} else if drop {
				w.Open = append(w.Open, k.ID)
			}
		}
	}
	open, err := r.dropStage(ctx, p)
	if err != nil {
		return plans.ReplanWait{}, err
	}
	for _, id := range open {
		w.Open = activityio.AppendNew(w.Open, id)
	}
	w.Stopped = len(w.Open) == 0
	return w, nil
}

// dropped tells whether plan card k started, still runs (Stoppable), and
// has its key in the revision it started against but not in next, as
// RevisionDrops judges a stale card: a delta card, in no revision, is
// never dropped. revisions caches the plan's revisions read, by number.
func (r *planning) dropped(ctx context.Context, planID string, k kernel.Task, next plans.Plan, revisions map[int]*plans.Plan) (bool, error) {
	holds := func(p *plans.Plan) bool {
		return p != nil && slices.ContainsFunc(p.Cards, func(c plans.PlanCard) bool { return c.Key == k.PlanKey })
	}
	if k.PlanKey == "" || k.PlanRevision == 0 || !Stoppable(k) || holds(&next) {
		return false, nil
	}
	ran, read := revisions[k.PlanRevision]
	if !read {
		var err error
		if ran, _, err = r.planAt(ctx, planID, k.PlanRevision); err != nil {
			return false, err
		}
		revisions[k.PlanRevision] = ran
	}
	return holds(ran), nil
}

// droppedReason closes a card the plan's revision drops.
func droppedReason(revision int) string {
	return fmt.Sprintf("the plan's revision %d drops it", revision)
}

// stopForReplan stops card k for plan p's replan: a live session is asked
// to stop (its workflow then cuts the card through ReplanChild); a card
// with none hands its dependents to p and ends closed with why. stopped
// is false for a session that took a replan already: it stops for it.
func (r *planning) stopForReplan(ctx context.Context, k, p kernel.Task, why string) (stopped bool, err error) {
	err = r.EscalateSession(ctx, k.ID, cases.AgentAsk{Kind: cases.AskReplan, Reason: why})
	switch {
	case errors.Is(err, errReplanAsked):
		return false, nil
	case !errors.Is(err, sessionfacts.ErrNoLiveSession):
		return err == nil, err
	}
	if err := r.moveDependents(ctx, k, p); err != nil {
		return false, err
	}
	return true, r.Finish(ctx, k.ID, "closed", why)
}

// Stoppable: card k's work still runs, so a replan stops it; a merged
// card's work is on main, and a closing card is ending.
func Stoppable(k kernel.Task) bool {
	return !kernel.Final(k.Status) && k.Status != "merged" && k.Status != "closing"
}

// replanStoppable folds gateTrigger into Stoppable: origin names the ask
// behind the stop, and a machine origin — a check-in's cut, a stage turn, a
// plan-wide stop that names no card — never stops a card whose open pull
// request is its plan's criteria-gate trigger, for its merge press runs
// the gate on the card's work, which a stop drops. A person's ask (ReplanPerson, the person named this card)
// stays free: it stops the card whatever it holds. When the forge read
// fails, replanStoppable returns the error and never a false — a caller
// refuses toward preservation, so the stop is never taken on a guess.
func (r *planning) replanStoppable(ctx context.Context, k, p kernel.Task, origin string) (bool, error) {
	if !Stoppable(k) {
		return false, nil
	}
	if origin == kernel.ReplanPerson {
		return true, nil
	}
	spared, refused, err := r.gateSpared(ctx, k, p)
	if err != nil || refused != "" {
		return false, cmp.Or[error](plans.ErrNoReplan(refused), err)
	}
	return !spared, nil
}

// gateSpared says whether card k of plan p is spared by the gate-trigger
// guard: its open pull request is the plan's criteria-gate trigger, read
// on facts. A card holding no pull request spares nothing, nor does a
// plan the gate cannot run against at all (a terminal read, no
// integration card to settle); a pull request read that fails at the
// forge answers refused naming it, so the caller's stop waits for the
// read instead of guessing — the same side the merge press reads from.
func (r *planning) gateSpared(ctx context.Context, k, p kernel.Task) (spared bool, refused string, err error) {
	if k.PRNumber == 0 {
		return false, "", nil
	}
	newest, _, err := r.planAt(ctx, p.ID, 0)
	if err != nil || newest == nil {
		return false, "", err
	}
	trigger, err := r.gateTrigger(ctx, k, *newest)
	switch {
	case err == nil:
		return trigger, "", nil
	case activityio.IsTerminal(err):
		return false, "", nil
	default:
		return false, refusedGateRead(k, err), nil
	}
}

// gateTriggerNote names card k's open pull request as its plan's
// criteria-gate trigger and the gate consequence: its merge press runs the
// gate on the card's work, which a stop drops, so the card is held alive
// for a person or the merge press.
func gateTriggerNote(k kernel.Task) string {
	return fmt.Sprintf("card #%d's pull request #%d is open and is its plan's criteria-gate trigger: its merge press runs the criteria gate on the card's work",
		k.IssueNumber, k.PRNumber)
}

// refusedGateRead is the refusal of a replan whose guard could not read
// the card's pull request — the read the merge press does. The replan is
// refused until the read lands; the stop is never taken on a guess.
func refusedGateRead(k kernel.Task, err error) string {
	return fmt.Sprintf("card #%d's pull request #%d could not be read: %v. The replan is refused until the read lands, never taken on a guess.",
		k.IssueNumber, k.PRNumber, err)
}

// moveDependents hands the waits of plan p's cards on card k to p: the
// store's edges, then their issues' dependencies, which only mirror them,
// so a Forgejo failure there is logged.
func (r *planning) moveDependents(ctx context.Context, k, p kernel.Task) error {
	moved, err := r.store.MoveDependents(ctx, k.ID, p.ID)
	if err != nil || len(moved) == 0 {
		return err
	}
	repo, err := kernel.SplitRepo(p.Repository)
	if err != nil {
		log.Printf("plan %s: the issue dependencies on #%d: %v", p.ID, k.IssueNumber, err)
		return nil
	}
	issues := make([]int64, 0, len(moved))
	for _, id := range moved {
		s, ok, err := r.store.Task(ctx, id)
		if err != nil {
			log.Printf("plan %s: the issue dependencies of %s: %v", p.ID, id, err)
		}
		if ok {
			issues = append(issues, s.IssueNumber)
		}
	}
	r.repointIssues(ctx, repo, issues, k.IssueNumber, p.IssueNumber)
	return nil
}

// repointIssues makes each of issues of repo depend on issue to instead of
// issue from, as their cards now wait on to's card. A call that fails is
// logged: the rows hold the waits, the issues show them.
func (r *planning) repointIssues(ctx context.Context, repo kernel.Repo, issues []int64, from, to int64) {
	for _, n := range issues {
		for _, dep := range []struct {
			issue  int64
			remove bool
		}{{to, false}, {from, true}} {
			if n == 0 || dep.issue == 0 {
				continue
			}
			if err := r.forgejo.SetIssueDependency(ctx, repo, n, dep.issue, dep.remove); err != nil {
				log.Printf("%s: issue #%s on #%s (remove %t): %v", repo, strconv.FormatInt(n, 10), strconv.FormatInt(dep.issue, 10), dep.remove, err)
			}
		}
	}
}

// ReplanAsk is a person's Replan: who asks, and why, for the planner, and
// whether a plan's merged cards come off main first. Card is the card the
// ask names — a press on a plan's child, not the plan — whose stop that
// press asks for stays free.
type ReplanAsk struct {
	By, Comment string
	OffMain     bool
	Card        string `json:"card,omitempty"`
}

// MaxReplanComment bounds a person's replan comment, in bytes.
const MaxReplanComment = maxHandoverMessage

// ReplanComment is a person's replan comment as the replan step holds it,
// sanitised and cut. The console posts these words on the issue, so the
// plan loop knows the comment for the replan's own note.
func ReplanComment(s string) string {
	return textutil.Truncate(sanitize.Inbound(s), MaxReplanComment)
}

// MayReplan tells whether a person may send card t back to the planner: an
// agent card in the work bound that is a plan, a plan's child or its
// successor, or a direct card that did not merge, where its project's
// process has a plan track (planTrack).
func MayReplan(t kernel.Task, planTrack bool) bool {
	return t.Kind == "agent" && !plans.IsUnbound(t) && (gateresults.InPlan(t) || planTrack && t.MergeCommit == "" && t.Status != "done" && t.Status != "merged")
}

// Replan sends card taskID's work back to the planner at a person's ask,
// to plan again on top of what was built: a plan, or a plan's card or its
// successor, replans its plan, and the named card stops while the plan's
// other started cards run on (replanStops), a card cut into a successor as
// that successor; a direct card goes to the planner as itself; with
// OffMain a plan's merged cards come off main first and its started open
// cards stop. The answer is the note for the person. A card or plan
// that takes no replan answers ErrNoReplan and changes nothing, except
// that a plan with a replan pending has its reopen healed, or the revert
// its off-main replan waits for started.
func (r *planning) Replan(ctx context.Context, taskID string, ask ReplanAsk) (string, error) {
	t, _, err := r.Task(ctx, taskID)
	if err != nil {
		return "", err
	}
	ask.Comment = ReplanComment(ask.Comment)
	if err := ReplanRefusal(t); err != nil {
		return "", err
	}
	switch {
	case kernel.IsPlanCard(t):
		ask.Card = t.ID
		return r.replanPlan(ctx, t.Parent, ask)
	case gateresults.InPlan(t):
		return r.replanPlan(ctx, t.ID, ask)
	}
	return r.replanDirect(ctx, t, ask)
}

// planReplanRefusal is the refusal of a replan of plan p that its row
// alone decides: closed or closing.
func planReplanRefusal(p kernel.Task) error {
	switch p.Status {
	case "closed":
		return plans.ErrNoReplan(fmt.Sprintf("Plan #%d is closed: a person closed it. File a new card or plan for the change.", p.IssueNumber))
	case "closing":
		return plans.ErrNoReplan(fmt.Sprintf("Plan #%d is closing: replan it once it has ended.", p.IssueNumber))
	}
	return nil
}

// ReplanRefusal is the refusal of a replan of card t that its row alone
// decides: a person's card, a card outside the work bound, a plan that is
// closed or closing, and a direct card that merged or is closing. A
// plan's card is the plan's to decide.
func ReplanRefusal(t kernel.Task) error {
	switch {
	case t.Kind != "agent":
		return plans.ErrNoReplan(personCardRefusal(t))
	case plans.IsUnbound(t):
		return plans.ErrNoReplan(unboundRefusal(t))
	case kernel.IsPlanCard(t):
		return nil
	case gateresults.InPlan(t):
		return planReplanRefusal(t)
	case t.MergeCommit != "" || t.Status == "done" || t.Status == "merged":
		return plans.ErrNoReplan(mergedRefusal(t))
	case t.Status == "closing":
		return plans.ErrNoReplan(fmt.Sprintf("Card #%d is closing: replan it once it has ended.", t.IssueNumber))
	}
	return nil
}

// replanPlan sends plan planID back to its planner: the replan step with
// the cards it stops (replanStops), then completeReplan; it
// revises the stage that runs, so an ask not factoryd's own is refused
// while that stage ends (StageEnd). With off
// main the step waits for the revert of the plan's merged cards still on
// main (takeOffMain), and the revert's end completes it.
func (r *planning) replanPlan(ctx context.Context, planID string, ask ReplanAsk) (string, error) {
	p, _, err := r.Task(ctx, planID)
	if err != nil {
		return "", err
	}
	plan := fmt.Sprintf("Plan #%d", p.IssueNumber)
	if err := planReplanRefusal(p); err != nil {
		return "", err
	}
	tl, err := r.timeline.Objects.Get(ctx, "sessions/"+p.ID+"/timeline.jsonl")
	if err != nil {
		return "", fmt.Errorf("the timeline of %s: %w", p.ID, err)
	}
	step, pending, err := pendingIn(tl, p.ID)
	if err != nil {
		return "", err
	}
	switch wait, err := r.revertCard(ctx, p); {
	case err != nil:
		return "", err
	case wait != "":
		return "", plans.ErrNoReplan(wait)
	}
	if revertWaits(tl, step, pending) {
		return r.awaitOffMain(ctx, p, step)
	}
	if pending {
		// the press adds nothing to the pending replan: it is refused. A
		// reopen of a done plan that stalled is healed first, so the
		// revision the refusal names comes; a failed plan's last step is
		// its Retry's to start again (retryPlan)
		if p.Status == "done" {
			if _, err := r.completeReplan(ctx, p, step); err != nil {
				var no plans.ErrNoReplan
				if !errors.As(err, &no) {
					return "", err
				}
			}
		}
		return "", beingReplanned(p, step)
	}
	replannable, closed, err := r.planReplannable(ctx, p)
	switch {
	case err != nil:
		return "", err
	case closed:
		return "", plans.ErrNoReplan(plan + " is closed: its criteria are met. File a new card or plan for the change.")
	case !replannable && p.Status == "failed":
		return "", plans.ErrNoReplan(plan + " failed before it filed its cards, so there is nothing to replan. Retry on the plan's card starts its last step again; Close ends the plan.")
	case !replannable:
		return "", plans.ErrNoReplan(plan + " is " + p.Status + ": it has not filed its cards yet. Comment on its issue to change the plan.")
	}
	if ask.By != kernel.FactoryDecider {
		end, err := r.StageEnd(ctx, p)
		if err != nil {
			return "", err
		}
		if err := end.Refusal(); err != nil {
			return "", err
		}
	}
	_, revision, err := r.planAt(ctx, p.ID, 0)
	if err != nil {
		return "", err
	}
	cards, err := PlanWaits(ctx, r.store, p.ID)
	if err != nil {
		return "", err
	}
	step = plans.ReplanStep{Origin: kernel.ReplanPerson, By: ask.By, Comment: ask.Comment, OffMain: ask.OffMain, Revision: revision}
	stops, spared, err := r.replanStops(ctx, p, cards, ask)
	if err != nil {
		return "", err
	}
	for _, k := range stops {
		step.Stops = append(step.Stops, k.ID)
	}
	detail := map[string]any{"origin": step.Origin, "by": step.By, "comment": step.Comment, "stops": step.Stops, "revision": step.Revision}
	var merged []kernel.Task
	if step.OffMain {
		if merged = onMain(cards); len(merged) == 0 && len(onStage(cards)) == 0 {
			return "", plans.ErrNoReplan(plan + " has no merged card: replan without taking work off main.")
		}
		if len(merged) > 0 {
			switch pause, paused, err := r.store.QueuePause(ctx, p.Repository); {
			case err != nil:
				return "", err
			case paused:
				return "", r.pauseRefusal(ctx, p, pause)
			}
		}
		detail["off_main"] = true
	}
	wrote, err := r.timeline.AppendUnlessPending(ctx, p.ID, plans.StepReplan, detail, replanClosers...)
	if err != nil {
		return "", fmt.Errorf("record %s: %w", plans.StepReplan, err)
	}
	if !wrote {
		// another press wrote its step first
		won, _, err := r.pendingReplan(ctx, p)
		if err != nil {
			return "", err
		}
		return "", beingReplanned(p, won)
	}
	note := ""
	if len(merged) > 0 {
		if note, err = r.takeOffMain(ctx, p, step, merged); err != nil {
			return "", err
		}
	} else if note, err = r.completeReplan(ctx, p, step); err != nil {
		return "", err
	}
	return note + aliveNote(spared), nil
}

// replanStops are the cards of cards, plan p's, that its replan at ask
// stops, and those of them the plan's criteria-gate trigger spares: the
// card the ask names, and with OffMain every started open card, for the
// work it builds on leaves main. Any other started card runs on, and the
// planner alone drops it (dropItem). A person's press on a card stays free
// and stops it; every other stop is a machine stop, which spares the
// trigger.
func (r *planning) replanStops(ctx context.Context, p kernel.Task, cards []kernel.Task, ask ReplanAsk) (stops, spared []kernel.Task, err error) {
	if ask.Card != "" {
		named, _, err := r.store.Task(ctx, ask.Card)
		if err != nil {
			return nil, nil, err
		}
		end, ok, err := ThroughSuccessors(ctx, r.store, named)
		if err != nil {
			return nil, nil, err
		}
		if ok {
			ask.Card = end.ID // a card cut into a successor stops as it
		}
	}
	for _, k := range cards {
		if k.PlanRevision <= 0 || !Stoppable(k) || ask.Card != k.ID && !ask.OffMain {
			continue
		}
		// the pull request of a stage's integration card holds the work that
		// comes off, so its merge press spares it from no off-main replan
		if (ask.Card != k.ID || !gateresults.IsPerson(ask.By)) && !(ask.OffMain && k.LandsStage()) {
			may, err := r.replanStoppable(ctx, k, p, "")
			if err != nil {
				return nil, nil, err
			}
			if !may {
				spared = append(spared, k)
				continue
			}
		}
		stops = append(stops, k)
	}
	return stops, spared, nil
}

// replanAhead is what Replan of card t at ask, an ask of no person, answers,
// worked out before it acts: the replan of a plan or of a plan's card stops
// the cards replanStops picks. "" for a direct card's, whose words its run
// decides.
func (r *planning) replanAhead(ctx context.Context, t kernel.Task, ask ReplanAsk) (string, error) {
	planID := t.ID
	switch {
	case kernel.IsPlanCard(t):
		planID, ask.Card = t.Parent, t.ID
	case !gateresults.InPlan(t):
		return "", nil
	}
	p, _, err := r.Task(ctx, planID)
	if err != nil {
		return "", err
	}
	cards, err := PlanWaits(ctx, r.store, p.ID)
	if err != nil {
		return "", err
	}
	stops, spared, err := r.replanStops(ctx, p, cards, ask)
	if err != nil {
		return "", err
	}
	branchless := 0
	for _, k := range stops {
		if k.Kind == "human" {
			branchless++
		}
	}
	return stopsNote(p, len(stops), branchless) + aliveNote(spared), nil
}

// aliveNote says of each card of spared that its replan leaves it alive
// for its merge press.
func aliveNote(spared []kernel.Task) string {
	var note string
	for _, k := range spared {
		note += fmt.Sprintf(" %s, so it is left alive for its merge press.", gateTriggerNote(k))
	}
	return note
}

// onMain are the merged cards of cards still on main; a key's successor
// stands for it (PlanWaits).
func onMain(cards []kernel.Task) []kernel.Task {
	var out []kernel.Task
	for _, k := range cards {
		if k.MergeCommit != "" && !k.OffMain() && k.RevertedAt == nil {
			out = append(out, k)
		}
	}
	return out
}

// errReplanEnded keeps a revert from starting whose replan ended while the
// call waited for the project's other reverts.
var errReplanEnded = errors.New("the replan ended before its revert began")

// takeOffMain starts the revert of plan p's merged cards, which its
// pending replan step waits for; the plan stays done, and the revert's end
// completes the step (endGroupRevert). The note is the revert's, then
// what follows its end. A revert another pause refuses ends the step. The
// revert runs past ctx's end: a press's request may end mid-clone.
func (r *planning) takeOffMain(ctx context.Context, p kernel.Task, step plans.ReplanStep, cards []kernel.Task) (string, error) {
	dctx := metrics.Detached(ctx)
	note, err := r.revertGroup(dctx, p, cards, "asked by "+cmp.Or(step.By, "a person")+": "+step.Comment, func() error {
		tl, err := r.timeline.Objects.Get(dctx, "sessions/"+p.ID+"/timeline.jsonl")
		if err != nil {
			return fmt.Errorf("the timeline of %s: %w", p.ID, err)
		}
		if step, pending, err := pendingIn(tl, p.ID); err != nil || revertWaits(tl, step, pending) {
			return err
		}
		return errReplanEnded
	})
	if errors.Is(err, errReplanEnded) {
		return "", plans.ErrNoReplan(fmt.Sprintf("The replan of plan #%d ended before its revert began. Its cards stay on main. Replan the plan again.", p.IssueNumber))
	}
	var no plans.ErrNoReplan
	if errors.As(err, &no) {
		// a pause that took the project after the press read none: the
		// person may replan without taking work off main
		if err := r.timeline.Append(ctx, p.ID, stepOffMainFailed, map[string]any{"error": no.Error()}); err != nil {
			return "", fmt.Errorf("record %s: %w", stepOffMainFailed, err)
		}
	}
	if err != nil {
		return "", err
	}
	// no count: the end also stops the cards that start meanwhile
	return fmt.Sprintf("%s Once the revert lands or ends, plan #%d goes back to the planner, and the plan's started cards stop. Their work stays on their branches.",
		note, p.IssueNumber), nil
}

// revertCard is the refusal of a replan of plan p while its project's
// pause names p with a filed revert card, a person's off-main revert or
// one the planner's revision started: it names the card while the card
// runs, and says so of a card that ended before the plan's timeline
// recorded its end (endGroupRevert). "" for none, and for a card whose end
// is recorded: the cards that end stops may cut themselves before the
// pause lifts.
func (r *planning) revertCard(ctx context.Context, p kernel.Task) (string, error) {
	pause, paused, err := r.store.QueuePause(ctx, p.Repository)
	if err != nil || !paused || pause.Plan != p.ID {
		return "", err
	}
	card, filed, err := r.store.Task(ctx, pause.RevertTask)
	if err != nil || !filed {
		return "", err
	}
	if !kernel.Final(card.Status) && card.Status != "merged" {
		return fmt.Sprintf("Plan #%d's merged cards are coming off main: wait for the revert, card #%d.", p.IssueNumber, card.IssueNumber), nil
	}
	tl, err := r.timeline.Objects.Get(ctx, "sessions/"+p.ID+"/timeline.jsonl")
	if err != nil {
		return "", fmt.Errorf("the timeline of %s: %w", p.ID, err)
	}
	if alerts.LastStep(tl, stepGroupReverted)["card"] == card.ID || alerts.LastStep(tl, stepGroupRevertEnded)["card"] == card.ID {
		return "", nil
	}
	return fmt.Sprintf("Plan #%d's revert, card #%d, has ended, and the factory is still recording its end: replan again in two minutes.", p.IssueNumber, card.IssueNumber), nil
}

// awaitOffMain answers a press on plan p while its pending replan step
// waits for the revert of its merged cards and no revert card is filed
// (revertCard): its press stopped after the step, so the press starts
// the revert; with no card left on main the step completes as any replan
// does.
func (r *planning) awaitOffMain(ctx context.Context, p kernel.Task, step plans.ReplanStep) (string, error) {
	cards, err := PlanWaits(ctx, r.store, p.ID)
	if err != nil {
		return "", err
	}
	if merged := onMain(cards); len(merged) > 0 {
		return r.takeOffMain(ctx, p, step, merged)
	}
	return r.completeReplan(ctx, p, step)
}

// beingReplanned refuses a press on plan p, whose replan step is pending:
// who asked for it, when, and its note's first line, and what the presser
// does instead: message the planner's session or wait for the revision,
// or, for a failed plan, Retry or Close on the plan's card.
func beingReplanned(p kernel.Task, step plans.ReplanStep) plans.ErrNoReplan {
	asked := fmt.Sprintf("a replan asked by %s at %s UTC", cmp.Or(step.By, "the factory"), step.Time.UTC().Format(kernel.LayoutStamp))
	if note := textutil.FirstLine(cmp.Or(step.Comment, step.Work)); note != "" {
		asked += fmt.Sprintf(" (%q)", textutil.Truncate(note, 200))
	}
	if p.Status == "failed" {
		return plans.ErrNoReplan(fmt.Sprintf("Plan #%d failed with %s still pending, so this press adds nothing to it. Retry on the plan's card starts its last step again; Close ends the plan.",
			p.IssueNumber, asked))
	}
	return plans.ErrNoReplan(fmt.Sprintf("Plan #%d is being replanned for %s, so this press adds nothing to it. To change what the planner does, message its session (tell_card), or wait for its revision and replan then.",
		p.IssueNumber, asked))
}

// completeReplan carries out plan p's pending replan step for the press
// that wrote it, and heals one that failed partway: the plan reopened,
// then each of the step's stops that still runs stopped, so the waits
// they hand over land on an open plan. With nothing left to do it is
// refused: the plan is being replanned.
func (r *planning) completeReplan(ctx context.Context, p kernel.Task, step plans.ReplanStep) (string, error) {
	acted := p.Status == "done" || p.Status == "failed"
	var err error
	if step.OffMain {
		// marked before the planner reads the record. The branch goes once no
		// card works on it (dropStage)
		cards, err := PlanWaits(ctx, r.store, p.ID)
		if err != nil {
			return "", err
		}
		if err := r.markOffStage(ctx, onStage(cards)); err != nil {
			return "", err
		}
		if err := r.store.DropStageBranch(ctx, p.ID); err != nil {
			return "", err
		}
	}
	if slices.Contains(reopenFrom, p.Status) {
		err = r.reopenPlan(ctx, p)
	} else {
		// a run that runs answers it as a no-op
		err = r.cfg.Workflows.Reopen(ctx, p.ID, "", activityio.TaskSignal{})
	}
	if err != nil {
		return "", err
	}
	why := fmt.Sprintf("stopped for the replan of plan #%d", p.IssueNumber)
	var spared, named []kernel.Task
	branchless := 0
	for _, id := range step.Stops {
		k, ok, err := r.store.Task(ctx, id)
		if err != nil {
			return "", err
		}
		if ok && k.Kind == "human" {
			branchless++
		}
		if !ok || !Stoppable(k) {
			continue
		}
		may, err := r.replanStoppable(ctx, k, p, step.Origin)
		if err != nil {
			// a forge read that fails at the guard's decision refuses
			// the replan until it lands; the stop is never a guess
			return "", err
		}
		if !may {
			spared = append(spared, k)
			continue
		}
		// read before the stop, which may close the card and its pull request
		trigger := false
		if step.Origin == kernel.ReplanPerson {
			spared, _, terr := r.gateSpared(ctx, k, p)
			trigger = terr == nil && spared
		}
		stopped, err := r.stopForReplan(ctx, k, p, why)
		if err != nil {
			return "", err
		}
		if stopped && trigger {
			named = append(named, k)
		}
		acted = acted || stopped
	}
	if step.OffMain {
		if err := r.endStageWait(ctx, p, step); err != nil {
			return "", err
		}
	}
	if len(spared) > 0 {
		acted = true
	}
	if !acted {
		return "", beingReplanned(p, step)
	}
	note := stopsNote(p, len(step.Stops)-len(spared), branchless) + aliveNote(spared)
	for _, k := range named {
		note += fmt.Sprintf(" Card #%d stopped at the person's ask though %s: a person's press stays free, and the plan's revision %d files the change its replan names.",
			k.IssueNumber, gateTriggerNote(k), step.Revision)
	}
	return note, nil
}

// dropStage takes the branch of plan p's running stage away, once a replan marked
// it Dropping and no started card works on it: open are those that still do, and
// the branch stays for them.
func (r *planning) dropStage(ctx context.Context, p kernel.Task) (open []string, err error) {
	b, ok, err := r.store.StageBranch(ctx, p.ID)
	if err != nil || !ok || !b.Dropping {
		return nil, err
	}
	cards, err := PlanWaits(ctx, r.store, p.ID)
	if err != nil {
		return nil, err
	}
	for _, k := range cards {
		if k.Base == b.Branch && k.PlanRevision > 0 && !kernel.Final(k.Status) && k.Status != "merged" {
			open = append(open, k.ID)
		}
	}
	if len(open) > 0 {
		return open, nil
	}
	if err := r.unmakeStage(ctx, p, cards); err != nil {
		return nil, fmt.Errorf("drop the branch of the running stage: %w", err)
	}
	return nil, nil
}

// endStageWait ends the wait of pending replan step of plan p, which takes the
// plan's work off main, when main held none of that work, so no revert's end ends
// it.
func (r *planning) endStageWait(ctx context.Context, p kernel.Task, step plans.ReplanStep) error {
	cards, err := PlanWaits(ctx, r.store, p.ID)
	if err != nil {
		return err
	}
	tl, err := r.timeline.Objects.Get(ctx, "sessions/"+p.ID+"/timeline.jsonl")
	if err != nil {
		return fmt.Errorf("the timeline of %s: %w", p.ID, err)
	}
	if !revertWaits(tl, step, true) || len(onMain(cards)) > 0 {
		return nil
	}
	return r.timeline.Append(ctx, p.ID, stepGroupReverted, map[string]any{"cards": []string{}})
}

// stopsNote tells the person that plan p goes back to its planner and n
// cards stop, branchless of them human cards, which hold no branch.
func stopsNote(p kernel.Task, n, branchless int) string {
	plan := fmt.Sprintf("Plan #%d goes back to the planner: ", p.IssueNumber)
	if n == 0 {
		return plan + "no card stops."
	}
	stop := "1 card stops"
	if n > 1 {
		stop = fmt.Sprintf("%d cards stop", n)
	}
	switch b := n - branchless; {
	case b <= 0:
		return plan + stop + "."
	case n == 1:
		return plan + stop + ", and its work stays on its branch."
	case b == n:
		return plan + stop + ", and their work stays on their branches."
	case b == 1:
		return plan + stop + ", and the agent card's work stays on its branch."
	}
	return plan + stop + ", and the agent cards' work stays on their branches."
}

// replanDirect sends direct card t to the planner. The person's words go
// first, as the to_plan signal, which the workflow takes at its next step
// and records as the card's replan step; then a running session is asked
// to stop. A failed or closed card is queued again for a new run. A card
// that waits on its screening refuses: the note posted on its issue would
// answer the screening's question.
func (r *planning) replanDirect(ctx context.Context, t kernel.Task, ask ReplanAsk) (string, error) {
	card := fmt.Sprintf("Card #%d", t.IssueNumber)
	switch {
	case t.Status == "waiting-human":
		asks, err := r.store.AskAnchors(ctx, t.ID)
		if err != nil {
			return "", err
		}
		if waitsOnScreening(asks) {
			return "", plans.ErrNoReplan(card + " waits for a person to judge its screening: let it run or close its issue, then replan it.")
		}
	}
	project, _, err := r.store.ProjectByRepository(ctx, t.Repository)
	if err != nil {
		return "", err
	}
	if _, planTrack := plans.TrackClass(project, policy.TrackPlan); !planTrack {
		return "", plans.ErrNoReplan(noPlanTrackRefusal(t))
	}
	sig := activityio.TaskSignal{Author: ask.By, Body: ask.Comment}
	if kernel.Final(t.Status) {
		if err := r.store.TransitionTask(ctx, t.ID, []string{"failed", "closed"}, "queued"); err != nil {
			return "", err
		}
		if err := r.reopenIssue(ctx, t); err != nil {
			return "", err
		}
		forge.MirrorTaskState(ctx, r.forgejo, t, "queued")
		if err := r.cfg.Workflows.Reopen(ctx, t.ID, stepnames.SignalToPlan, sig); err != nil {
			return "", err
		}
		return card + " goes to the planner, which plans on top of its branch.", nil
	}
	if err := r.cfg.Workflows.Reopen(ctx, t.ID, stepnames.SignalToPlan, sig); err != nil {
		return "", err
	}
	switch err := r.EscalateSession(ctx, t.ID, cases.AgentAsk{Kind: cases.AskReplan, Reason: "replanned by " + ask.By + ": " + ask.Comment}); {
	case err == nil || errors.Is(err, errReplanAsked):
		return card + " stops its session and goes to the planner.", nil
	case errors.Is(err, sessionfacts.ErrNoLiveSession):
		return card + " goes to the planner at its next step.", nil
	default:
		return "", err
	}
}

// oldCards are plan p's record of cards a revision keeps, changes or
// drops: its cards, then the end of each one's chain of successors and
// retries (ThroughSuccessors) that is another card, under the same key, so
// the key is judged by its last card and a from of it goes on from that
// card's branch, and p itself while its pending replan is its own (a
// direct card's replan or cut), whose work the findings name by issue.
func (r *planning) oldCards(ctx context.Context, p kernel.Task) ([]kernel.Task, error) {
	step, pending, err := r.pendingReplan(ctx, p)
	if err != nil {
		return nil, err
	}
	return r.oldCardsOf(ctx, p, step, pending)
}

// oldCardsOf is oldCards with p's pending replan step already read.
func (r *planning) oldCardsOf(ctx context.Context, p kernel.Task, step plans.ReplanStep, pending bool) ([]kernel.Task, error) {
	cards, err := r.store.PlanCards(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	for _, c := range cards {
		end, ok, err := ThroughSuccessors(ctx, r.store, c)
		if err != nil {
			return nil, err
		}
		if ok && end.ID != c.ID && !slices.ContainsFunc(cards, func(k kernel.Task) bool { return k.ID == end.ID }) {
			end.PlanKey = c.PlanKey
			cards = append(cards, end)
		}
	}
	if pending && step.Card == p.ID {
		cards = append(cards, p)
	}
	return cards, nil
}

// replanState is what a revision of plan is judged against: the revision
// before (nil: none), the newest stored and its number, the pending
// replan step (zero: none), the old cards, each started open card's entry
// in the revision it started against by key, the pending cut's card and
// whether its branch holds a commit past its base, and the old cards with
// a merge commit, those of them taken off main, and those that are the
// integration card of the revision they ran against, by id; met holds,
// by key, the criteria each merged card's acceptance items cited in the
// revision it ran against; asked holds, by id, the work of a card that
// went back to the planner while the replan was pending; read holds
// the revisions it read, by number, so a later read of the plan's
// history reads each revision once; verdicts the criteria's verdicts as
// a criteria row shows them (criteriaVerdicts).
type replanState struct {
	prev        *plans.Plan
	newest      *plans.Plan
	revision    int
	step        plans.ReplanStep
	old         []kernel.Task
	started     map[string]plans.PlanCard
	plan        kernel.Task
	cut         string
	cutWork     bool
	merged      map[string]bool
	reverted    map[string]bool
	integration map[string]bool
	met         map[string][]string
	asked       map[string]string
	read        map[int]*plans.Plan
	verdicts    map[string]string
}

// replanState reads plan p's record for replanFindings of its revision
// of, 0 for the one to store next, from its timeline tl and each revision
// once. The revision before is the newest that filed, the last filing
// step's: a revision refused at its filing holds nothing a later one is
// judged by. A plan that never wrote one has the newest stored before of.
func (r *planning) replanState(ctx context.Context, p kernel.Task, tl []byte, of int) (replanState, error) {
	st := replanState{plan: p, started: map[string]plans.PlanCard{}, merged: map[string]bool{}, reverted: map[string]bool{}, integration: map[string]bool{}, met: map[string][]string{}, asked: map[string]string{}}
	var err error
	if st.newest, st.revision, err = r.planAt(ctx, p.ID, 0); err != nil {
		return replanState{}, err
	}
	revisions := map[int]*plans.Plan{0: nil, st.revision: st.newest}
	st.read = revisions
	at := func(n int) (*plans.Plan, error) {
		plan, read := revisions[n]
		if !read {
			var err error
			if plan, _, err = r.planAt(ctx, p.ID, n); err != nil {
				return nil, err
			}
			revisions[n] = plan
		}
		return plan, nil
	}
	before, filed := openRevision(tl, stepFiling)
	switch {
	case filed:
	case of == 0:
		before = st.revision
	default:
		before = of - 1
	}
	if st.prev, err = at(before); err != nil {
		return replanState{}, err
	}
	step, pending, err := pendingIn(tl, p.ID)
	if err != nil {
		return replanState{}, err
	}
	st.step = step
	if st.old, err = r.oldCardsOf(ctx, p, step, pending); err != nil {
		return replanState{}, err
	}
	for _, k := range st.old {
		if k.MergeCommit != "" {
			st.merged[k.ID] = true
			ran, err := at(k.PlanRevision)
			if err != nil {
				return replanState{}, err
			}
			if ran != nil {
				if gateresults.RoleOf(*ran, k.PlanKey) == kernel.RoleIntegration {
					st.integration[k.ID] = true
				}
				if k.PlanKey != "" {
					if i := slices.IndexFunc(ran.Cards, func(c plans.PlanCard) bool { return c.Key == k.PlanKey }); i >= 0 {
						e := ran.Cards[i]
						for _, it := range e.Acceptance {
							if it.Criterion != "" && !slices.Contains(st.met[k.PlanKey], it.Criterion) {
								st.met[k.PlanKey] = append(st.met[k.PlanKey], it.Criterion)
							}
						}
					}
				}
			}
		}
		if k.RevertedAt != nil {
			st.reverted[k.ID] = true
		}
		// a card the replan or a revision's drop stopped holds the factory's
		// own words there
		dropped := k.PlanKey != "" && st.newest != nil && !slices.ContainsFunc(st.newest.Cards, func(c plans.PlanCard) bool { return c.Key == k.PlanKey })
		if pending && k.Status == "closed" && k.FinishedAt != nil && k.FinishedAt.After(step.Time) && !slices.Contains(step.Stops, k.ID) && !dropped {
			ktl, err := r.timeline.Objects.Get(ctx, "sessions/"+k.ID+"/timeline.jsonl")
			if err != nil {
				return replanState{}, fmt.Errorf("the timeline of %s: %w", k.ID, err)
			}
			if work, _ := alerts.LastStep(ktl, "replan_stop")["work"].(string); strings.TrimSpace(work) != "" {
				st.asked[k.ID] = textutil.Truncate(sanitize.Inbound(strings.TrimSpace(work)), recordFileBytes)
			}
		}
		if k.PlanKey == "" || k.PlanRevision == 0 || !Stoppable(k) {
			continue
		}
		ran, err := at(k.PlanRevision)
		if err != nil {
			return replanState{}, err
		}
		if ran == nil {
			continue
		}
		if i := slices.IndexFunc(ran.Cards, func(c plans.PlanCard) bool { return c.Key == k.PlanKey }); i >= 0 {
			st.started[k.PlanKey] = ran.Cards[i]
		}
	}
	if st.verdicts, err = r.criteriaVerdicts(ctx, st); err != nil {
		return replanState{}, err
	}
	if pending && cutStops(step, p.ID) {
		st.cut = step.Card
		head, err := r.WorkHead(ctx, step.Card)
		if err != nil {
			return replanState{}, err
		}
		st.cutWork = head != ""
	}
	return st, nil
}

// criteriaVerdicts are the verdicts of the criteria of st's newest
// revision as a criteria row shows them, by id: the standing row on the
// integration card of the latest stage that holds one, and that stage.
func (r *planning) criteriaVerdicts(ctx context.Context, st replanState) (map[string]string, error) {
	out := map[string]string{}
	if st.newest == nil {
		return out, nil
	}
	p := *st.newest
	stageOf := map[string]string{}
	for _, c := range p.Cards {
		if c.Role == kernel.RoleIntegration {
			stageOf[c.Key] = c.Stage
		}
	}
	homes := slices.DeleteFunc(slices.Clone(st.old), func(k kernel.Task) bool {
		_, ok := stageOf[k.PlanKey]
		return k.Source != kernel.SourcePlan || !ok
	})
	slices.SortStableFunc(homes, func(a, b kernel.Task) int {
		return stageIndex(p, stageOf[a.PlanKey]) - stageIndex(p, stageOf[b.PlanKey])
	})
	for _, k := range homes {
		rows, err := r.store.CriteriaVerdicts(ctx, k.ID)
		if err != nil {
			return nil, err
		}
		for _, c := range p.Criteria {
			v, ok := StandingRow(rows, c)
			if !ok {
				continue
			}
			out[c.ID] = strings.Replace(v.Verdict, "unmet", "not met", 1)
			if s := stageOf[k.PlanKey]; s != "" {
				out[c.ID] += " at stage " + s
			}
		}
	}
	return out, nil
}

// planAt is plan task id's revision n decoded, the newest for 0, and its
// number; nil and 0 when there is none.
func (r *planning) planAt(ctx context.Context, id string, n int) (*plans.Plan, int, error) {
	rev, ok, err := r.store.PlanRevision(ctx, id, n)
	if err != nil || !ok {
		return nil, 0, err
	}
	var p plans.Plan
	if err := json.Unmarshal(rev.Plan, &p); err != nil {
		return nil, 0, activityio.TerminalError("plan %s revision %d: %v", id, rev.Revision, err)
	}
	return &p, rev.Revision, nil
}

// fromRef is how a revision's from names old card k: its key, or
// #<issue> for a card without one.
func fromRef(k kernel.Task) string {
	if k.PlanKey != "" {
		return k.PlanKey
	}
	return fmt.Sprintf("#%d", k.IssueNumber)
}

// replanFindings judges revision next against the plan's record st on
// what reads its cards together: one old card's work goes on in one card,
// a merged integration card leaves a revision that adds cards, the cards
// taken off main leave no criterion without its proof, and the cut card's
// work lands. What reads one card is put_card's (putRefusal).
func replanFindings(st replanState, next plans.Plan) []string {
	old := map[string]kernel.Task{}
	for _, k := range st.old {
		old[fromRef(k)] = k
	}
	adds, offStage := false, false
	for _, c := range next.Cards {
		_, row := old[c.Key]
		adds = adds || !row
	}
	for _, x := range next.TakeOffMain {
		k := old[x]
		offStage = offStage || k.OffMain()
	}
	var found []string
	first := map[string]string{}
	for _, c := range next.Cards {
		if c.From == "" {
			continue
		}
		if a, ok := first[c.From]; ok {
			found = append(found, fmt.Sprintf("cards %s and %s: both start from %s. One card carries an old card's work: keep the from on %s and put %s with \"from\": \"\" to start it from main",
				a, c.Key, c.From, a, c.Key))
		} else {
			first[c.From] = c.Key
		}
	}
	named := map[string]bool{}
	for _, x := range next.TakeOffMain {
		if named[x] {
			continue
		}
		named[x] = true
		if refusal := takeOffRefusal(st, old, x, next.TakeOffMain); refusal != "" {
			found = append(found, refusal)
		} else if still := metStill(next, st.met[x]); len(still) > 0 {
			found = append(found, fmt.Sprintf("the revision takes %s off main, and %s met %s that this revision's criteria still cite: its work leaves main, so the criteria lose their proof. Put %s again with %s, each under a new id with replaces", x, x, strings.Join(still, ", "), strings.Join(still, ", "), policy.ToolPutCriterion))
		}
	}
	for _, c := range next.Cards {
		k, row := old[c.Key]
		if row && st.merged[k.ID] && !st.reverted[k.ID] && adds && st.prev != nil && c.Stage == next.Stage && gateresults.RoleOf(*st.prev, c.Key) == kernel.RoleIntegration {
			found = append(found, fmt.Sprintf("card %s is the integration card and merged: %s it. The revision's new integration card checks the whole feature again", c.Key, policy.ToolPlanDrop))
		}
		if _, started := st.started[c.Key]; started && k.LandsStage() && (adds || offStage) {
			found = append(found, fmt.Sprintf("card %s is the integration card and started: its branch holds the stage as it was before this revision. %s %s with %s true to stop it, and put a new integration card", c.Key, policy.ToolPlanDrop, c.Key, policy.ArgStopsRunning))
		}
	}
	if st.cutWork {
		if i := slices.IndexFunc(st.old, func(k kernel.Task) bool { return k.ID == st.cut }); i >= 0 {
			ref := fromRef(st.old[i])
			if !slices.ContainsFunc(next.Cards, func(c plans.PlanCard) bool { return c.From == ref }) {
				found = append(found, fmt.Sprintf(`the cut card #%d holds work on its branch: put the card that lands it with "from": "%s"`, st.old[i].IssueNumber, ref))
			}
		}
	}
	return found
}

// recordFindings judges the cards of revision next one by one against the
// plan's record st as it stands at the hand-in and again when the
// revision's cards file: a card may have ended or started since put_card
// judged it, and only a merged card keeps citing a criterion next no
// longer holds (citedFindings).
func recordFindings(st replanState, next plans.Plan) []string {
	var found []string
	for _, c := range next.Cards {
		k, row := st.recordCard(c.Key)
		ended := stoppedState(st, k)
		found = append(found, citedFindings(st, next, c)...)
		switch {
		case !row || k.PlanKey == "":
		case ended == "taken off main":
			found = append(found, fmt.Sprintf(`card %s was taken off main, so its key is spent: %s %s if the draft holds it, and put a new card under a new key with "from": "%s" to land it again from salvage`, c.Key, policy.ToolPlanDrop, c.Key, c.Key))
		case ended != "" && k.PlanRevision == 0:
			found = append(found, fmt.Sprintf("card %s ended %s before it started, so its key is spent: %s %s if the draft holds it, and put its work under a new key", c.Key, ended, policy.ToolPlanDrop, c.Key))
		case ended != "":
			line := fmt.Sprintf(`card %s ended %s, so its key is spent: %s %s if the draft holds it, and put a new card under a new key with "from": "%s" to go on from its work`, c.Key, ended, policy.ToolPlanDrop, c.Key, c.Key)
			if st.asked[k.ID] != "" {
				line += fmt.Sprintf(". The card's work came back to you with a note. After the drop, call %s with of card and id %s to read it.", policy.ToolPlanRead, c.Key)
			}
			found = append(found, line)
		}
		if entry, ok := st.started[c.Key]; ok && !sameEntry(c, entry) {
			found = append(found, fmt.Sprintf("card %s started against revision %d, so its entry stays as revision %d has it: put it with that entry again, or %s it with %s true to stop it", c.Key, k.PlanRevision, k.PlanRevision, policy.ToolPlanDrop, policy.ArgStopsRunning))
		}
	}
	for _, c := range st.lost(next) {
		found = append(found, fmt.Sprintf("Card %s is merged and on main, so the plan keeps it. Call %s with key %s and no other field", c.Key, policy.ToolPutCard, c.Key))
	}
	return found
}

// lost are the cards of the plan's last filed revision and of its newest
// that are merged and on main and that next neither holds nor takes off
// main: a card may merge after its drop. The integration card is none, as
// a revision that adds cards replaces it.
func (st replanState) lost(next plans.Plan) []plans.PlanCard {
	var out []plans.PlanCard
	has := func(cards []plans.PlanCard, key string) bool {
		return slices.ContainsFunc(cards, func(c plans.PlanCard) bool { return c.Key == key })
	}
	for _, p := range []*plans.Plan{st.newest, st.prev} {
		if p == nil {
			continue
		}
		for _, c := range p.Cards {
			if c.Role == kernel.RoleIntegration || rowState(st, c.Key) != rowDone || has(next.Cards, c.Key) || has(out, c.Key) ||
				slices.Contains(next.TakeOffMain, c.Key) {
				continue
			}
			out = append(out, c)
		}
	}
	return out
}

// filedCards are the cards of the plan's newest revision as a run's draft
// copies them, with those it lost, a card too that a take-off it named and
// never filed left on main.
func (st replanState) filedCards() []plans.PlanCard {
	if st.newest == nil {
		return nil
	}
	return slices.Concat(st.newest.Cards, st.lost(plans.Plan{Cards: st.newest.Cards}))
}

// citedFindings are the findings on card c of revision next whose items
// cite a criterion next no longer holds: a merged card's citation is
// history and reads as the criterion that replaced it (plans.Plan.Current),
// a card that ended has its own finding, an integration card's items are
// factoryd's (integrationItems), and any other card cites the criterion
// it works on.
func citedFindings(st replanState, next plans.Plan, c plans.PlanCard) []string {
	state := rowState(st, c.Key)
	if state != rowDrafted && state != rowInWork || c.Role == kernel.RoleIntegration {
		return nil
	}
	var found []string
	for i, it := range c.Acceptance {
		current, known := next.Current(it.Criterion)
		if !known || current == it.Criterion {
			continue
		}
		left, cite := fmt.Sprintf("%s replaces it", current), current
		if current == "" {
			left, cite = "this revision retires it", "a criterion of the plan"
		}
		if state == rowInWork {
			k, _ := st.recordCard(c.Key)
			found = append(found, fmt.Sprintf("card %s: acceptance item %d cites %s, and %s. The card started against revision %d, so its entry stays: %s %s with %s true to stop it, and put its work under a new key citing %s",
				c.Key, i+1, it.Criterion, left, k.PlanRevision, policy.ToolPlanDrop, c.Key, policy.ArgStopsRunning, cite))
			continue
		}
		found = append(found, fmt.Sprintf("card %s: acceptance item %d cites %s, and %s. Put card %s again with that item citing %s", c.Key, i+1, it.Criterion, left, c.Key, cite))
	}
	return found
}

// takeOffRefusal is the refusal of a take-off of key x that the plan's record
// alone gives: x is no merged card of the plan, was taken off main already, or
// is the integration card, or came to main with cards that takeOff, the keys
// that come off, leaves out; "" when the record lets x come off main.
func takeOffRefusal(st replanState, old map[string]kernel.Task, x string, takeOff []string) string {
	k, known := old[x]
	switch {
	case !known || k.PlanKey == "":
		return fmt.Sprintf("the revision takes %s off main, and %s is no card of this plan's record. Name the key of a merged card", x, x)
	case !st.merged[k.ID]:
		return fmt.Sprintf("the revision takes %s off main, and %s has not merged: its work is not on main. Leave it out of the cards to take off main", x, x)
	case st.reverted[k.ID] && k.OffMain() && !k.RevertedAt.Before(st.step.Time):
		// this replan's own filing took it off its stage's branch, and stopped
		// before the cards
		return ""
	case st.reverted[k.ID]:
		return fmt.Sprintf("the revision takes %s off main, and %s was taken off main already. Leave it out of the cards to take off main", x, x)
	case k.Integration:
		return fmt.Sprintf("the revision takes %s off main, and %s is the integration card, whose work comes off with the cards of its stage. Leave it out of the cards to take off main", x, x)
	case st.integration[k.ID]:
		return fmt.Sprintf("the revision takes %s off main, and %s is the integration card, whose code stays on main. Leave it out of the cards to take off main", x, x)
	}
	if rest := stageRest(st, k, takeOff); len(rest) > 0 {
		return fmt.Sprintf("the revision takes %[1]s off main, and one merge brought %[1]s to main with its whole stage, so only the whole stage comes off. Take off %[2]s too, or leave %[1]s out and put a card that removes its work", x, strings.Join(rest, ", "))
	}
	return ""
}

// stageRest are the keys of the cards that merge commit of k brought to main
// beside k and that takeOff does not name, but for the integration card, which
// comes off with them: none for a card that merged alone.
func stageRest(st replanState, k kernel.Task, takeOff []string) []string {
	var rest []string
	for _, o := range st.old {
		if o.ID != k.ID && o.MergeCommit == k.MergeCommit && !st.integration[o.ID] && !st.reverted[o.ID] && o.PlanKey != "" && !slices.Contains(takeOff, o.PlanKey) {
			rest = append(rest, o.PlanKey)
		}
	}
	slices.Sort(rest)
	return rest
}

// metStill is which of met next's criteria still cite: the criteria a
// card taken off main met and the revision kept, so its proof leaves
// main with the card's work. An invariant stays green whatever a card
// holds, so it is no proof of one.
func metStill(next plans.Plan, met []string) []string {
	var still []string
	for _, m := range met {
		if slices.ContainsFunc(next.Criteria, func(c plans.PlanCriterion) bool { return c.ID == m && c.Kind != plans.CriterionInvariant }) {
			still = append(still, m)
		}
	}
	return still
}

// sameEntry tells whether a and b are one card entry; a list left out is
// an empty one. The follow-ups are no part of it: they name other cards of
// the filing, which a revision changes.
func sameEntry(a, b plans.PlanCard) bool {
	if !slices.Equal(a.Directories, b.Directories) || !slices.Equal(a.DependsOn, b.DependsOn) || !slices.Equal(a.Acceptance, b.Acceptance) {
		return false
	}
	a.Directories, a.DependsOn, a.FollowUps, a.Acceptance = nil, nil, nil, nil
	b.Directories, b.DependsOn, b.FollowUps, b.Acceptance = nil, nil, nil, nil
	return reflect.DeepEqual(a, b)
}

// recordReplan writes the record of plan p's pending replan step, whose
// revision filed next, the cards' issues by key: each old card kept by
// its key, changed into the new card whose from names it, or dropped,
// and the new cards added. The old cards are oldCards that existed at
// the step, without those closed before it; the cards the replan itself
// stops count whatever the clocks say. It comments the counts and who
// asked on the plan's issue and steps each old card; a cut says on its
// card's issue what it was cut into, at which session and spend, and
// steps it. The plan's replanned step comes last, as it ends the pending
// replan: a failure before it fails the filing, which runs again, and
// writes the comments, the cut and each old card's step once; the cards
// that wait on a closed old card hear dep_ended after the plan's step. The cut's
// own row (CutFact) and the replan's row (PlanFilingFact) land the same
// way, their identities holding each to one row. A stage turn records
// its stage alone (recordStage).
func (r *planning) recordReplan(ctx context.Context, p kernel.Task, repo kernel.Repo, revision int, next plans.Plan, step plans.ReplanStep, issues map[string]int64) error {
	if step.Origin == kernel.ReplanStage {
		return r.recordStage(ctx, p, repo, revision, next, issues)
	}
	cards, err := r.oldCardsOf(ctx, p, step, true)
	if err != nil {
		return err
	}
	keys, into := map[string]bool{}, map[string]string{}
	for _, c := range next.Cards {
		keys[c.Key] = true
		if c.From != "" {
			into[c.From] = c.Key
		}
	}
	type fate struct {
		k       kernel.Task
		verdict string
		into    int64
	}
	var fates []fate
	count, held, named, counted := map[string]int{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, k := range cards {
		stopped := k.ID == step.Card || slices.Contains(step.Stops, k.ID)
		if k.CreatedAt.After(step.Time) || k.Status == "closed" && k.FinishedAt != nil && k.FinishedAt.Before(step.Time) && !stopped {
			continue
		}
		f, ref := fate{k: k, verdict: "dropped"}, fromRef(k)
		switch {
		case k.PlanKey != "" && keys[k.PlanKey]:
			f.verdict = "kept"
		case into[ref] != "":
			f.verdict, f.into, named[ref] = "changed", issues[into[ref]], true
		}
		held[k.PlanKey] = k.PlanKey != ""
		// a failed card and the successor that carried it on share one key,
		// which counts once
		if !counted[ref] {
			count[f.verdict]++
			counted[ref] = true
		}
		fates = append(fates, f)
	}
	added := 0
	var cutInto []int64
	for _, c := range plans.PlanOrder(next, plans.PlanEdges(next)) {
		if held[c.Key] {
			continue
		}
		cutInto = append(cutInto, issues[c.Key])
		if !named[c.From] {
			added++
		}
	}
	var off []string
	for i, k := range cards {
		// a key comes off main as its last card, whose merge the revert takes
		if k.PlanKey != "" && slices.Contains(next.TakeOffMain, k.PlanKey) && !slices.ContainsFunc(cards[i+1:], func(l kernel.Task) bool { return l.PlanKey == k.PlanKey }) {
			off = append(off, next.TakeOffLine(fmt.Sprintf("#%d (%s)", k.IssueNumber, k.PlanKey), k.PlanKey))
		}
	}
	note := fmt.Sprintf("replanned at revision %d: kept %d, changed %d, dropped %d, added %d.", revision, count["kept"], count["changed"], count["dropped"], added)
	if count["changed"]+count["dropped"]+added+len(off) == 0 {
		note = fmt.Sprintf("replanned at revision %d: changed nothing, kept %d.", revision, count["kept"])
	}
	if len(off) > 0 {
		note += fmt.Sprintf(" It takes %s off main.", strings.Join(off, "; "))
	}
	by, said := step.By, step.Comment
	i := slices.IndexFunc(cards, func(k kernel.Task) bool { return k.ID == step.Card })
	switch {
	case step.Origin == kernel.ReplanPerson:
		var at time.Time
		if by, said, at, err = r.lastAsk(ctx, p, step); err != nil {
			return err
		}
		comment := sanitize.Inbound(said)
		note += fmt.Sprintf("\nAsked by %s at %s UTC: %s", by, at.UTC().Format(kernel.LayoutStamp), comment)
		if step.OffMain && slices.ContainsFunc(cards, func(k kernel.Task) bool { return k.RevertedAt != nil && !k.RevertedAt.Before(step.Time) }) {
			if c := strings.TrimSpace(comment); c != "" && !strings.ContainsAny(c[len(c)-1:], ".!?") {
				note += "."
			}
			note += " Its merged cards came off main."
		}
	case step.Origin == kernel.ReplanCut && i >= 0:
		note += fmt.Sprintf("\nThe cut of #%d: %s", cards[i].IssueNumber, sanitize.Inbound(step.Work))
	}
	if err := r.forgejo.CommentOnce(ctx, repo.Owner, repo.Name, p.IssueNumber, textutil.Capitalize(r.untrusted(p, note))); err != nil {
		return fmt.Errorf("comment the replan on #%d: %w", p.IssueNumber, err)
	}
	if cutStops(step, p.ID) && i >= 0 {
		cut := cards[i]
		session, spent, err := r.cutAt(ctx, p, cut)
		if err != nil {
			return err
		}
		refs := make([]string, len(cutInto))
		for j, n := range cutInto {
			refs[j] = fmt.Sprintf("#%d", n)
		}
		body := fmt.Sprintf("Cut into %s at session %d, %s EUR spent.", strings.Join(refs, ", "), session, textutil.EUR(spent))
		if err := r.forgejo.CommentOnce(ctx, repo.Owner, repo.Name, cut.IssueNumber, body); err != nil {
			return fmt.Errorf("comment the cut on #%d: %w", cut.IssueNumber, err)
		}
		if _, err := r.timeline.AppendOnce(ctx, cut.ID, "cut", map[string]any{"into": cutInto, "session": session, "spent": spent}); err != nil {
			return fmt.Errorf("record cut: %w", err)
		}
		fact := metrics.CutFact{Plan: p.ID, Card: cut.ID, Issue: cut.IssueNumber, Group: gateresults.GroupOf(cut), Revision: revision, Into: cutInto, Session: session, Spent: spent}
		if err := r.timeline.RecordFactRow(ctx, fact.Event(p.Repository, cut.IssueNumber)); err != nil {
			return fmt.Errorf("record the cut's row: %w", err)
		}
	}
	for _, f := range fates {
		if f.k.ID == p.ID {
			continue // the plan's own step records it
		}
		d := map[string]any{"revision": revision, "verdict": f.verdict}
		if f.into != 0 {
			d["into"] = f.into
		}
		if _, err := r.timeline.AppendOnceFor(ctx, f.k.ID, "replanned", revision, d); err != nil {
			return fmt.Errorf("record replanned on %s: %w", f.k.ID, err)
		}
	}
	detail := map[string]any{"revision": revision, "kept": count["kept"], "changed": count["changed"], "dropped": count["dropped"], "added": added,
		"origin": step.Origin, "by": by, "comment": said}
	if len(next.TakeOffMain) > 0 {
		detail["take_off_main"] = next.TakeOffMain
	}
	// the row before the step that ends the replan: a failure before it
	// fails the filing, which runs again, and the row's identity holds it
	// to one however often that happens
	filing := metrics.PlanFilingFact{Plan: p.ID, Revision: revision, Origin: step.Origin}
	if err := r.timeline.RecordFactRow(ctx, filing.Event(p.Repository, p.IssueNumber, detail)); err != nil {
		return fmt.Errorf("record the replan's row: %w", err)
	}
	if err := r.timeline.Append(ctx, p.ID, "replanned", detail); err != nil {
		return fmt.Errorf("record replanned: %w", err)
	}
	// a card outside the plan that waits on a stopped one reads its fate now
	for _, f := range fates {
		if f.k.Status == "closed" {
			signalDependents(ctx, r.store, r.cfg.Workflows, f.k.ID)
		}
	}
	return nil
}

// lastAsk is the instruction plan p's planner last acted on under its
// pending person's replan step: the newest of the writers' comments the
// plan's run took since the step (its signal steps that ignore none) and
// the messages sent to its sessions since (card_steered), else the step's
// own note; who gave it, its words cut to MaxReplanComment, and when.
func (r *planning) lastAsk(ctx context.Context, p kernel.Task, step plans.ReplanStep) (by, said string, at time.Time, err error) {
	by, said, at = cmp.Or(step.By, "a person"), step.Comment, step.Time
	tl, err := r.timeline.Objects.Get(ctx, "sessions/"+p.ID+"/timeline.jsonl")
	if err != nil {
		return "", "", time.Time{}, fmt.Errorf("the timeline of %s: %w", p.ID, err)
	}
	var taken []int64
	if line := openStep(tl, plans.StepReplan, replanClosers...); line != nil {
		for l := range bytes.SplitSeq(tl[bytes.LastIndex(tl, line)+len(line):], []byte("\n")) {
			var s struct{ Step, Signal, Ignored string }
			var c struct{ Comment int64 }
			if json.Unmarshal(l, &s) == nil && json.Unmarshal(l, &c) == nil && s.Step == "signal" && s.Signal == stepnames.SignalHumanComment && s.Ignored == "" {
				taken = append(taken, c.Comment)
			}
		}
	}
	comments, err := r.store.IntakeEvents(ctx, p.ID)
	if err != nil {
		return "", "", time.Time{}, err
	}
	for _, e := range comments {
		if slices.Contains(taken, e.CommentID) && e.CreatedAt.After(at) {
			by, said, at = e.Author, e.Body, e.CreatedAt
		}
	}
	steers, err := r.store.TaskEventsOfKind(ctx, p.ID, kernel.EventCardSteered, 100)
	if err != nil {
		return "", "", time.Time{}, err
	}
	for _, e := range steers {
		if text, _ := e.Detail["text"].(string); text != "" && e.At.After(at) {
			by, said, at = e.Actor, text, e.At
		}
	}
	return by, ReplanComment(said), at, nil
}

const (
	// recordFileBytes bounds one old card's record file.
	recordFileBytes = 16 << 10
	// recordSessions is how many of an old card's newest sessions its
	// record reads for the working state of its last session.
	recordSessions = 3
)

// replanRecord is a replan's record for its planner. findings are
// factoryd's lines: a person's opener and one line per old
// card that is not settled; work are the agent's words, the cut's opener,
// which stand in the brief's fence; branches are the fork's branches of
// the old cards that hold work and did not merge, and the plan's salvage
// branch, each <fork branch>:<local branch>; files are one record per old
// card that is not settled.
type replanRecord struct {
	findings, branches []string
	files              []harness.RecordFile
	work               []string
}

// recordHead opens the files of a replan record: what each holds, and
// the branch of the planner's clone that holds a card's work, which
// replanRecord fetches and the record's lines name by the card alone.
const recordHead = "One file per card: its review findings, its criteria verdicts, the check-in's notes and the working state of its last session.\n" +
	"Your clone holds the work of card #N, where it has any, on the branch card/N."

// replanRecord is plan p's record for the planner session of its pending
// replan, and whether one is pending, from its timeline ptl. A merged card
// a group revert was to take off main, and that revert ended without
// landing, says so: a person stopped that take-off. A card of an earlier
// stage that merged and is on main has no line, file or branch: the
// draft's rows show it done.
func (r *planning) replanRecord(ctx context.Context, p kernel.Task, ptl []byte) (replanRecord, bool, error) {
	step, pending, err := pendingIn(ptl, p.ID)
	if err != nil || !pending {
		return replanRecord{}, false, err
	}
	unlanded := map[string]string{}
	for line := range bytes.SplitSeq(ptl, []byte("\n")) {
		var end struct {
			Step, State string
			Cards       []string
		}
		if json.Unmarshal(line, &end) == nil && end.Step == stepGroupRevertEnded {
			for _, id := range end.Cards {
				unlanded[id] = end.State
			}
		}
	}
	cards, err := r.oldCardsOf(ctx, p, step, true)
	if err != nil {
		return replanRecord{}, false, err
	}
	var rec replanRecord
	switch step.Origin {
	case kernel.ReplanPerson:
		opener := fmt.Sprintf("This is a replan of plan #%d, asked by %s", p.IssueNumber, cmp.Or(step.By, "a person"))
		if comment := sanitize.Inbound(step.Comment); comment != "" {
			opener += ": " + comment
		}
		rec.findings = append(rec.findings, opener)
	case kernel.ReplanStage:
		newest, _, err := r.planAt(ctx, p.ID, 0)
		if err != nil {
			return replanRecord{}, false, err
		}
		if newest != nil {
			rec.findings = append(rec.findings, stageTurnFinding(*newest, step.Stage, p.IssueNumber))
		}
	}
	if i := slices.IndexFunc(cards, func(k kernel.Task) bool { return k.ID == step.Card }); step.Origin == kernel.ReplanCut && i >= 0 {
		session, spent, err := r.cutAt(ctx, p, cards[i])
		if err != nil {
			return replanRecord{}, false, err
		}
		rec.work = append(rec.work, fmt.Sprintf("This is the cut of #%d at session %d, %s EUR spent: %s", cards[i].IssueNumber, session, textutil.EUR(spent), sanitize.Inbound(step.Work)))
	}
	roles, earlier := map[string]string{}, map[string]bool{}
	var latest plans.Plan
	if newest, _, err := r.planAt(ctx, p.ID, 0); err != nil {
		return replanRecord{}, false, err
	} else if newest != nil {
		cut := stageIndex(*newest, filingStage(step, newest, newest.Stages))
		for _, c := range newest.Cards {
			roles[c.Key] = c.Role
			earlier[c.Key] = stageIndex(*newest, c.Stage) < cut
		}
		latest = *newest
	}
	revisions := map[int]*plans.Plan{}
	for _, k := range cards {
		if earlier[k.PlanKey] && k.MergeCommit != "" && k.RevertedAt == nil {
			continue
		}
		var head string
		if k.MergeCommit == "" {
			if head, err = r.WorkHead(ctx, k.ID); err != nil {
				return replanRecord{}, false, err
			}
		}
		work, onBranch := "no commit past its base", ""
		if head != "" {
			work, onBranch = fmt.Sprintf("its work on the branch of #%d", k.IssueNumber), fmt.Sprintf(", its work on the branch of #%d", k.IssueNumber)
			rec.branches = append(rec.branches, fmt.Sprintf("%s:card/%d", sessionfacts.TaskBranch(k), k.IssueNumber))
		}
		tl, err := r.objects.Get(ctx, "sessions/"+k.ID+"/timeline.jsonl")
		if err != nil {
			return replanRecord{}, false, fmt.Errorf("the timeline of %s: %w", k.ID, err)
		}
		// said is the file's state line where it differs: a final reason
		// may be the agent's words, which the fenced file holds and no
		// finding does
		var state, said string
		switch {
		case k.RevertedAt != nil:
			state = "taken off main (it was merged as " + k.MergeCommit[:min(8, len(k.MergeCommit))] + ")"
		case k.MergeCommit != "":
			state = "merged as " + k.MergeCommit[:min(8, len(k.MergeCommit))]
			if final, ok := unlanded[k.ID]; ok {
				state += "; the revert that was to take it off main ended " + final + " without landing"
			}
		case k.ID == p.ID:
			state = work
		case slices.Contains(step.Stops, k.ID):
			state = "stopped for this replan, " + work
		case kernel.Final(k.Status):
			state = "ended " + k.Status + ", " + work
			if reason, _ := alerts.LastStep(tl, "final")["reason"].(string); stopLine(reason) != "" {
				said = "ended " + k.Status + ": " + stopLine(reason) + ", " + work
			}
		case k.PlanRevision == 0:
			state = "never started" + onBranch
		default:
			state = "in work" + onBranch + ". It runs on. To stop it, call " + policy.ToolPlanDrop + " with " + policy.ArgStopsRunning + " true"
		}
		if k.Held() {
			v, err := holdView(ctx, r.store, k)
			if err != nil {
				return replanRecord{}, false, err
			}
			state += ", " + textutil.OneLine(sanitize.Inbound(v.Line))
		}
		// the title is planner text drawn from an issue, and a finding is
		// one line
		title, _, _ := strings.Cut(sanitize.Inbound(k.Objective), "\n")
		title = textutil.OneLine(title)
		name := fmt.Sprintf("card-%d.md", k.IssueNumber)
		role, spend := roles[k.PlanKey], ""
		if k.ID == p.ID {
			rec.findings = append(rec.findings, fmt.Sprintf("#%d (this card, no key): %s; its record is %s", k.IssueNumber, state, name))
		} else {
			if _, held := roles[k.PlanKey]; !held && k.PlanRevision > 0 {
				at, read := revisions[k.PlanRevision]
				if !read {
					if at, _, err = r.planAt(ctx, p.ID, k.PlanRevision); err != nil {
						return replanRecord{}, false, err
					}
					revisions[k.PlanRevision] = at
				}
				if at != nil {
					role = gateresults.RoleOf(*at, k.PlanKey)
				}
			}
			role = cmp.Or(role, kernel.RoleFeature)
			spend = fmt.Sprintf("; spent %s of %s EUR in %d sessions", textutil.EUR(k.SpentEUR), textutil.EUR(k.BudgetEUR), k.Usage.Attempts)
			rec.findings = append(rec.findings, fmt.Sprintf("#%d %s (%s, key %s): %s%s; its record is %s", k.IssueNumber, title, role, k.PlanKey, state, spend, name))
		}
		// its last session is one from before the replan: a direct card's
		// later ones are its planner's
		text, err := r.oldCardText(ctx, k, tl, fmt.Sprintf("# #%d %s", k.IssueNumber, title), cmp.Or(said, state)+spend, role, cmp.Or(head, k.MergeCommit, k.SHA), step.Time, latest)
		if err != nil {
			return replanRecord{}, false, err
		}
		rec.files = append(rec.files, harness.RecordFile{Name: name, Text: textutil.Truncate(sanitize.Inbound(text), recordFileBytes)})
	}
	repo, err := kernel.SplitRepo(p.Repository)
	if err != nil {
		return replanRecord{}, false, err
	}
	salvage, err := r.salvagePair(ctx, repo, p.ID)
	if err != nil {
		return replanRecord{}, false, err
	}
	if salvage != "" {
		rec.branches = append(rec.branches, salvage)
	}
	return rec, true, nil
}

// oldCardText is old card k's record file under title: its state line,
// then each section that has lines: the reviews' findings and the stages'
// from its timeline tl, an integration card's standing verdict
// (StandingRow) on each criterion of newest, the plan's newest revision,
// read where the rows stand (verdictHome), the check-in's notes, and the
// working state of its newest session created before before that left
// one, at branch head commit, with how that session ended.
func (r *planning) oldCardText(ctx context.Context, k kernel.Task, tl []byte, title, state, role, commit string, before time.Time, newest plans.Plan) (string, error) {
	parts := []string{title, state}
	section := func(heading string, lines []string) {
		if len(lines) > 0 {
			parts = append(parts, "## "+heading+"\n"+strings.Join(lines, "\n"))
		}
	}
	var st activityio.RunState
	stageMemoryOf(tl, &st)
	var lines []string
	for i, rv := range st.Reviews {
		for _, f := range rv.Findings {
			lines = append(lines, fmt.Sprintf("- round %d, %s: %s", i+1, rv.Verdict, f))
		}
	}
	section("Review findings", lines)
	lines = nil
	for _, h := range st.History {
		lines = append(lines, "- "+h)
	}
	section("Stage findings", lines)
	if role == kernel.RoleIntegration {
		home, err := verdictHome(ctx, r.store, k, newest)
		if err != nil {
			return "", err
		}
		rows, err := r.store.CriteriaVerdicts(ctx, home)
		if err != nil {
			return "", err
		}
		lines = nil
		for _, c := range newest.Criteria {
			v, ok := StandingRow(rows, c)
			if !ok {
				continue
			}
			line := "- " + v.Criterion
			for _, s := range []string{v.Verdict, v.Evidence} {
				if s != "" {
					line += ": " + s
				}
			}
			lines = append(lines, line)
		}
		section("Criteria verdicts", lines)
	}
	lines = nil
	ends := map[string]carryFrom{}
	for line := range strings.SplitSeq(string(tl), "\n") {
		var s struct{ Step, Reason, Handover, Session, Outcome, Summary string }
		if json.Unmarshal([]byte(line), &s) != nil {
			continue
		}
		switch {
		case s.Step == "checkin" && s.Reason != "":
			lines = append(lines, "- check-in: "+s.Reason)
		case s.Step == "handover" && s.Handover != "":
			lines = append(lines, "- handover: "+s.Handover)
		case s.Step == "session_end":
			ends[s.Session] = carryFrom{Outcome: activityio.SessionOutcome(s.Outcome), Stop: s.Summary}
		}
	}
	section("Check-in notes", lines)
	sessions, err := r.store.RecentSessions(ctx, k.ID, before, recordSessions)
	if err != nil {
		return "", err
	}
	for _, s := range sessions {
		rec, err := r.objects.Get(ctx, "sessions/"+k.ID+"/"+s.ID+".jsonl")
		if err != nil {
			return "", fmt.Errorf("the record of session %s: %w", s.ID, err)
		}
		from := ends[s.ID]
		from.Session, from.Commit = s.ID, commit
		if last := workingState(rec, from); last != nil {
			section("Its last session", []string{last.Prior.Heading + "\n\n" + last.Prior.Body})
			break
		}
	}
	return strings.Join(parts, "\n\n") + "\n", nil
}

// cutAt is the session and the spend at which old card cut of plan p was
// cut. A direct card's switch set its counters to zero; its to_plan step
// kept them.
func (r *planning) cutAt(ctx context.Context, p, cut kernel.Task) (session int, spent float64, err error) {
	if cut.ID != p.ID {
		return cut.Usage.Attempts, cut.SpentEUR, nil
	}
	tl, err := r.timeline.Objects.Get(ctx, "sessions/"+p.ID+"/timeline.jsonl")
	if err != nil {
		return 0, 0, fmt.Errorf("the timeline of %s: %w", p.ID, err)
	}
	sw := alerts.LastStep(tl, stepToPlan)
	n, _ := sw["session"].(float64)
	spent, _ = sw["spent"].(float64)
	return int(n), spent, nil
}
