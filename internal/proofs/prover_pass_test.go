package proofs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// proverOf is plan1's prover task, if it has one.
func (r *rig) proverOf() (kernel.Task, bool) {
	r.t.Helper()
	got, ok, err := r.pg.ReportOf(context.Background(), plan1, factoryd.SourceProver)
	if err != nil {
		r.t.Fatal(err)
	}
	return got, ok
}

// transition moves task id from one status to another.
func (r *rig) transition(id, from, to string) {
	r.t.Helper()
	if err := r.pg.TransitionTask(context.Background(), id, []string{from}, to); err != nil {
		r.t.Fatal(err)
	}
}

// storeProof stores the proof of entry e with result and output as its run
// at main left it.
func (r *rig) storeProof(idx int, id, result, output string) {
	r.t.Helper()
	ctx := context.Background()
	row := proverFiledRow(idx, entry(id, "Test"+id))
	row.Result, row.Output = result, output
	if err := r.pg.FilePlanProofs(ctx, plan1, []factoryd.PlanProof{row}); err != nil {
		r.t.Fatal(err)
	}
	if err := r.pg.StorePlanProofs(ctx, plan1); err != nil {
		r.t.Fatal(err)
	}
}

// judgments are plan1's rows as "id judgment blocker flag".
func (r *rig) judgments() []string {
	r.t.Helper()
	rows, err := r.pg.PlanProofs(context.Background(), plan1)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, pp := range rows {
		out = append(out, strings.Join([]string{pp.ID, pp.Judgment, pp.Blocker, pp.Flag}, " "))
	}
	return out
}

func TestThePassOpensTheProverOnceTheFoundationIsDone(t *testing.T) {
	r, wf := newProverRig(t)
	ctx := context.Background()
	r.seedProver(proverPlan(), "done", policy.ClassCoder)
	r.proverCard("foundation", "running")
	r.proverCard("sizes", "queued")
	r.proverCard("integration", "queued")
	r.runner.CriteriaPass(ctx)
	if _, ok := r.proverOf(); ok || len(wf.starts()) != 0 {
		t.Fatalf("a prover before the foundation is done; started %v", wf.starts())
	}
	r.transition("c-foundation", "running", "done")
	r.runner.CriteriaPass(ctx)
	r.runner.CriteriaPass(ctx)
	got, ok := r.proverOf()
	if !ok || got.Parent != plan1 || !slices.Equal(got.RequiredCapabilities, []string{policy.ClassProver}) || got.Track != policy.TrackDirect ||
		got.SHA != r.mainHead() || got.Status != "queued" || got.Source != factoryd.SourceProver {
		t.Fatalf("prover = %+v, %v", got, ok)
	}
	if !slices.Equal(wf.starts(), []string{got.ID}) {
		t.Fatalf("started = %v, want the prover once", wf.starts())
	}
}

func TestAFoundationThatFailedIntoADoneSuccessorHasTheProverDue(t *testing.T) {
	r, wf := newProverRig(t)
	ctx := context.Background()
	r.seedProver(proverPlan(), "done", policy.ClassCoder)
	r.proverCard("foundation", "failed")
	r.proverCard("sizes", "queued")
	r.proverCard("integration", "queued")
	r.runner.CriteriaPass(ctx)
	if _, ok := r.proverOf(); ok {
		t.Fatal("a prover while the foundation key's only card failed")
	}
	if err := r.pg.CreateSuccessor(ctx, "c-foundation", kernel.Task{ID: factoryd.SuccessorID("c-foundation"), Status: "done", Repository: r.repo, Kind: "agent",
		Source: factoryd.SourceSuccessor, Parent: plan1, PlanKey: "foundation", Track: policy.TrackDirect}); err != nil {
		t.Fatal(err)
	}
	r.runner.CriteriaPass(ctx)
	got, ok := r.proverOf()
	if !ok || got.Status != "queued" || !slices.Equal(wf.starts(), []string{got.ID}) {
		t.Fatalf("prover = %+v, %v, started %v; want it opened once the foundation's successor is done", got, ok, wf.starts())
	}
}

