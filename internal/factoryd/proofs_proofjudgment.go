package factoryd

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// The proof judgment: once the prover's filing is stored, the review model
// judges in one call whether the plan's cards can turn each stored proof
// green, from the spec, the cards, and each proof's claim, test and run at
// main with what that run means (PlanProof.Means). A run at main alone
// cannot tell: main lacks the stage's work, or holds what its foundation
// built, and a test that passes there may assert nothing. The judgment is
// typed on each row. A test the judgment finds at fault, broken or
// asserting what its claim does not say, goes back to its writer, the
// prover, once (settleJudged); judged so again, a broken test opens at the
// gate without a blind try (criterionRun.noTry), and the other is settled
// as one the cards contradict. A criterion the cards cannot meet goes back
// to the planner, its writer, as a replan with the judgment as its
// finding; a hold-out, the human's and no planner's to change, and a criterion whose
// plan takes no replan climb the ladder as a monitor flag case on the plan.

// ProofJudgmentAnswer is the review model's judgment of a plan's stored
// proofs: one entry for each proof of the input.
type ProofJudgmentAnswer struct {
	Proofs []proofJudged `json:"proofs" desc:"one entry for each proof of the input, in its order"`
}

// proofJudged is one proof's judgment.
type proofJudged struct {
	Proof          string `json:"proof" desc:"the proof's id"`
	Judgment       string `json:"judgment" enum:"can_pass,cannot_pass,unclear" desc:"whether the plan's cards can turn the test green"`
	Blocker        string `json:"blocker,omitempty" enum:"outside_the_plan,contradicts_the_plan,broken_test,beyond_the_claim" desc:"with cannot_pass alone: what stands in the way"`
	Reason         string `json:"reason" max:"maxJudgmentText" desc:"the fact that decides, such as the files the output names and the cards that change none of them"`
	Recommendation string `json:"recommendation,omitempty" max:"maxJudgmentText" desc:"with cannot_pass alone: the one change to the plan or the test you recommend"`
	Asserts        string `json:"asserts,omitempty" enum:"claim,nothing" desc:"with a proof whose result is passed and that names no artifact, and only then: claim when the test fails on code that breaks its claim, nothing when it would pass whatever the code did"`
}

// Faults holds the answer to the input's proofs: each judged once, a
// blocker and a recommendation with cannot_pass alone.
func (a ProofJudgmentAnswer) Faults(input any) []prompts.Fault {
	in, _ := input.(proofJudgmentInput)
	var out []prompts.Fault
	seen := map[string]bool{}
	for i, j := range a.Proofs {
		switch {
		case !slices.ContainsFunc(in.Proofs, func(p judgedProof) bool { return p.ID == j.Proof }):
			out = append(out, prompts.Fault{Line: fmt.Sprintf("proofs[%d].proof: %q is no proof of the input", i, j.Proof)})
		case seen[j.Proof]:
			out = append(out, prompts.Fault{Line: fmt.Sprintf("proofs[%d].proof: %s is judged twice", i, j.Proof)})
		}
		seen[j.Proof] = true
		cannot := j.Judgment == gateresults.JudgmentCannotPass
		if cannot != (j.Blocker != "") {
			out = append(out, prompts.Fault{Line: fmt.Sprintf("proofs[%d].blocker: set with cannot_pass alone", i)})
		}
		if cannot != (strings.TrimSpace(j.Recommendation) != "") {
			out = append(out, prompts.Fault{Line: fmt.Sprintf("proofs[%d].recommendation: set with cannot_pass alone", i)})
		}
		if k := slices.IndexFunc(in.Proofs, func(p judgedProof) bool { return p.ID == j.Proof }); k >= 0 && in.Proofs[k].passed() != (j.Asserts != "") {
			out = append(out, prompts.Fault{Line: fmt.Sprintf("proofs[%d].asserts: set with a proof whose result is passed and that names no artifact alone", i)})
		}
	}
	for _, p := range in.Proofs {
		if !seen[p.ID] {
			out = append(out, prompts.Fault{Line: "proofs: no entry for " + p.ID})
		}
	}
	return out
}

