package factoryd

import (
	"context"
	"fmt"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// The criteria gate's trigger: the fact every replan stop and every
// check-in decision against a re-cut card names. The gate runs on a living
// card's pull request at its merge press; without it the plan's close runs
// the gate on main, without that card's work. So a card whose open pull
// request is that trigger must not be read as PR-less, and a failed forge
// read is the error, never a false: an unreadable pull request is not a
// closed one.

// CheckInPRFacts is the card's pull request as the check-in's ask names
// it: the number, its checks state, and whether it is the plan's
// criteria-gate trigger.
type CheckInPRFacts struct {
	Number      int64
	Checks      ChecksState
	GateTrigger bool
}

// gateTrigger says whether card t is plan p's criteria-gate trigger: t
// holds an open pull request (read through the forge client as the merge
// press reads it), t is the plan's integration card or a delta card (the
// same test CriteriaCard uses to decide the gate runs), and the plan
// still holds criteria no row settles as the plan's close reads them
// (planGate): rows at a head main does not hold settle nothing. The error
// arm is the fail direction: when the card holds a pull request and the
// forge read fails, gateTrigger returns the error and never a false — a
// caller must never read an unreadable pull request as no open pull
// request. With no pull request to read it returns false, nil.
func (r *gates) gateTrigger(ctx context.Context, t kernel.Task, p plans.Plan) (bool, error) {
	if !kernel.IsPlanCard(t) || !CriteriaCard(p, t.PlanKey) {
		return false, nil
	}
	if t.PRNumber == 0 {
		return false, nil
	}
	home, err := IntegrationCard(ctx, r.store, t.Parent, p)
	if err != nil {
		return false, err
	}
	rows, err := r.store.CriteriaVerdicts(ctx, home.ID)
	if err != nil {
		return false, err
	}
	g, err := planGateOf(ctx, r.store, t.Parent, home)
	if err != nil {
		return false, err
	}
	if len(openCriteria(p, g.settling(rows))) == 0 {
		return false, nil
	}
	repo, err := kernel.SplitRepo(t.Repository)
	if err != nil {
		return false, TerminalError("%v", err)
	}
	pr, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, t.PRNumber)
	if err != nil {
		return false, err
	}
	return pr.State == "open" && !pr.Merged, nil
}

// checkinPRFacts reads the pull request facts the session check-in's ask
// carries: the card's pull request number, its checks state at its head,
// and gateTrigger. A forge read failure is the error, never a missing
// pull request. Cards off a plan hold no facts; a plan's card without a
// pull request holds none either.
func (r *gates) checkinPRFacts(ctx context.Context, t kernel.Task) (*CheckInPRFacts, error) {
	if !kernel.IsPlanCard(t) {
		return nil, nil
	}
	p, _, err := planOfStore(ctx, r.store, t.Parent, t.ID)
	if err != nil {
		return nil, err
	}
	trigger, err := r.gateTrigger(ctx, t, p)
	if err != nil {
		return nil, err
	}
	if t.PRNumber == 0 {
		return nil, nil
	}
	f := &CheckInPRFacts{Number: t.PRNumber, GateTrigger: trigger, Checks: ChecksPending}
	repo, err := kernel.SplitRepo(t.Repository)
	if err != nil {
		return nil, TerminalError("%v", err)
	}
	// the checks are the head's the forge holds on the pull request, not
	// the card's sha, the base its branch was cut from
	pr, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, t.PRNumber)
	if err != nil {
		return nil, err
	}
	cs, err := r.forgejo.CombinedStatus(ctx, repo.Owner, repo.Name, pr.HeadSHA)
	if err != nil {
		return nil, err
	}
	if cs.State != "" {
		f.Checks = ChecksState(cs.State)
	}
	return f, nil
}

// gateLine names pr as the plan's criteria-gate trigger and the gate its
// merge press runs, the fact a replan's reader takes from code: "" for no
// pull request, or one that is not the trigger.
func (pr *CheckInPRFacts) gateLine() string {
	if pr == nil || !pr.GateTrigger {
		return ""
	}
	return fmt.Sprintf("The card's pull request #%d is the plan's criteria-gate trigger: its merge press runs the plan's criteria gate on its head.", pr.Number)
}
