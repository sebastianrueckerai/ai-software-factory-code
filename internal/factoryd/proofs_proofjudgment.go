package factoryd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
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
	Spec    *plans.Spec   `json:"spec"`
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

// JudgmentInput is plan p's judgment input over rows.
func JudgmentInput(p plans.Plan, rows []PlanProof) proofJudgmentInput {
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
// and settles them (settleJudged) unless the plan's proofs_judged event of
// this revision says they are settled: a retry calls no model for rows
// judged already and settles what an earlier try did not, and the prover
// pass runs it for a plan whose judgment never ran. A call that fails, or
// finds no time before ctx's deadline less judgedMargin, leaves the rows
// as the run at main stored them, the plan's timeline says why, and the
// prover pass judges them later.
func (r *proofs) judgeProofs(ctx context.Context, plan kernel.Task) error {
	defer beatUntilDone(ctx, "proof judgment")()
	if d, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, d.Add(-judgedMargin))
		defer cancel()
	}
	p, revision, err := planOfStore(ctx, r.store, plan.ID, plan.ID)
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
		answer, err := r.AskJudgment(ctx, plan, p, unjudged, alias)
		if err != nil {
			FileAnswerRepair(ctx, r.store, plan, err, "the plan's stored proofs go unjudged")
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
	if err != nil {
		return err
	}
	replanned := false
	for _, e := range events {
		if e.Kind != kernel.EventProofsJudged {
			continue
		}
		if judgedRevision(e) == revision {
			return nil // this revision's judgment is settled
		}
		replanned = replanned || e.Detail["replanned"] == true
	}
	return r.settleJudged(ctx, plan, rows, revision, replanned)
}

// judgedRevision is the plan revision a proofs_judged event settled, 0
// for an event of before the field.
func judgedRevision(e kernel.Event) int {
	if n, ok := e.Detail["revision"].(float64); ok {
		return int(n)
	}
	return 0
}

