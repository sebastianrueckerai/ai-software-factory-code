package factoryd

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// The hold-outs (the spec-intake concept, piece 6): criteria the confirmed
// spec's list misses, whose tests are blind to the planner and the builder
// by routing and storage; the planner reads their claims alone. A
// confirmation round's zone proposes them once per criterion, for the
// criteria no earlier round asked for, the review model stating each as a
// claim with its inputs and expected numbers beside the project's past
// revert reasons and the plan's standing ones, and no code; the human
// okays or drops each, and the prover writes an okayed one's test later,
// as it does every criterion's: no card's brief changes for it. Every blind
// proof is a plan_proofs row; stored hold-outs run at the criteria gate of
// the plan's integration card, their verdicts on the gate's timeline line
// alone.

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
// (criterionID) admits no hyphen, so it never meets one.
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

// askHoldouts runs a confirmation round's proposal for the criteria no
// earlier round asked for (askedCriteria): the review model states the
// claims they miss in one call, and the round's rows land proposed.
// The zone shows what landed; the human's only clicks are okay and drop. A
// failure leaves the round empty, the confirmation question stands on its
// own, and the timeline names why.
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
	asked, err := r.askedCriteria(ctx, t.ID, revision, rows)
	if err != nil {
		return err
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
	proposals, err := r.ProposeHoldouts(ctx, t, revision, p, asked, alias, reverts)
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

// askedCriteria are the criteria of plan id's revisions before revision
// whose round asked for extra promises and reached a decision: its
// confirmation answered, or one of its proposals kept or dropped (rows,
// read before a sweep). A criterion among them was asked for once and asks
// no more, whatever revisions follow.
func (r *proofs) askedCriteria(ctx context.Context, id string, revision int, rows []gateresults.PlanProof) ([]plans.PlanCriterion, error) {
	decided := map[int]bool{}
	for _, h := range rows {
		if h.Origin == gateresults.ProofOriginHoldout && h.State != gateresults.ProofProposed && h.DropReason != sweptReason {
			decided[h.Round] = true
		}
	}
	var out []plans.PlanCriterion
	for n := 1; n < revision; n++ {
		if !decided[n] {
			qs, err := r.store.PlanQuestions(ctx, id, n)
			if err != nil {
				return nil, err
			}
			if !slices.ContainsFunc(qs, func(q plans.PlanQuestion) bool { return q.Kind == plans.QuestionConfirmation && q.Answered() }) {
				continue
			}
		}
		rev, ok, err := r.store.PlanRevision(ctx, id, n)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		p, err := revisionPlan(rev)
		if err != nil {
			return nil, err
		}
		out = append(out, p.Criteria...)
	}
	return out, nil
}

// ProposeHoldouts is the one model call: the confirmed spec, the plan's
// criteria, those of them asked holds not (holdoutScope), the plan's
// standing hold-outs and the project's past failures in, the proposals
// out, each a proposed row of origin hold-out, its texts whole. A
// revision whose every criterion was asked for proposes none and calls no
// model, whatever its cards and briefs change. Ids off the charset are
// refused, as is a claim holding a question mark, an ask rather than a
// claim, and an id or a claim that repeats a standing one
// (HoldoutAnswer.Faults).
func (r *proofs) ProposeHoldouts(ctx context.Context, t kernel.Task, revision int, p plans.Plan, asked []plans.PlanCriterion, alias string, reverts []string) ([]gateresults.PlanProof, error) {
	scope := holdoutScope(asked, p)
	if len(scope) == 0 {
		return nil, nil
	}
	spec := p.Spec
	if spec == nil {
		spec = &plans.Spec{}
	}
	takenRows, err := r.store.PlanProofs(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	input := holdoutInput{Spec: spec, Criteria: p.Criteria, ProposeFor: scope, Standing: []standingHoldout{}, PastFailures: reverts,
		taken: map[string]bool{}, claims: map[string]standingHoldout{}}
	next := 1
	for _, h := range takenRows {
		input.taken[h.ID] = true
		next = max(next, h.Idx+1)
		if h.Origin != gateresults.ProofOriginHoldout || h.State == gateresults.ProofProposed || h.DropReason == sweptReason {
			continue
		}
		s := standingHoldout{ID: h.ID, State: "kept", Claim: h.Claim, DropReason: h.DropReason}
		if h.State == gateresults.ProofDropped {
			s.State = "dropped"
		}
		input.Standing = append(input.Standing, s)
		input.claims[foldedClaim(h.Claim)] = s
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
		FileAnswerRepair(ctx, r.store, t, err, "the plan's revisions propose no extra promises")
		return nil, err
	}
	out := []gateresults.PlanProof{}
	for i, pr := range answer.Holdouts {
		out = append(out, gateresults.PlanProof{Idx: next + i, Round: revision, ID: holdoutIDOf(pr.ID), Origin: gateresults.ProofOriginHoldout,
			Claim: r.untrusted(t, SingleSpaced(pr.Claim)), Inputs: r.untrusted(t, SingleSpaced(pr.Inputs)), Expected: r.untrusted(t, SingleSpaced(pr.Expected)), State: gateresults.ProofProposed})
	}
	return out, nil
}

// holdoutInput is the proposal call's input: propose_for the ids of the
// criteria it proposes for; taken are the ids its proposals must not
// take, the plan's criteria's and its earlier hold-outs', and claims the
// standing hold-outs by their folded claim (foldedClaim), which a
// proposal must not repeat (HoldoutAnswer.Faults).
type holdoutInput struct {
	Spec         *plans.Spec           `json:"spec"`
	Criteria     []plans.PlanCriterion `json:"criteria"`
	ProposeFor   []string              `json:"propose_for"`
	Standing     []standingHoldout     `json:"standing_extra_promises"`
	PastFailures []string              `json:"past_failures"`
	taken        map[string]bool
	claims       map[string]standingHoldout
}

// standingHoldout is a hold-out of the plan a decision reached, as the
// proposer reads it: kept or dropped, a drop with its reason. A proposal
// that no decision reached before a newer round is none.
type standingHoldout struct {
	ID         string `json:"id"`
	State      string `json:"state"`
	Claim      string `json:"claim"`
	DropReason string `json:"drop_reason,omitempty"`
}

// holdoutScope is the ids of p's criteria asked holds not: neither under
// its id nor under the id it replaces with the same promise (samePromise),
// so a criterion moved to another package asks none. With nothing asked,
// every criterion.
func holdoutScope(asked []plans.PlanCriterion, p plans.Plan) []string {
	held := map[string][]plans.PlanCriterion{}
	for _, c := range asked {
		held[c.ID] = append(held[c.ID], c)
	}
	out := []string{}
	for _, c := range p.Criteria {
		was := append(slices.Clone(held[c.ID]), held[c.Replaces]...)
		if !slices.ContainsFunc(was, func(w plans.PlanCriterion) bool { return samePromise(w, c) }) {
			out = append(out, c.ID)
		}
	}
	return out
}

// samePromise tells whether criteria a and b promise the same: alike but
// for their ids, their suites, their tests' names, what they replace and
// the stage stamp, each text with its whitespace folded.
func samePromise(a, b plans.PlanCriterion) bool {
	promise := func(c plans.PlanCriterion) [7]string {
		return [7]string{c.Kind, SingleSpaced(c.Promise), SingleSpaced(c.Claim), SingleSpaced(c.Inputs), SingleSpaced(c.Expected), SingleSpaced(c.Prompt), SingleSpaced(c.Evidence)}
	}
	return promise(a) == promise(b)
}

// foldedClaim is claim as a repeat is measured: its letters and digits in
// lower case, one space between their runs.
func foldedClaim(claim string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(claim), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }), " ")
}

// holdoutIDOf is a proposal's id as its row keeps it.
func holdoutIDOf(id string) string { return strings.ToLower(strings.TrimSpace(id)) }

// HoldoutSystem is the hold-out proposer's rules, the facts of its prompt.
var HoldoutSystem = `Rules:
- Prefer none over a weak one.
- The claim is a plain statement a human can judge true or false at the feature's surface: what it does for a caller through its HTTP API, its command line, its store or the files it writes. State the behaviour, not why it matters.
- An extra promise may come from one of the project's past failures; a gap in the spec itself is drafted from the spec.`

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