// proofJudgmentInput is the judgment's input: the plan's spec, its stages
// up to the running one of a plan of more than one, its cards, and its
// stored proofs.
type proofJudgmentInput struct {
	Spec   *plans.Spec   `json:"spec"`
	Stages []plans.Stage `json:"stages,omitempty"`
	Cards  []judgedCard  `json:"cards"`
	Proofs []judgedProof `json:"proofs"`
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
// main, with what its result means.
type judgedProof struct {
	ID          string `json:"id"`
	Origin      string `json:"origin"`
	Claim       string `json:"claim"`
	Inputs      string `json:"inputs,omitempty"`
	Expected    string `json:"expected,omitempty"`
	Path        string `json:"path"`
	Name        string `json:"name"`
	Code        string `json:"code"`
	Artifact    string `json:"artifact,omitempty"`
	Result      string `json:"result"`
	ResultMeans string `json:"result_means"`
	Output      string `json:"output"`
}

// passed says p's test passed at main and writes no artifact
// (PlanProof.PassedAtMain): its answer says what it asserts.
func (p judgedProof) passed() bool {
	return gateresults.PlanProof{Result: p.Result, Artifact: p.Artifact}.PassedAtMain()
}

// proofEntry is a proof's id in the judgment and on the timeline: a
// criterion's id, a hold-out by its entry id.
func proofEntry(pp gateresults.PlanProof) string { return storedProof(pp).ID }

// JudgmentInput is plan p's judgment input over rows. The stages ahead
// stay out: every proof runs at the running stage's gate, whose head holds
// none of their work.
func JudgmentInput(p plans.Plan, rows []gateresults.PlanProof) proofJudgmentInput {
	stages := slices.DeleteFunc(slices.Clone(p.Stages), func(s plans.Stage) bool { return stageState(p, s.ID) == stageAhead })
	in := proofJudgmentInput{Spec: p.Spec, Stages: stages, Cards: []judgedCard{}, Proofs: []judgedProof{}}
	for _, c := range p.Cards {
		in.Cards = append(in.Cards, judgedCard{c.Key, c.Title, c.Summary, c.Brief, c.Directories})
	}
	for _, pp := range rows {
		in.Proofs = append(in.Proofs, judgedProof{ID: proofEntry(pp), Origin: pp.Origin, Claim: pp.Claim, Inputs: pp.Inputs, Expected: pp.Expected,
			Path: pp.Path, Name: pp.Name, Code: pp.Code, Artifact: pp.Artifact, Result: pp.Result, ResultMeans: pp.Means(), Output: pp.Output})
	}
	return in
}

// maxJudgments bounds the judgments of one plan revision that get no
// answer: past them the revision's judgment has ended (judgmentDue).
const maxJudgments = 3

// judgmentDue says a judgment of plan's stored proofs of revision may
// still come, on alias, the review model of the plan's class: the plan
// is open, the policy names that model, and fewer than maxJudgments of
// the revision's judgments got no answer. The one read the judgment and
// the criteria gate's wait share.
func (r *proofs) judgmentDue(ctx context.Context, plan kernel.Task, revision int) (alias string, due bool, err error) {
	if ended, err := r.planEnded(ctx, plan.ID); err != nil || ended != "" {
		return "", false, err
	}
	if alias = r.callModel(plan, policy.PurposeReview); alias == "" {
		return "", false, nil
	}
	events, err := r.store.TaskEvents(ctx, plan.ID, proverEvents)
	if err != nil {
		return "", false, err
	}
	failed := 0
	for _, e := range events {
		if e.Kind == kernel.EventProofsNotJudged && detailNumber(e.Detail["revision"]) == revision {
			failed++
		}
	}
	return alias, failed < maxJudgments, nil
}

// judgedMargin is the time a judgment leaves before its activity's
// deadline, so a call cut short ends the judgment and never the prover.
const judgedMargin = 30 * time.Second

// judgeProofs judges plan's stored proofs that carry no judgment yet in
// one call on the review model of the plan's class, stores the judgments
// and settles each judged row no proofs_judged event of this revision
// names (settleJudged), so a store later in the same revision settles its
// own, but an old label (oldLabel), which counts only once the prover's run
// ran its test again (RunFiledProofs): a retry calls no model for rows
// judged already and settles what an earlier try did not, and the prover
// pass runs it for a plan whose judgment never ran. A row unjudged is one
// with no judgment, or a test that passed at main with no answer of what
// it asserts (unjudgedProof). A call that fails, or finds no time before
// ctx's deadline less judgedMargin, leaves the rows as the run at main
// stored them, a proofs_not_judged event of the revision says why, and
// the prover pass judges them later, while the judgment is due
// (judgmentDue). sent says the settlement sent a test back to the prover.
func (r *proofs) judgeProofs(ctx context.Context, plan kernel.Task) (sent bool, err error) {
	defer beatUntilDone(ctx, "proof judgment")()
	if d, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, d.Add(-judgedMargin))
		defer cancel()
	}
	p, revision, err := planOfStore(ctx, r.store, plan.ID, plan.ID)
	if err != nil {
		return false, err
	}
	rows, err := r.store.PlanProofs(ctx, plan.ID)
	if err != nil {
		return false, err
	}
	rows = slices.DeleteFunc(rows, func(pp gateresults.PlanProof) bool { return pp.State != gateresults.ProofStored })
	unjudged := slices.DeleteFunc(slices.Clone(rows), func(pp gateresults.PlanProof) bool { return !unjudgedProof(pp) })
	alias, due := "", false
	if len(unjudged) > 0 {
		if alias, due, err = r.judgmentDue(ctx, plan, revision); err != nil {
			return false, err
		}
	}
	if due {
		answer, err := r.AskJudgment(ctx, plan, p, unjudged, alias)
		if err != nil {
			FileAnswerRepair(ctx, r.store, plan, err, "the plan's stored proofs go unjudged")
			r.timeline.RecordEvent(ctx, plan.ID, kernel.EventProofsNotJudged, map[string]any{"reason": err.Error(), "revision": revision})
			return false, nil
		}
		judged := applyJudgment(unjudged, answer, func(s string) string { return r.untrusted(plan, SingleSpaced(s)) })
		if err := r.store.JudgePlanProofs(ctx, plan.ID, judged); err != nil {
			return false, err
		}
		for _, j := range judged {
			rows[slices.IndexFunc(rows, func(pp gateresults.PlanProof) bool { return pp.Idx == j.Idx })] = j
		}
	}
	rows = slices.DeleteFunc(rows, func(pp gateresults.PlanProof) bool { return pp.Judgment == "" })
	if len(rows) == 0 {
		return false, nil
	}
	events, err := r.store.TaskEvents(ctx, plan.ID, proverEvents)
	if err != nil {
		return false, err
	}
	replanned := slices.ContainsFunc(events, func(e kernel.Event) bool {
		return e.Kind == kernel.EventProofsJudged && detailNumber(e.Detail["revision"]) != revision && e.Detail["replanned"] == true
	})
	settled, ran := proofRevisions(events)
	rows = slices.DeleteFunc(rows, func(pp gateresults.PlanProof) bool {
		at, ok := settled[settledKey(proofEntry(pp), pp.Repairs)]
		return ok && at == revision || oldLabel(pp, settled, ran, revision)
	})
	if len(rows) == 0 {
		return false, nil // each of this revision's judgments is settled
	}
	return r.settleJudged(ctx, plan, rows, revision, replanned)
}