func TestThePassOpensTheProverAtConfirmationWithoutAFoundation(t *testing.T) {
	r, _ := newProverRig(t)
	p := proverPlan()
	p.Cards = p.Cards[1:]
	r.seedProver(p, "done", policy.ClassCoder)
	r.proverCard("sizes", "queued")
	r.proverCard("integration", "queued")
	r.runner.CriteriaPass(context.Background())
	if got, ok := r.proverOf(); !ok || got.Status != "queued" {
		t.Fatalf("prover = %+v, %v; want one queued on the first pass", got, ok)
	}
}

func TestThePassLeavesAPlanItCannotServe(t *testing.T) {
	r, wf := newProverRig(t)
	ctx := context.Background()
	invariants := proverPlan()
	invariants.Criteria = invariants.Criteria[3:]
	r.seedProver(invariants, "done", policy.ClassCoder)
	r.proverCard("foundation", "done")
	r.proverCard("sizes", "done")
	r.proverCard("integration", "done")
	r.runner.CriteriaPass(ctx)
	if _, ok := r.proverOf(); ok || len(wf.starts()) != 0 {
		t.Fatal("a prover for a plan that owes no proof")
	}
}

func TestThePassWaitsForAProverClassThePolicyLacks(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, false)
	wf := &workflowLog{}
	r.cfg.Workflows = wf
	r.build()
	r.seedProver(proverPlan(), "done", policy.ClassCoder)
	r.proverCard("foundation", "done")
	r.proverCard("sizes", "done")
	r.proverCard("integration", "done")
	var logs bytes.Buffer
	was := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(was)
	r.runner.CriteriaPass(ctx)
	if _, ok := r.proverOf(); ok || len(wf.starts()) != 0 {
		t.Fatal("a prover under a policy that cannot run one")
	}
	if want := "prover pass: plan plan1 waits for its prover: the policy has no prover class of session report\n"; !strings.Contains(logs.String(), want) {
		t.Fatalf("logs =\n%s\nwant the line %q", logs.String(), want)
	}
}

func TestTheProverStartsPastTheWorkBound(t *testing.T) {
	r, wf := newProverRig(t)
	ctx := context.Background()
	p := proverPlan()
	p.Cards = p.Cards[1:]
	r.seedProver(p, "done", policy.ClassCoder)
	r.proverCard("sizes", "queued")
	r.proverCard("integration", "queued")
	if err := r.pg.CreateTask(ctx, kernel.Task{ID: "t-busy", Status: "running", Repository: r.repo, Kind: "agent", Source: "webhook", Track: policy.TrackDirect,
		IssueNumber: 9}); err != nil {
		t.Fatal(err)
	}
	before, _ := r.pg.CountAdmitted(ctx, r.repo)
	r.cfg.Workflows = factoryd.BoundedWorkflows{Workflows: wf, Store: r.pg, Policy: func() policy.Tree {
		return policy.Tree{Projects: map[string]policy.ProjectConfig{"repo": {Repository: r.repo, WorkInProgress: 1}}}
	}}
	r.build()
	r.runner.CriteriaPass(ctx)
	got, ok := r.proverOf()
	if !ok || got.IssueNumber != 0 || !slices.Equal(wf.starts(), []string{got.ID}) {
		t.Fatalf("prover %+v (%v), starts %v; want it started with no issue", got, ok, wf.starts())
	}
	if n, _ := r.pg.CountAdmitted(ctx, r.repo); n != before {
		t.Fatalf("admitted = %d, want %d: the prover takes no slot", n, before)
	}
}

// revise files p as plan1's next revision.
func (r *rig) revise(p factoryd.Plan) {
	r.t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.pg.AddPlanRevision(context.Background(), plan1, b, "sha2"); err != nil {
		r.t.Fatal(err)
	}
}

