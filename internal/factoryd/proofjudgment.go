package factoryd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// The proof judgment: once the prover's filing is stored, the review model
// judges in one call whether the plan's cards can turn each stored proof
// green, from the spec, the cards, and each proof's claim, test and run at
// main. A run at main alone cannot tell: a proof must fail there. The
// judgment is typed on each row. A broken test is flagged, so it opens at
// the gate without a blind try, and a flagged test that only waits for a
// card's code loses its flag. A criterion the cards cannot meet goes back
// to the planner, its writer, as a replan with the judgment as its
// finding; a hold-out, which the planner never sees, and a criterion whose
// plan takes no replan climb the ladder as a monitor flag case on the plan.

// The judgments and the blockers of a cannot_pass.
const (
	JudgmentCanPass    = "can_pass"
	JudgmentCannotPass = "cannot_pass"
	JudgmentUnclear    = "unclear"

	BlockerOutside     = "outside_the_plan"
	BlockerContradicts = "contradicts_the_plan"
	BlockerBrokenTest  = "broken_test"
)

// maxJudgmentText bounds a judgment's reason and recommendation.
const maxJudgmentText = 400

// ProofJudgmentAnswer is the review model's judgment of a plan's stored
// proofs: one entry for each proof of the input.
type ProofJudgmentAnswer struct {
	Proofs []proofJudged `json:"proofs" desc:"one entry for each proof of the input, in its order"`
}

// proofJudged is one proof's judgment.
type proofJudged struct {
	Proof          string `json:"proof" desc:"the proof's id"`
	Judgment       string `json:"judgment" enum:"can_pass,cannot_pass,unclear" desc:"whether the plan's cards can turn the test green"`
	Blocker        string `json:"blocker,omitempty" enum:"outside_the_plan,contradicts_the_plan,broken_test" desc:"with cannot_pass alone: what stands in the way"`
	Reason         string `json:"reason" max:"maxJudgmentText" desc:"the fact that decides, such as the files the output names and the cards that change none of them"`
	Recommendation string `json:"recommendation,omitempty" max:"maxJudgmentText" desc:"with cannot_pass alone: the one change to the plan or the test you recommend"`
}

// Faults holds the answer to the input's proofs: each judged once, a
// blocker and a recommendation with cannot_pass alone.
func (a ProofJudgmentAnswer) Faults(input any) []string {
	in, _ := input.(proofJudgmentInput)
	var out []string
	seen := map[string]bool{}
	for i, j := range a.Proofs {
		switch {
		case !slices.ContainsFunc(in.Proofs, func(p judgedProof) bool { return p.ID == j.Proof }):
			out = append(out, fmt.Sprintf("proofs[%d].proof: %q is no proof of the input", i, j.Proof))
		case seen[j.Proof]:
			out = append(out, fmt.Sprintf("proofs[%d].proof: %s is judged twice", i, j.Proof))
		}
		seen[j.Proof] = true
		cannot := j.Judgment == JudgmentCannotPass
		if cannot != (j.Blocker != "") {
			out = append(out, fmt.Sprintf("proofs[%d].blocker: set with cannot_pass alone", i))
		}
		if cannot != (strings.TrimSpace(j.Recommendation) != "") {
			out = append(out, fmt.Sprintf("proofs[%d].recommendation: set with cannot_pass alone", i))
		}
	}
	for _, p := range in.Proofs {
		if !seen[p.ID] {
			out = append(out, "proofs: no entry for "+p.ID)
		}
	}
	return out
}

// proofJudgmentInput is the judgment's input: the plan's spec, outline and
// cards, and its stored proofs.
type proofJudgmentInput struct {
	Spec    *Spec         `json:"spec"`
	Outline []string      `json:"outline,omitempty"`
	Cards   []judgedCard  `json:"cards"`
	Proofs  []judgedProof `json:"proofs"`
}

// judgedCard is what a card of the plan will change.
type judgedCard struct {
	Key         string   `json:"key"`
	Title       string   `json:"title"`
	Summary     string   `json:"summary"`
	Brief       string   `json:"brief"`
	Directories []string `json:"directories"`
}