// settledProofs are the proofs proofs_judged event e settled, by their
// entry ids (proofEntry) and repairs (settledKey).
func settledProofs(e kernel.Event) []string {
	var out []string
	entries, _ := e.Detail["judged"].([]any)
	for _, entry := range entries {
		if m, ok := entry.(map[string]any); ok {
			if id, ok := m["proof"].(string); ok {
				out = append(out, settledKey(id, detailNumber(m["repairs"])))
			}
		}
	}
	return out
}

// proofRevisions are, of a plan's events, the newest revision that settled
// each proof's judgment (proofs_judged), by its settledKey, 0 for an event
// of before the field, and the newest that ran each proof's test at main
// (proofs_filed with a run), by its entry id.
func proofRevisions(events []kernel.Event) (settled, ran map[string]int) {
	settled, ran = map[string]int{}, map[string]int{}
	for _, e := range events {
		revision := detailNumber(e.Detail["revision"])
		switch e.Kind {
		case kernel.EventProofsJudged:
			for _, key := range settledProofs(e) {
				settled[key] = max(settled[key], revision)
			}
		case kernel.EventProofsFiled:
			entries, _ := e.Detail["proofs"].([]any)
			for _, entry := range entries {
				m, _ := entry.(map[string]any)
				if id, _ := m["criterion"].(string); e.Detail["run"] != nil {
					ran[id] = max(ran[id], revision)
				}
			}
		}
	}
	return settled, ran
}