func TestThePassRunsTheProverAgainForAReplannedCriterion(t *testing.T) {
	r, wf := newProverRig(t)
	ctx := context.Background()
	first := proverPlan()
	first.Criteria = first.Criteria[:1]
	r.seedProver(first, "done", policy.ClassCoder)
	r.proverCard("foundation", "done")
	r.proverCard("sizes", "done")
	r.proverCard("integration", "done")
	r.runner.CriteriaPass(ctx)
	prover, ok := r.proverOf()
	if !ok || prover.PlanRevision != 1 {
		t.Fatalf("prover = %+v, %v; want one of revision 1", prover, ok)
	}
	r.storeProof(1, "size_bound", "failed", redOutput)
	r.gateway.answer(`{"proofs":[{"proof":"size_bound","judgment":"can_pass","reason":"The sizes card adds the bound."}]}`)
	r.transition(prover.ID, "queued", "done")
	r.runner.CriteriaPass(ctx)
	if got, _ := r.proverOf(); got.Status != "done" {
		t.Fatalf("the prover is %s with every proof stored, want it left at rest", got.Status)
	}
	r.revise(proverPlan())
	r.runner.CriteriaPass(ctx)
	r.runner.CriteriaPass(ctx)
	got, _ := r.proverOf()
	if got.Status != "queued" || got.PlanRevision != 2 || got.SHA != r.mainHead() {
		t.Fatalf("prover = %+v; want it queued again for revision 2 at main's head", got)
	}
	if want := []string{prover.ID}; !slices.Equal(wf.reopens(), want) {
		t.Fatalf("reopens = %v, want the prover once", wf.reopens())
	}
	rows, err := r.pg.PlanProofs(ctx, plan1)
	if err != nil || len(rows) != 1 || rows[0].State != factoryd.ProofStored {
		t.Fatalf("rows = %+v, %v; want the stored proof of the first round kept", rows, err)
	}
}

const canPass = `{"proofs":[{"proof":"size_bound","judgment":"can_pass","reason":"The sizes card adds the bound."}]}`

// judgeRig is a done plan on the coder class whose cards are done and
// whose size_bound proof is stored, ready for the pass to judge.
func judgeRig(t *testing.T) *rig {
	t.Helper()
	r, _ := newProverRig(t)
	r.seedProver(proverPlan(), "done", policy.ClassCoder)
	r.proverCard("foundation", "done")
	r.proverCard("sizes", "done")
	r.proverCard("integration", "done")
	r.storeProof(1, "size_bound", "failed", redOutput)
	return r
}

func TestAJudgmentLostToAnyCauseIsJudgedOnTheNextPass(t *testing.T) {
	strange := `{"proofs":[{"proof":"door","judgment":"can_pass","reason":"The door card opens it."}]}`
	for _, tc := range []struct {
		name    string
		answers []string
		wait    time.Duration // the pass's time left, 0 for an hour
		calls   int           // the calls the lost judgment reaches the model with
	}{
		{"the pass ran out of time", []string{canPass}, 15 * time.Second, 0},
		{"the model failed the call", nil, 0, 2},
		{"the ladder refused every answer", []string{strange, strange, strange}, 0, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := judgeRig(t)
			r.gateway.answer(tc.answers...)
			wait := tc.wait
			if wait == 0 {
				wait = time.Hour
			}
			ctx, cancel := context.WithTimeout(context.Background(), wait)
			defer cancel()
			r.runner.CriteriaPass(ctx)
			if got := r.judgments(); !slices.Equal(got, []string{"size_bound   "}) {
				t.Fatalf("rows = %q, want the stored proof as the run at main left it", got)
			}
			if got := len(r.gateway.asked()); got != tc.calls {
				t.Fatalf("%d calls of the lost judgment, want %d", got, tc.calls)
			}
			if n := len(r.eventsOf(factoryd.EventProofsJudged)); n != 0 {
				t.Fatalf("%d proofs_judged events, want none: nothing is settled", n)
			}
			if tc.wait == 0 {
				tl, err := r.objects.Get(context.Background(), "sessions/"+plan1+"/timeline.jsonl")
				if err != nil || !strings.Contains(string(tl), `"step":"proofs_not_judged"`) {
					t.Fatalf("the plan's timeline lacks proofs_not_judged: %s, %v", tl, err)
				}
			}
			r.gateway.answer(canPass)
			r.runner.CriteriaPass(context.Background())
			if got := r.judgments(); !slices.Equal(got, []string{"size_bound can_pass  "}) {
				t.Fatalf("rows after the pass = %q, want the proof judged can_pass", got)
			}
			if got := len(r.gateway.asked()) - tc.calls; got != 1 || len(r.eventsOf(factoryd.EventProofsJudged)) != 1 {
				t.Fatalf("%d calls and %d events in the pass, want one of each", got, len(r.eventsOf(factoryd.EventProofsJudged)))
			}
		})
	}
}