// AskJudgment is the one model call: plan p's spec, outline and cards and
// rows in, on alias, each row's judgment out.
func (r *proofs) AskJudgment(ctx context.Context, plan kernel.Task, p plans.Plan, rows []PlanProof, alias string) (ProofJudgmentAnswer, error) {
	system, err := prompts.Build("proof-judgment", "")
	if err != nil {
		return ProofJudgmentAnswer{}, err
	}
	answer, _, err := ChatAnswer[ProofJudgmentAnswer](ctx, r.supervisor, plan.ID, alias, r.cfg.Policy().Document.Limits.SupervisorTimeout, system, JudgmentInput(p, rows))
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
// is the review model that judged it, a criterion of a plan that takes no
// replan, and every criterion once a judgment of this plan asked a replan
// already (replanned), so one wrong cannot_pass costs one planner round
// and no loop, climb the ladder, as the monitor's flag proof_cannot_pass,
// which the proofs_judged event raises on the plan. The event carries the
// revision it settles and names each proof by its id alone, never a
// hold-out's words.
func (r *proofs) settleJudged(ctx context.Context, plan kernel.Task, judged []PlanProof, revision int, replanned bool) error {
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
	detail := map[string]any{"judged": entries, "revision": revision}
	if len(criteria) > 0 && replanned {
		// the planner had its round on a judgment of this plan already
		detail["replan_spent"] = true
		for _, pp := range criteria {
			climbs = append(climbs, proofEntry(pp))
		}
		criteria = nil
	}
	if len(criteria) > 0 {
		_, err := r.replanPlan(ctx, plan.ID, ReplanAsk{By: kernel.FactoryDecider, Comment: ReplanComment(judgmentFinding(criteria))})
		var refused plans.ErrNoReplan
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
	r.timeline.RecordEvent(ctx, plan.ID, kernel.EventProofsJudged, detail)
	return nil
}

// judgmentFinding is the planner's finding on criteria its cards cannot
// meet: each criterion by its id, the blocker, the reason and the
// recommendation, never the test's code or output, which stay blind.
func judgmentFinding(criteria []PlanProof) string {
	var b strings.Builder
	b.WriteString("After the prover's tests ran at main, the review model judged them against this plan's cards. The cards cannot meet these criteria:\n")
	for _, pp := range criteria {
		fmt.Fprintf(&b, "- %s (%s): %s It recommends: %s\n", pp.Criterion, pp.Blocker, textutil.Sentence(pp.JudgmentReason), textutil.Sentence(pp.Recommendation))
	}
	b.WriteString("Change the cards so that they meet each criterion, or change the criterion.")
	return b.String()
}

// judgedOutput bounds the end of a proof's output at main that its
// case's account carries.
const judgedOutput = 1 << 10

// maxJudgedAccount bounds the whole account of a case's proofs.
const maxJudgedAccount = 8 << 10

// JudgedFacts are the facts of the one case of plan proofs the plan's
// cards cannot make pass, the flag proof_cannot_pass: one line for each
// proof, with its promise, what its run at main showed with the judgment,
// the reason the review model found and its recommendation; promises,
// happened and found are those lines by part, each a line of the case's
// face; holdouts are the extra promises among them by their rows, which
// drop_promise drops; and judgment is the whole account, with the end of
// each run's output, which the project agent's statement carries.
func JudgedFacts(proofs []PlanProof) map[string]any {
	promises, happened, found, lines, recommends, holdouts := []string{}, []string{}, []string{}, []string{}, []string{}, []int{}
	var account strings.Builder
	for _, pp := range proofs {
		claim := "\u201c" + strings.TrimRight(singleSpaced(pp.Claim), ".") + "\u201d"
		promise := "The promise: " + claim + "."
		if pp.Origin == ProofOriginHoldout {
			promise = "The extra promise: " + claim + "."
			holdouts = append(holdouts, pp.Idx)
		}
		ran := strings.TrimSpace(pp.AtMain() + " " + pp.Judged())
		if len(proofs) > 1 {
			// one case carries every proof, so each line names its own
			ran = claim + ": " + ran
		}
		its := "The review model found: " + textutil.Sentence(pp.JudgmentReason)
		asks := "It recommends: " + textutil.Sentence(pp.Recommendation)
		promises, happened, found = append(promises, promise), append(happened, ran), append(found, its)
		recommends = append(recommends, textutil.Sentence(pp.Recommendation))
		lines = append(lines, strings.Join([]string{promise, ran, its, asks}, " "))
		fmt.Fprintf(&account, "%s %s %s %s Its output at main ends:\n%s\n", promise, ran, its, asks, textutil.Tail(pp.Output, judgedOutput))
	}
	return map[string]any{"promises": promises, "happened": happened, "found": found, "lines": lines,
		"recommendations": recommends, "holdouts": holdouts,
		"judgment": textutil.Truncate(strings.TrimRight(account.String(), "\n"), maxJudgedAccount)}
}

// dropPromises takes every extra promise case f names off plan t for
// in.By (ActDropPromise): each row moves to dropped, as the human's drop
// of a proposal does, so the criteria gate neither runs its test nor
// waits for it, and the plan keeps its other promises. A row dropped
// already is left as it is, so a second press changes nothing.
func (r *proofs) dropPromises(ctx context.Context, t kernel.Task, f CaseFacts, in ActInput) ([]CaseAction, error) {
	var dropped []string
	for _, idx := range f.Holdouts {
		did, err := r.store.DropPlanProof(ctx, t.ID, idx)
		if errors.Is(err, ErrNoHoldout) {
			return nil, ErrActRefused(fmt.Sprintf("plan %s holds no extra promise %s any more: settle the ask", ShownName(t), holdoutEntry(idx)))
		}
		if err != nil {
			return nil, err
		}
		if !did {
			continue
		}
		dropped = append(dropped, holdoutEntry(idx))
		r.timeline.RecordEvent(ctx, t.ID, kernel.EventHoldoutDecided,
			map[string]any{"index": idx, "verb": "drop", "by": in.By, "reason": judgmentDropReason})
	}
	if len(dropped) == 0 {
		return []CaseAction{{Action: ActDropPromise, Result: "Every extra promise of this ask was off the plan already."}}, nil
	}
	return []CaseAction{{Action: ActDropPromise, Args: map[string]any{"holdouts": dropped},
		Result: fmt.Sprintf("Took %s off plan %s: no test of them runs at the gate.",
			textutil.Plural(len(dropped), "extra promise", "extra promises"), ShownName(t))}}, nil
}

// judgmentDropReason is the reason a drop of the judgment's ask records.
const judgmentDropReason = "the review model judged that the plan's cards cannot make its test pass"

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
	return pp.Judged() + " " + textutil.Sentence(pp.JudgmentReason)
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
func judgedStep(s DigestStep, e kernel.Event) DigestStep {
	var d struct {
		Judged []struct {
			Judgment string `json:"judgment"`
		} `json:"judged"`
		Climbs    []string `json:"climbs"`
		Replanned bool     `json:"replanned"`
		Refused   string   `json:"replan_refused"`
		Spent     bool     `json:"replan_spent"`
	}
	b, err := json.Marshal(e.Detail)
	if err == nil {
		err = json.Unmarshal(b, &d)
	}
	s.Kind, s.Actor = "judged", kernel.FactoryDecider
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
	case d.Spent:
		parts = append(parts, "a judgment of this plan had its planner round already")
	}
	s.Outcome, s.state = strings.Join(parts, ", "), strings.Join(d.Climbs, " ")
	return s
}