// oldLabel says pp's label cannot_pass judges the code of a revision before
// revision: an earlier one settled it, and revision neither settled it nor
// ran its test again.
func oldLabel(pp gateresults.PlanProof, settled, ran map[string]int, revision int) bool {
	at, ok := settled[settledKey(proofEntry(pp), pp.Repairs)]
	return ok && at < revision && ran[proofEntry(pp)] < revision && pp.Judgment == gateresults.JudgmentCannotPass
}

// proofRows is what the store's proofs part answers beside the shared
// Store: it moves a plan's stored proofs back to their prover, with the
// note of the answer that sent them ("" for the judgment's), and it stores
// the new run of a stored test that ran again as it is.
type proofRows interface {
	SendBackPlanProofs(ctx context.Context, id string, idxs []int, note string) error
	RerunPlanProofs(ctx context.Context, id string, ran []gateresults.PlanProof) error
}

// settledKey names the judgment of proof entry after its repairs: the
// test the prover filed again after a repair is a judgment of its own.
func settledKey(entry string, repairs int) string { return fmt.Sprintf("%s %d", entry, repairs) }

// AskJudgment is the one model call: plan p's spec, outline and cards and
// rows in, on alias, each row's judgment out.
func (r *proofs) AskJudgment(ctx context.Context, plan kernel.Task, p plans.Plan, rows []gateresults.PlanProof, alias string) (ProofJudgmentAnswer, error) {
	system, err := prompts.Build("proof-judgment", "")
	if err != nil {
		return ProofJudgmentAnswer{}, err
	}
	answer, _, err := ChatAnswer[ProofJudgmentAnswer](ctx, r.supervisor, plan.ID, alias, r.cfg.Policy().Document.Limits.SupervisorTimeout, system, JudgmentInput(p, rows))
	return answer, err
}

// applyJudgment is rows with answer's judgment on each, its texts through
// clean.
func applyJudgment(rows []gateresults.PlanProof, answer ProofJudgmentAnswer, clean func(string) string) []gateresults.PlanProof {
	out := slices.Clone(rows)
	for i := range out {
		pp := &out[i]
		j := answer.Proofs[slices.IndexFunc(answer.Proofs, func(j proofJudged) bool { return j.Proof == proofEntry(*pp) })]
		pp.Judgment, pp.Blocker, pp.JudgmentReason, pp.Recommendation, pp.Asserts = j.Judgment, j.Blocker, clean(j.Reason), clean(j.Recommendation), j.Asserts
	}
	return out
}

// settleJudged takes each proof judged cannot_pass to its writer. A test
// at fault, broken_test or beyond_the_claim, goes back to the prover, who
// wrote both a criterion's and a hold-out's, once (Repairs): its row is
// owed again (SendBackPlanProofs), the proofs_sent_back event names it, and
// it reaches neither the planner nor the ladder; sent says one went back.
// Judged so again, a broken test opens at the gate without a blind try,
// and one beyond its claim is settled as one the cards contradict: the
// criteria to the planner, as one replan of the plan with the judgment as
// its finding; a hold-out, whose writer is the review model that judged
// it, a criterion of a plan that takes no replan, and every criterion once
// a judgment of this plan asked a replan already (replanned), so one wrong
// cannot_pass costs one planner round and no loop, climb the ladder, as
// the monitor's flag proof_cannot_pass, which the proofs_judged event
// raises on the plan. Both events carry the revision they settle and name
// each proof by its id alone, never a hold-out's words.
func (r *proofs) settleJudged(ctx context.Context, plan kernel.Task, judged []gateresults.PlanProof, revision int, replanned bool) (sent bool, err error) {
	var criteria []gateresults.PlanProof
	var back []int
	entries, climbs, backIDs := []map[string]any{}, []string{}, []string{}
	for _, pp := range judged {
		entry := map[string]any{"proof": proofEntry(pp), "judgment": pp.Judgment, "blocker": pp.Blocker}
		if pp.Repairs > 0 {
			entry["repairs"] = pp.Repairs
		}
		entries = append(entries, entry)
		atFault := pp.Blocker == gateresults.BlockerBrokenTest || pp.Blocker == gateresults.BlockerBeyond
		switch {
		case pp.Judgment != gateresults.JudgmentCannotPass:
		case atFault && pp.Repairs == 0:
			back, backIDs = append(back, pp.Idx), append(backIDs, proofEntry(pp))
		case pp.Blocker == gateresults.BlockerBrokenTest:
		case pp.Origin == gateresults.ProofOriginCriterion:
			criteria = append(criteria, pp)
		default:
			climbs = append(climbs, proofEntry(pp))
		}
	}
	if len(back) > 0 {
		if err := r.rows.SendBackPlanProofs(ctx, plan.ID, back, ""); err != nil {
			return false, err
		}
		r.timeline.RecordEvent(ctx, plan.ID, kernel.EventProofsSentBack, map[string]any{"proofs": backIDs, "revision": revision})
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
			return false, err
		default:
			detail["replanned"] = true
		}
	}
	detail["climbs"] = climbs
	r.timeline.RecordEvent(ctx, plan.ID, kernel.EventProofsJudged, detail)
	return len(back) > 0, nil
}