func TestThePassJudgesTheProofsNoJudgmentReachedOnce(t *testing.T) {
	r := judgeRig(t)
	r.gateway.answer(canPass)
	r.runner.CriteriaPass(context.Background())
	r.runner.CriteriaPass(context.Background())
	rows, err := r.pg.PlanProofs(context.Background(), plan1)
	if err != nil || len(rows) != 1 || rows[0].Judgment != factoryd.JudgmentCanPass {
		t.Fatalf("rows = %+v, %v; want the stored proof judged", rows, err)
	}
	if got := len(r.gateway.asked()); got != 1 {
		t.Fatalf("calls = %d, want one: the second pass judges nothing again", got)
	}
}

func TestCarriedTestCriteriaOweTheProverNothing(t *testing.T) {
	carried := func(id string) factoryd.PlanCriterion {
		return factoryd.PlanCriterion{ID: id, Kind: factoryd.CriterionTest, Claim: "claim of " + id, Inputs: "inputs of " + id,
			Expected: "expected of " + id, Suite: "internal/doors", Name: "TestDoorOpen"}
	}
	r, wf := newProverRig(t)
	p := factoryd.Plan{Summary: "s", Criteria: []factoryd.PlanCriterion{carried("door_open"), carried("group_open")}, Cards: proverPlan().Cards}
	r.seedProver(p, "done", policy.ClassCoder)
	r.proverCard("foundation", "done")
	r.proverCard("sizes", "done")
	r.proverCard("integration", "done")
	r.runner.CriteriaPass(context.Background())
	if _, ok := r.proverOf(); ok || len(wf.starts()) != 0 {
		t.Fatal("a prover opened for a plan that owes no proof")
	}
}

func TestATestCriterionThatNamesNoSuiteStillOwesTheProver(t *testing.T) {
	r, wf := newProverRig(t)
	p := proverPlan()
	p.Criteria = []factoryd.PlanCriterion{{ID: "door_open", Kind: factoryd.CriterionTest, Claim: "a door opens for its key",
		Inputs: "POST /doors/1/open with key 7", Expected: "200", Name: "TestDoorOpen"}}
	r.seedProver(p, "done", policy.ClassCoder)
	r.proverCard("foundation", "done")
	r.proverCard("sizes", "done")
	r.proverCard("integration", "done")
	r.runner.CriteriaPass(context.Background())
	got, ok := r.proverOf()
	if !ok || !slices.Equal(wf.starts(), []string{got.ID}) {
		t.Fatalf("prover = %+v, %v, started %v; want it opened for the suiteless criterion", got, ok, wf.starts())
	}
}