// judgedProof is one stored proof: its claim, its test and its run at
// main, with what its result means; flagged when the run's result did not
// fit its kind.
type judgedProof struct {
	ID          string `json:"id"`
	Origin      string `json:"origin"`
	Claim       string `json:"claim"`
	Inputs      string `json:"inputs,omitempty"`
	Expected    string `json:"expected,omitempty"`
	Path        string `json:"path"`
	Name        string `json:"name"`
	Code        string `json:"code"`
	Result      string `json:"result"`
	ResultMeans string `json:"result_means"`
	Output      string `json:"output"`
	Flagged     bool   `json:"flagged,omitempty"`
}

// proofEntry is a proof's id in the judgment and on the timeline: a
// criterion's id, a hold-out by its entry id.
func proofEntry(pp PlanProof) string { return storedProof(pp).ID }

// judgmentInput is plan p's judgment input over rows.
func judgmentInput(p Plan, rows []PlanProof) proofJudgmentInput {
	in := proofJudgmentInput{Spec: p.Spec, Outline: p.Outline, Cards: []judgedCard{}, Proofs: []judgedProof{}}
	for _, c := range p.Cards {
		in.Cards = append(in.Cards, judgedCard{c.Key, c.Title, c.Summary, c.Brief, c.Directories})
	}
	for _, pp := range rows {
		in.Proofs = append(in.Proofs, judgedProof{ID: proofEntry(pp), Origin: pp.Origin, Claim: pp.Claim, Inputs: pp.Inputs, Expected: pp.Expected,
			Path: pp.Path, Name: pp.Name, Code: pp.Code, Result: pp.Result, ResultMeans: resultMeans[pp.Result], Output: pp.Output, Flagged: pp.Flag != ""})
	}
	return in
}

// judgedMargin is the time a judgment leaves before its activity's
// deadline, so a call cut short ends the judgment and never the prover.
const judgedMargin = 30 * time.Second

// judgeProofs judges plan's stored proofs that carry no judgment yet in
// one call on the review model of the plan's class, stores the judgments
// and settles them (settleJudged) unless the plan's proofs_judged event
// says they are settled: a retry calls no model for rows judged already
// and settles what an earlier try did not. A call that fails, or finds no
// time before ctx's deadline less judgedMargin, leaves the rows as the run
// at main stored them, and the plan's timeline says why.
func (r *Runner) judgeProofs(ctx context.Context, plan Task) error {
	defer beatUntilDone(ctx, "proof judgment")()
	if d, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, d.Add(-judgedMargin))
		defer cancel()
	}
	p, _, err := planOfStore(ctx, r.store, plan.ID, plan.ID)
	if err != nil {
		return err
	}
	rows, err := r.store.PlanProofs(ctx, plan.ID)
	if err != nil {
		return err
	}
	rows = slices.DeleteFunc(rows, func(pp PlanProof) bool { return pp.State != ProofStored })
	unjudged := slices.DeleteFunc(slices.Clone(rows), func(pp PlanProof) bool { return pp.Judgment != "" })
	if alias := r.callModel(plan, policy.PurposeReview); len(unjudged) > 0 && alias != "" {
		answer, err := r.askJudgment(ctx, plan, p, unjudged, alias)
		if err != nil {
			fileAnswerRepair(ctx, r.store, plan, err, "the plan's stored proofs go unjudged")
			r.record(ctx, plan.ID, "proofs_not_judged", map[string]any{"reason": err.Error()})
			return nil
		}
		judged := applyJudgment(unjudged, answer, func(s string) string { return r.untrusted(plan, singleSpaced(s)) })
		if err := r.store.JudgePlanProofs(ctx, plan.ID, judged); err != nil {
			return err
		}
		for _, j := range judged {
			rows[slices.IndexFunc(rows, func(pp PlanProof) bool { return pp.Idx == j.Idx })] = j
		}
	}
	rows = slices.DeleteFunc(rows, func(pp PlanProof) bool { return pp.Judgment == "" })
	if len(rows) == 0 {
		return nil
	}
	events, err := r.store.TaskEvents(ctx, plan.ID, proverEvents)
	if err != nil || slices.ContainsFunc(events, func(e Event) bool { return e.Kind == EventProofsJudged }) {
		return err
	}
	return r.settleJudged(ctx, plan, rows)
}