// judgmentFinding is the planner's finding on criteria its cards cannot
// meet: each criterion by its id, the blocker, the reason and the
// recommendation, never the test's code or output, which stay blind.
func judgmentFinding(criteria []gateresults.PlanProof) string {
	var b strings.Builder
	b.WriteString("After the prover's tests ran at main, the review model judged them against this plan's cards. The cards cannot meet these criteria:\n")
	for _, pp := range criteria {
		fmt.Fprintf(&b, "- %s (%s): %s It recommends: %s\n", pp.Criterion, pp.Blocker, textutil.Sentence(pp.JudgmentReason), textutil.Sentence(pp.Recommendation))
	}
	b.WriteString("Change the cards so that they meet each criterion, or change the criterion.")
	return b.String()
}

// JudgedOutput bounds the end of a proof's output at main that its
// case's account carries.
const JudgedOutput = 1 << 10

// MaxJudgedAccount bounds the whole account of a case's proofs.
const MaxJudgedAccount = 8 << 10

// dropPromises takes the extra promises of case f that in names by
// number (cases.DropHoldouts) off the plan of case task t, the plan itself
// or one of its cards, for in.By (ActDropPromise): each row moves to
// dropped, as the human's drop of a proposal does, so the criteria gate
// neither runs its test nor waits for it, and the plan keeps its other
// promises. A row dropped already is left as it is, so a second press
// changes nothing, and so is one a criteria gate found met, which the
// result names by its number and claim. The ask's promises in names none
// of stay on the plan, and the result says so: the answer ends the ask. A dropped row
// whose test the gate opened is on the card's branch, and the card's next
// session reads in its brief that it deletes it (droppedOpened), as after
// a human's drop on the plan's card.
func (r *proofs) dropPromises(ctx context.Context, t kernel.Task, f cases.CaseFacts, in ActInput) ([]cases.CaseAction, error) {
	t, reason, rows, err := r.dropRows(ctx, t)
	if err != nil {
		return nil, err
	}
	named, _ := cases.DropHoldouts(in.Res.Args)
	var dropped []int
	var took, met []string
	tests := 0
	for _, idx := range named {
		did, err := r.store.DropPlanProof(ctx, t.ID, idx, reason)
		pp, _ := holdoutRow(rows, idx)
		switch {
		case errors.Is(err, ErrNoHoldout):
			return nil, ErrActRefused(fmt.Sprintf("plan %s holds no extra promise %s any more: settle the ask", cases.ShownName(t), cases.HoldoutName(idx)))
		case errors.Is(err, ErrHoldoutMet):
			met = append(met, cases.HoldoutName(idx)+" "+holdoutClaim(pp))
			continue
		}
		if err != nil {
			return nil, err
		}
		if !did {
			continue
		}
		dropped = append(dropped, idx)
		took = append(took, cases.HoldoutName(idx)+" "+holdoutClaim(pp))
		if pp.State == gateresults.ProofOpened {
			tests++
		}
		r.timeline.RecordEvent(ctx, t.ID, kernel.EventHoldoutDecided,
			map[string]any{"index": idx, "verb": "drop", "by": in.By, "reason": reason})
	}
	did := cases.CaseAction{Action: cases.ActDropPromise, Result: dropWords("Took", t, took, tests, met, staying(f, rows, named))}
	if len(dropped) > 0 {
		did.Args = map[string]any{"holdouts": dropped}
	}
	return []cases.CaseAction{did}, nil
}

