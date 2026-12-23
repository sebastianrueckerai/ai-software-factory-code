package factoryd

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// The hold-outs (the spec-intake concept, piece 6): criteria the confirmed
// spec's list misses, blind to the planner and the builder by routing and
// storage. A confirmation round's zone proposes them, the review model
// stating each as a claim with its inputs and expected numbers beside the
// project's past revert reasons, and no code; the human okays or drops
// each, and the prover writes an okayed one's test later, as it does every
// criterion's. Every blind proof is a plan_proofs row; stored hold-outs
// run at the criteria gate of the plan's integration card, their verdicts
// on the gate's timeline line alone.

// ProofFlagUnrunnable flags a proof whose run at main does not fit its
// kind, which the prover's last filing stores as it is, its result beside
// it: a test of kind test that passed, an unclear run, one that timed out
// or one that did not run. It opens at the gate without a blind try.
const ProofFlagUnrunnable = "unrunnable"

// MaxHoldouts bounds one round's hold-outs.
const MaxHoldouts = 5

// pullRef is a pull request's head ref: what a repro pod fetches.
func pullRef(pr int64) string { return fmt.Sprintf("refs/pull/%d/head", pr) }

// holdoutEntry is a hold-out's id in the runner's list: a criterion id
// (answers.Criterion's pattern) admits no hyphen, so it never meets one.
func holdoutEntry(idx int) string { return fmt.Sprintf("holdout-%d", idx) }

// holdoutProposal is the review model's proposal of one hold-out, as its
// JSON call answers. From, the past failure a proposal may cite, is
// admitted so a citing answer decodes, and stored nowhere.
type holdoutProposal struct {
	ID       string `json:"id" desc:"lowercase letters, digits, underscores"`
	Claim    string `json:"claim" desc:"one plain sentence in the spec's words, no code; a human reads it on a card"`
	Inputs   string `json:"inputs"`
	Expected string `json:"expected" desc:"the numbers it expects"`
	From     string `json:"from,omitempty" desc:"the past failure the claim comes from"`
}

// askHoldouts runs a confirmation round's proposal: the review model
// states the claims the spec's criteria miss in one call, and the round's
// rows land proposed. The zone shows what landed; the human's only clicks
// are okay and drop. A failure leaves the round empty, the confirmation
// question stands on its own, and the timeline names why.
func (r *proofs) askHoldouts(ctx context.Context, t kernel.Task, revision int, p plans.Plan) error {
	defer beatUntilDone(ctx, "holdouts")()
	rows, err := r.store.PlanProofs(ctx, t.ID)
	if err != nil {
		return err
	}
	for _, h := range rows {
		if h.Round == revision && h.Origin == gateresults.ProofOriginHoldout {
			return nil // an activity retry: the round asked already
		}
	}
	if err := r.store.SweepPlanProofs(ctx, t.ID); err != nil {
		return err
	}
	reverts, err := r.store.PastReverts(ctx, t.Repository)
	if err != nil {
		return err
	}
	alias := r.callModel(t, policy.PurposeReview)
	if alias == "" {
		return nil
	}
	proposals, err := r.ProposeHoldouts(ctx, t, revision, p, alias, reverts)
	if err != nil {
		r.record(ctx, t.ID, "holdouts_not_drafted", map[string]any{"round": revision, "reason": err.Error()})
		return nil
	}
	if len(proposals) == 0 {
		return nil
	}
	inserted, err := r.store.PutPlanProofs(ctx, t.ID, revision, proposals)
	if err != nil || !inserted {
		return err
	}
	ids := make([]string, len(proposals))
	for i, h := range proposals {
		ids[i] = holdoutEntry(h.Idx)
	}
	r.record(ctx, t.ID, "holdouts_proposed", map[string]any{"round": revision, "holdouts": ids})
	return nil
}