// askJudgment is the one model call: plan p's spec, outline and cards and
// rows in, on alias, each row's judgment out.
func (r *Runner) askJudgment(ctx context.Context, plan Task, p Plan, rows []PlanProof, alias string) (ProofJudgmentAnswer, error) {
	system, err := prompts.Build("proof-judgment", "")
	if err != nil {
		return ProofJudgmentAnswer{}, err
	}
	answer, _, err := ChatAnswer[ProofJudgmentAnswer](ctx, r.supervisor, plan.ID, alias, r.cfg.Policy().Document.Limits.SupervisorTimeout, system, judgmentInput(p, rows))
	return answer, err
}

// applyJudgment is rows with answer's judgment on each, its texts through
// clean: can_pass clears the flag of a run that only waits for the plan's
// code, all but a test that passed at main; a broken test is flagged, so
// it opens at the gate without a blind try.
func applyJudgment(rows []PlanProof, answer ProofJudgmentAnswer, clean func(string) string) []PlanProof {
	out := slices.Clone(rows)
	for i := range out {
		pp := &out[i]
		j := answer.Proofs[slices.IndexFunc(answer.Proofs, func(j proofJudged) bool { return j.Proof == proofEntry(*pp) })]
		pp.Judgment, pp.Blocker, pp.JudgmentReason, pp.Recommendation = j.Judgment, j.Blocker, clean(j.Reason), clean(j.Recommendation)
		switch {
		case j.Judgment == JudgmentCanPass && pp.Result != proofPassed:
			pp.Flag = ""
		case j.Blocker == BlockerBrokenTest:
			pp.Flag = ProofFlagUnrunnable
		}
	}
	return out
}

// settleJudged takes each proof judged cannot_pass for a reason other than
// a broken test to its writer: the criteria to the planner, as one replan
// of the plan with the judgment as its finding; a hold-out, whose writer
// is the review model that judged it, and a criterion of a plan that takes
// no replan climb the ladder, as the monitor's flag proof_cannot_pass,
// which the proofs_judged event raises on the plan. The event names each
// proof by its id alone, and never a hold-out's words.
func (r *Runner) settleJudged(ctx context.Context, plan Task, judged []PlanProof) error {
	var criteria []PlanProof
	entries, climbs := []map[string]any{}, []string{}
	for _, pp := range judged {
		entries = append(entries, map[string]any{"proof": proofEntry(pp), "judgment": pp.Judgment, "blocker": pp.Blocker})
		switch {
		case pp.Judgment != JudgmentCannotPass || pp.Blocker == BlockerBrokenTest:
		case pp.Origin == ProofOriginCriterion:
			criteria = append(criteria, pp)
		default:
			climbs = append(climbs, proofEntry(pp))
		}
	}
	detail := map[string]any{"judged": entries}
	if len(criteria) > 0 {
		_, err := r.replanPlan(ctx, plan.ID, ReplanAsk{By: FactoryDecider, Comment: ReplanComment(judgmentFinding(criteria))})
		var refused ErrNoReplan
		switch {
		case errors.As(err, &refused):
			detail["replan_refused"] = string(refused)
			for _, pp := range criteria {
				climbs = append(climbs, proofEntry(pp))
			}
		case err != nil:
			return err
		default:
			detail["replanned"] = true
		}
	}
	detail["climbs"] = climbs
	r.timeline.recordEvent(ctx, plan.ID, EventProofsJudged, detail)
	return nil
}