// returnTests sends the tests of the extra promises of case f that in
// names by number (cases.DropHoldouts) back to the prover, their writer,
// for in.By with in's note (ActReturnTest), as the judgment sends back a
// test at fault (settleJudged): each row moves from stored to okayed with
// one more repair and the note, the proofs_sent_back event names it and
// who sent it, and the prover owes its test again (RunFiledProofs,
// proverReopens), whose next brief carries the note (ProverGuide). A test
// goes back once, so a row that went back already refuses the answer, as
// does one not stored and a number the plan does not hold, before any row
// moves. The ask's promises in names none of stay as they are, and the
// result says so: the answer ends the ask.
func (r *proofs) returnTests(ctx context.Context, t kernel.Task, f cases.CaseFacts, in ActInput) ([]cases.CaseAction, error) {
	_, revision, err := planOfStore(ctx, r.store, t.ID, t.ID)
	if err != nil {
		return nil, err
	}
	rows, err := r.store.PlanProofs(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	named, _ := cases.DropHoldouts(in.Res.Args)
	var back []int
	var ids, sent []string
	for _, idx := range named {
		pp, ok := holdoutRow(rows, idx)
		name := cases.HoldoutName(idx)
		switch {
		case !ok:
			return nil, ErrActRefused(fmt.Sprintf("plan %s holds no extra promise %s any more: settle the ask", cases.ShownName(t), name))
		case pp.Repairs > 0:
			return nil, ErrActRefused(name + "'s test went back to the prover once already: send the plan back (`" + cases.ActReplan + "`) or drop the promise (`" + cases.ActDropPromise + "`)")
		case pp.State == gateresults.ProofDropped:
			return nil, ErrActRefused(name + " is off the plan already, so no test of it goes back: settle the ask")
		case pp.State == gateresults.ProofOpened:
			return nil, ErrActRefused(name + "'s test is open at the gate already, so it cannot go back: send the plan back (`" + cases.ActReplan + "`) or drop the promise (`" + cases.ActDropPromise + "`)")
		case pp.State != gateresults.ProofStored:
			return nil, ErrActRefused(name + " has no stored test, as the prover still owes it: settle the ask")
		}
		back, ids, sent = append(back, idx), append(ids, proofEntry(pp)), append(sent, name+" "+holdoutClaim(pp))
	}
	note := strings.TrimSpace(in.Res.Note)
	if err := r.rows.SendBackPlanProofs(ctx, t.ID, back, note); err != nil {
		return nil, err
	}
	r.timeline.RecordEvent(ctx, t.ID, kernel.EventProofsSentBack, map[string]any{"proofs": ids, "revision": revision, "by": in.By})
	return []cases.CaseAction{{Action: cases.ActReturnTest, Args: map[string]any{"holdouts": back},
		Result: returnWords(t, sent, staying(f, rows, named))}}, nil
}

// returnWords is returnTests' result on plan p: the extra promises whose
// tests went back, with their claims, and rest the ask's that stay.
func returnWords(p kernel.Task, sent, rest []string) string {
	it := map[bool]string{true: "it", false: "them"}[len(sent) == 1]
	s := fmt.Sprintf("Sent %s of plan %s back to the prover: %s. It writes %s again with the note, and the review model judges %s again.",
		textutil.Plural(len(sent), "test", "tests"), cases.ShownName(p), textutil.AndList(sent), it, it)
	if len(rest) > 0 {
		s += fmt.Sprintf(" The ask ends, and %s %s.", textutil.AndList(rest), map[bool]string{true: "stays as it is", false: "stay as they are"}[len(rest) == 1])
	}
	return s
}

// dropAhead is what dropPromises of the extra promises in names on case
// task t with facts f says, worked out before it acts: it takes off each
// one the plan holds and has not dropped, but not one a criteria gate
// found met, which stays. takes is false when it takes none.
func (r *proofs) dropAhead(ctx context.Context, t kernel.Task, f cases.CaseFacts, in ActInput) (will string, takes bool, err error) {
	plan, _, rows, err := r.dropRows(ctx, t)
	if err != nil {
		return "", false, err
	}
	named, _ := cases.DropHoldouts(in.Res.Args)
	var took, met []string
	tests := 0
	for _, idx := range named {
		pp, ok := holdoutRow(rows, idx)
		switch {
		case ok && pp.Met:
			met = append(met, cases.HoldoutName(idx)+" "+holdoutClaim(pp))
		case ok && pp.State != gateresults.ProofDropped:
			took = append(took, cases.HoldoutName(idx)+" "+holdoutClaim(pp))
			if pp.State == gateresults.ProofOpened {
				tests++
			}
		}
	}
	return dropWords("It takes", plan, took, tests, met, staying(f, rows, named)), len(took) > 0, nil
}

// dropRows are what a drop on case task t reads: the plan it takes extra
// promises off, t itself or the plan of t, a plan's card; the reason the
// drop records; and the plan's proofs.
func (r *proofs) dropRows(ctx context.Context, t kernel.Task) (kernel.Task, string, []gateresults.PlanProof, error) {
	reason := judgmentDropReason
	if kernel.IsPlanCard(t) {
		plan, ok, err := r.store.Task(ctx, t.Parent)
		switch {
		case err != nil:
			return t, "", nil, err
		case !ok:
			return t, "", nil, ErrActRefused("card " + cases.ShownName(t) + " has no plan any more: settle the ask")
		}
		t, reason = plan, openedDropReason
	}
	rows, err := r.store.PlanProofs(ctx, t.ID)
	return t, reason, rows, err
}

// holdoutRow is extra promise idx among a plan's proofs rows.
func holdoutRow(rows []gateresults.PlanProof, idx int) (gateresults.PlanProof, bool) {
	i := slices.IndexFunc(rows, func(pp gateresults.PlanProof) bool {
		return pp.Origin == gateresults.ProofOriginHoldout && pp.Idx == idx
	})
	if i < 0 {
		return gateresults.PlanProof{}, false
	}
	return rows[i], true
}

// holdoutClaim is extra promise pp's claim as a drop's result quotes it.
func holdoutClaim(pp gateresults.PlanProof) string {
	return fmt.Sprintf("%q", textutil.Truncate(pp.Claim, maxHoldoutClaimEcho))
}

// staying are the extra promises of the ask on f, by name, that a drop of
// those named leaves on the plan of rows.
func staying(f cases.CaseFacts, rows []gateresults.PlanProof, named []int) []string {
	var rest []string
	for _, idx := range f.Holdouts {
		if pp, ok := holdoutRow(rows, idx); ok && !slices.Contains(named, idx) && pp.State != gateresults.ProofDropped {
			rest = append(rest, cases.HoldoutName(idx))
		}
	}
	return rest
}

// dropWords is a drop's result on plan p, verb "Took" or "It takes": the extra
// promises took off it with their claims, tests of them with a test the
// gate opened, met those a criteria gate found met, which stay, and rest
// the ask's that stay.
func dropWords(verb string, p kernel.Task, took []string, tests int, met, rest []string) string {
	one := map[bool]string{true: "it", false: "them"}
	var b strings.Builder
	switch {
	case len(took) > 0:
		fmt.Fprintf(&b, "%s %s off plan %s: %s. No test of %s runs at the gate.", verb,
			textutil.Plural(len(took), "extra promise", "extra promises"), cases.ShownName(p), textutil.AndList(took), one[len(took) == 1])
		if tests > 0 {
			fmt.Fprintf(&b, " The card's next session deletes %s from its branch.", map[bool]string{true: "its test", false: "their tests"}[tests == 1])
		}
	case len(met) == 0:
		b.WriteString("Every extra promise this answer names was off the plan already.")
	}
	if len(met) > 0 {
		fmt.Fprintf(&b, " A criteria gate found %s met already, so the plan keeps %s.", textutil.AndList(met), one[len(met) == 1])
	}
	if len(rest) > 0 {
		fmt.Fprintf(&b, " The ask ends, and %s %s on the plan: the gate still runs %s.", textutil.AndList(rest),
			map[bool]string{true: "stays", false: "stay"}[len(rest) == 1], map[bool]string{true: "its test", false: "their tests"}[len(rest) == 1])
	}
	return strings.TrimSpace(b.String())
}

// judgmentDropReason is the reason a drop of the judgment's ask records,
// openedDropReason the one of an ask on a card whose gate opened the test.
const (
	judgmentDropReason = "the review model judged that the plan's cards cannot make its test pass"
	openedDropReason   = "the stage's cards could not make its opened test pass"
)