// ProposeHoldouts is the one model call: the confirmed spec, the plan's
// criteria and the project's past failures in, the proposals out, each a
// proposed row of origin hold-out, its texts whole. Ids off the charset are dropped, as is a claim holding a
// question mark, an ask rather than a claim; an id a plan criterion or an
// earlier row holds gains _h.
func (r *proofs) ProposeHoldouts(ctx context.Context, t kernel.Task, revision int, p plans.Plan, alias string, reverts []string) ([]gateresults.PlanProof, error) {
	spec := p.Spec
	if spec == nil {
		spec = &plans.Spec{}
	}
	takenRows, err := r.store.PlanProofs(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	input := holdoutInput{Spec: spec, Criteria: p.Criteria, PastFailures: reverts, Max: MaxHoldouts, taken: map[string]bool{}}
	next := 1
	for _, h := range takenRows {
		input.taken[h.ID] = true
		next = max(next, h.Idx+1)
	}
	for _, c := range p.Criteria {
		input.taken[c.ID] = true
	}
	system, err := prompts.Build("holdout-proposer", HoldoutSystem)
	if err != nil {
		return nil, err
	}
	answer, _, err := ChatAnswer[HoldoutAnswer](ctx, r.supervisor, t.ID, alias, r.cfg.Policy().Document.Limits.SupervisorTimeout, system, input)
	if err != nil {
		FileAnswerRepair(ctx, r.store, t, err, "the plan's confirmation rounds propose no hold-outs")
		return nil, err
	}
	out := []gateresults.PlanProof{}
	for i, pr := range answer.Holdouts {
		out = append(out, gateresults.PlanProof{Idx: next + i, Round: revision, ID: holdoutIDOf(pr.ID), Origin: gateresults.ProofOriginHoldout,
			Claim: r.untrusted(t, SingleSpaced(pr.Claim)), Inputs: r.untrusted(t, SingleSpaced(pr.Inputs)), Expected: r.untrusted(t, SingleSpaced(pr.Expected)), State: gateresults.ProofProposed})
	}
	return out, nil
}

// holdoutInput is the proposal call's input; taken are the ids its
// proposals must not take, the plan's criteria's and its earlier hold-outs'
// (HoldoutAnswer.Faults).
type holdoutInput struct {
	Spec         *plans.Spec           `json:"spec"`
	Criteria     []plans.PlanCriterion `json:"criteria"`
	PastFailures []string              `json:"past_failures"`
	Max          int                   `json:"max"`
	taken        map[string]bool
}

// holdoutIDOf is a proposal's id as its row keeps it.
func holdoutIDOf(id string) string { return strings.ToLower(strings.TrimSpace(id)) }

// HoldoutSystem is the hold-out proposer's rules, the facts of its prompt.
var HoldoutSystem = `Rules:
- Prefer none over a weak one.
- The claim is a plain statement a human can judge true or false at the feature's surface: what it does for a caller through its HTTP API, its command line, its store or the files it writes. State the behaviour, not why it matters.
- A hold-out may come from one of the project's past failures; a gap in the spec itself is drafted from the spec.`

// DecideHoldout is the console's decision on hold-out idx of plan id, as
// a writer of its project, with reason. A proposal of round takes okay or
// drop: the round must be the newest (ErrStalePlan) and its confirmation
// undecided (ErrAnswered), as a changed spec asks the confirmation again.
// A kept one (okayed, filed, stored or opened) takes a human's drop alone,
// with its reason (ErrDropReason), at any time before a criteria gate found
// it met (DropPlanProof): an agent's is ErrKeptHoldout. ErrHoldoutClick
// names a click the row's state takes not, ErrNoHoldout a row the task
// does not hold.
func DecideHoldout(ctx context.Context, store Store, taskID string, round, idx int, verb, reason string, human bool) error {
	rows, err := store.PlanProofs(ctx, taskID)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(rows, func(pp gateresults.PlanProof) bool {
		return pp.Idx == idx && pp.Origin == gateresults.ProofOriginHoldout
	})
	switch {
	case i < 0:
		return ErrNoHoldout
	case rows[i].State == gateresults.ProofProposed:
	case verb != "drop" || rows[i].State == gateresults.ProofDropped:
		return fmt.Errorf("%w: %s of a hold-out %s", ErrHoldoutClick, verb, rows[i].State)
	case !human:
		return ErrKeptHoldout
	case strings.TrimSpace(reason) == "":
		return ErrDropReason
	default:
		dropped, err := store.DropPlanProof(ctx, taskID, idx, reason)
		if err == nil && !dropped {
			err = ErrHoldoutClick
		}
		return err
	}
	if _, err := pendingPlan(ctx, store, taskID); err != nil {
		return err
	}
	newest, ok, err := store.PlanRevision(ctx, taskID, 0)
	if err != nil {
		return err
	}
	if !ok || newest.Revision != round {
		return ErrStalePlan{Newest: newest.Revision}
	}
	qs, err := store.PlanQuestions(ctx, taskID, round)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(qs, func(q plans.PlanQuestion) bool { return q.Kind == plans.QuestionConfirmation && q.Answered() }) {
		return ErrAnswered
	}
	state := map[string]string{"okay": gateresults.ProofOkayed, "drop": gateresults.ProofDropped}[verb]
	if state == "" {
		return fmt.Errorf("%w: %s", ErrHoldoutClick, verb)
	}
	return store.DecidePlanProof(ctx, taskID, round, idx, state, reason)
}

// ErrKeptHoldout refuses an agent's drop of a kept hold-out: a human's
// decision, which the agent may propose.
var ErrKeptHoldout = errors.New("a kept hold-out is the human's to drop")

// ErrDropReason refuses the drop of a kept hold-out that gives no reason.
var ErrDropReason = errors.New("the drop of a kept hold-out names its reason")

// SettleHoldouts settles at once: no audit runs. The workflow's criteria
// loop calls it only for a history that recorded Holdouts.
func (r *proofs) SettleHoldouts(ctx context.Context, taskID string, pin int64, pr int64, commit string, reds []gateresults.HoldoutGateResult) (gateresults.HoldoutSettlement, error) {
	return gateresults.HoldoutSettlement{Settled: true}, nil
}