// judgmentFinding is the planner's finding on criteria its cards cannot
// meet: each criterion by its id, the blocker, the reason and the
// recommendation, never the test's code or output, which stay blind.
func judgmentFinding(criteria []PlanProof) string {
	var b strings.Builder
	b.WriteString("After the prover's tests ran at main, the review model judged them against this plan's cards. The cards cannot meet these criteria:\n")
	for _, pp := range criteria {
		fmt.Fprintf(&b, "- %s (%s): %s It recommends: %s\n", pp.Criterion, pp.Blocker, sentence(pp.JudgmentReason), sentence(pp.Recommendation))
	}
	b.WriteString("Change the cards so that they meet each criterion, or change the criterion.")
	return b.String()
}

// judgedOutput bounds the end of a proof's output at main that its
// case's account carries.
const judgedOutput = 1 << 10

// JudgedFacts are the facts of the case of proof pp's flag
// proof_cannot_pass: its promise, what its run at main showed with the
// judgment, the reason the review model found and its recommendation, each
// a line of the case's face, and judgment, the whole account with the end
// of the run's output, which the project agent's statement carries.
func JudgedFacts(pp PlanProof) map[string]any {
	promise := "The promise: "
	if pp.Origin == ProofOriginHoldout {
		promise = "The extra promise: "
	}
	promise += "\u201c" + strings.TrimRight(singleSpaced(pp.Claim), ".") + "\u201d."
	happened := strings.TrimSpace(pp.AtMain() + " " + pp.Judged())
	found := "The review model found: " + sentence(pp.JudgmentReason)
	account := fmt.Sprintf("%s %s %s It recommends: %s Its output at main ends:\n%s",
		promise, happened, found, sentence(pp.Recommendation), textutil.Tail(pp.Output, judgedOutput))
	return map[string]any{"promise": promise, "happened": happened, "found": found, "recommendation": pp.Recommendation, "judgment": account}
}

// blockerWords say what stands in the way of a cannot_pass.
var blockerWords = map[string]string{
	BlockerOutside:     "it needs a change in code that no card of the plan changes",
	BlockerContradicts: "a card of the plan makes its claim false",
	BlockerBrokenTest:  "the test itself is broken",
}

// JudgedLine is pp's judgment as a human reads it beside the proof: the
// judgment, and the fact the review model found when it judged that the
// cards cannot make the test pass; "" for none.
func (pp PlanProof) JudgedLine() string {
	if pp.Judgment != JudgmentCannotPass {
		return pp.Judged()
	}
	return pp.Judged() + " " + sentence(pp.JudgmentReason)
}

// Judged is pp's judgment as one sentence a human reads; "" for none.
func (pp PlanProof) Judged() string {
	switch pp.Judgment {
	case JudgmentCanPass:
		return "The review model judged that the plan's cards can make it pass."
	case JudgmentCannotPass:
		return "The review model judged that the plan's cards cannot make it pass: " + blockerWords[pp.Blocker] + "."
	case JudgmentUnclear:
		return "The review model could not judge whether the plan's cards can make it pass."
	}
	return ""
}

// judgedStep is a proofs_judged event's step: the judgments by count, and
// whether the criteria the cards cannot meet went back to the planner. Its
// state is the ids that climb, each a proof_cannot_pass flag.
func judgedStep(s DigestStep, e Event) DigestStep {
	var d struct {
		Judged []struct {
			Judgment string `json:"judgment"`
		} `json:"judged"`
		Climbs    []string `json:"climbs"`
		Replanned bool     `json:"replanned"`
		Refused   string   `json:"replan_refused"`
	}
	b, err := json.Marshal(e.Detail)
	if err == nil {
		err = json.Unmarshal(b, &d)
	}
	s.Kind, s.Actor = "judged", FactoryDecider
	if err != nil {
		s.Outcome = "unreadable detail"
		return s
	}
	n := map[string]int{}
	for _, j := range d.Judged {
		n[j.Judgment]++
	}
	var parts []string
	for _, k := range []string{JudgmentCanPass, JudgmentCannotPass, JudgmentUnclear} {
		if n[k] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n[k], k))
		}
	}
	switch {
	case d.Replanned:
		parts = append(parts, "the plan went back to its planner")
	case d.Refused != "":
		parts = append(parts, "the plan took no replan")
	}
	s.Outcome, s.state = strings.Join(parts, ", "), strings.Join(d.Climbs, " ")
	return s
}