func TestAProofsRunAtMainReadsAsASentence(t *testing.T) {
	for _, tc := range []struct{ result, flag, want string }{
		{"failed", "", "It failed at main, as a proof must before the work."},
		{"passed", "", "It ran at main and wrote its artifact, as it must before the work."},
		{"passed", factoryd.ProofFlagUnrunnable, "It passed at main before the work, so it proves nothing."},
		{"missing", factoryd.ProofFlagUnrunnable, "At main its run found no test of its name, as when the test does not build."},
		{"skipped", factoryd.ProofFlagUnrunnable, "It skipped itself at main."},
		{"no report", factoryd.ProofFlagUnrunnable, "Its run at main wrote no report."},
		{"no artifact", factoryd.ProofFlagUnrunnable, "It ran at main but wrote no artifact."},
		{"timed out", factoryd.ProofFlagUnrunnable, "Its run at main ran out of time."},
		{"not run", factoryd.ProofFlagUnrunnable, "It did not run at main: the factory could not start its run."},
		{"", "", ""},
	} {
		if got := (factoryd.PlanProof{Result: tc.result, Flag: tc.flag}).AtMain(); got != tc.want {
			t.Errorf("%q, flag %q: AtMain = %q, want %q", tc.result, tc.flag, got, tc.want)
		}
	}
}

// mergeCard records card id's pull request merged at at, at the head its
// criteria were judged on, and leaves the card done with that merge.
func (r *rig) mergeCard(id string, at time.Time) {
	r.t.Helper()
	ctx := context.Background()
	for _, e := range []kernel.Event{
		{TaskID: id, Repository: r.repo, Kind: factoryd.EventCriteriaJudged, At: at.Add(-time.Hour), Actor: factoryd.FactoryDecider, Via: factoryd.ViaFactoryd,
			Detail: map[string]any{"head": "h-" + id}},
		{TaskID: id, Repository: r.repo, Kind: factoryd.EventPullRequestMerged, At: at, Actor: factoryd.FactoryDecider, Via: factoryd.ViaFactoryd,
			Detail: map[string]any{"by": factoryd.MergeUser, "head": "h-" + id}},
	} {
		if _, err := r.pg.Record(ctx, e); err != nil {
			r.t.Fatal(err)
		}
	}
}

func TestACarriedTestsMissingTestAsksNoProofGap(t *testing.T) {
	r, _ := newProverRig(t)
	ctx := context.Background()
	p := factoryd.Plan{Summary: "s", Criteria: []factoryd.PlanCriterion{{ID: "door_open", Kind: factoryd.CriterionTest, Claim: "a door opens for its key",
		Inputs: "POST /doors/1/open with key 7", Expected: "200", Suite: "internal/doors", Name: "TestDoorOpen"}},
		Cards: []factoryd.PlanCard{{Key: "integration", Role: factoryd.RoleIntegration, Title: "t"}}}
	r.seedProver(p, "done", policy.ClassCoder)
	if err := r.pg.CreateTask(ctx, kernel.Task{ID: "c-integration", Status: "running", Repository: r.repo, Kind: "agent", Source: factoryd.SourcePlan, Parent: plan1,
		PlanKey: "integration", Track: policy.TrackDirect, PRNumber: 9}); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.SetTaskMergeCommit(ctx, "c-integration", "abc"); err != nil {
		t.Fatal(err)
	}
	r.transition("c-integration", "running", "done")
	r.mergeCard("c-integration", time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC))
	if err := r.pg.PutCriteriaVerdicts(ctx, "c-integration", factoryd.CriteriaSourceGate, factoryd.FactoryDecider, []factoryd.CriterionVerdict{
		{Criterion: "door_open", Verdict: "unmet", Evidence: "criterion door_open: no test TestDoorOpen in ./internal/doors", Kind: factoryd.CriterionTest}}); err != nil {
		t.Fatal(err)
	}
	r.runner.CriteriaPass(ctx)
	pending, err := r.pg.ApprovalRequests(ctx, "pending")
	if err != nil || len(pending) != 1 || pending[0].Kind != factoryd.ApprovalCriteria || pending[0].TaskID != plan1 ||
		pending[0].Reason != "criteria not met once every card of the plan ended: door_open" {
		t.Fatalf("pending = %+v, %v; want the one unmet-work ask naming door_open", pending, err)
	}
	if _, ok := r.proverOf(); ok {
		t.Fatal("a prover card for a carried test")
	}
}
