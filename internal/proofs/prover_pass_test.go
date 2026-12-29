package proofs_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

const proverClassYAML = `  prover:
    session: report
    models: [small, big]
    session_model: big
    supervisor_model: big
    time: {agent_time: 190m, check_in: 0s}
    tools: {file_proofs: {}, manual: {}}
`

// workflowLog records the workflows started, and starts none.
type workflowLog struct {
	factoryd.Workflows
	mu      sync.Mutex
	started []string
}

func (w *workflowLog) Start(_ context.Context, id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.started = append(w.started, id)
	return nil
}

func (w *workflowLog) Reopen(context.Context, string, string, activityio.TaskSignal) error {
	return nil
}

func (w *workflowLog) starts() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.started)
}

// newProverRig is a rig under a policy that has the prover class, its
// workflows recorded.
func newProverRig(t *testing.T) (*rig, *workflowLog) {
	t.Helper()
	r := newRig(t, false)
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	files[policy.FilePolicy] = []byte(strings.Replace(string(files[policy.FilePolicy]), "\nprices:", "\n"+proverClassYAML+"prices:", 1))
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	tree.Projects = map[string]policy.ProjectConfig{"repo": {Repository: repoFull, Objects: policy.ObjectsFactory}}
	v, _, err := r.pg.RecordPolicy(context.Background(), "prover", tree)
	if err != nil {
		t.Fatal(err)
	}
	wf := &workflowLog{}
	r.cfg.Policy = func() policy.Version { return v }
	r.cfg.PolicyVersion = func(context.Context, int64) (policy.Version, bool, error) { return v, true, nil }
	r.cfg.Workflows = wf
	r.build()
	return r, wf
}

func TestThePassOpensTheProverOnceTheFoundationIsDone(t *testing.T) {
	r, wf := newProverRig(t)
	ctx := context.Background()
	r.watch()
	r.seedPlan(filingPlan(), "done")
	base := "c-base-" + r.task
	r.cardOf(base, "base", "running")
	r.cardOf("c-sizes-"+r.task, "sizes", "queued")
	r.cardOf("c-integ-"+r.task, "integ", "queued")
	prover := func() (kernel.Task, bool) {
		got, ok, err := r.pg.ReportOf(ctx, r.plan(), kernel.SourceProver)
		if err != nil {
			t.Fatal(err)
		}
		return got, ok
	}
	r.runner.CriteriaPass(ctx)
	if _, ok := prover(); ok || len(wf.starts()) != 0 {
		t.Fatalf("a prover before the foundation is done; started %v", wf.starts())
	}
	if err := r.pg.TransitionTask(ctx, base, []string{"running"}, "merged"); err != nil {
		t.Fatal(err)
	}
	r.runner.CriteriaPass(ctx)
	r.runner.CriteriaPass(ctx)
	got, ok := prover()
	if !ok || got.Parent != r.plan() || !slices.Equal(got.RequiredCapabilities, []string{policy.ClassProver}) || got.Track != policy.TrackDirect ||
		got.SHA != r.mainHead() || got.Status != "queued" || got.Source != kernel.SourceProver {
		t.Fatalf("prover = %+v, %v", got, ok)
	}
	if !slices.Equal(wf.starts(), []string{got.ID}) {
		t.Fatalf("started = %v, want the prover once", wf.starts())
	}
}

// The foundation card of a stage merges into the stage's branch, so the prover reads the code there: main
// holds none of it yet.
func TestTheProverOfAStageReadsTheStagesBranch(t *testing.T) {
	r, _ := newProverRig(t)
	const branch = "stage-of-the-plan-r1"
	r.seedPlan(filingPlan(), "done")
	r.cardOf("c-base-"+r.task, "base", "merged")
	r.cardOf("c-integ-"+r.task, "integ", "queued")
	if _, err := r.pg.DB().ExecContext(t.Context(), `UPDATE tasks SET base = $1 WHERE parent_task = $2`, branch, r.plan()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pg.OpenStageBranch(t.Context(), r.repo, r.plan(), branch); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.SetStageMain(t.Context(), branch, time.Now()); err != nil {
		t.Fatal(err)
	}
	head := r.fj.Commit(r.repo, branch, "the foundation's merge", map[string]string{"base.go": "package base\n"})
	r.runner.CriteriaPass(t.Context())
	got, ok, err := r.pg.ReportOf(t.Context(), r.plan(), kernel.SourceProver)
	if err != nil || !ok || got.SHA != head {
		t.Fatalf("the prover reads %q, found %t, %v; want the head of the stage's branch %s, main is at %s", got.SHA, ok, err, head, r.mainHead())
	}
}

// A prover that ended done while its plan owes every proof, its first
// run's summary kept, at the plan's own revision and with no case of it
// open, as a run that crossed a roll left it, runs again on the pass:
// nothing else would run it or ask. Ended again with a case open, it waits
// for that case's answer.
func TestAnEndedProverWithProofsOwedAndNoCaseRunsAgain(t *testing.T) {
	r, _ := newProverRig(t)
	ctx := context.Background()
	r.seedPlan(filingPlan(), "done")
	r.cardOf("c-base-"+r.task, "base", "done")
	r.cardOf("c-integ-"+r.task, "integ", "queued")
	r.runner.CriteriaPass(ctx)
	prover := func() kernel.Task {
		got, ok, err := r.pg.ReportOf(ctx, r.plan(), kernel.SourceProver)
		if err != nil || !ok {
			t.Fatalf("the prover: %v, %v", ok, err)
		}
		return got
	}
	first := prover()
	end := func() {
		if err := r.pg.TransitionTask(ctx, first.ID, []string{"queued"}, "done"); err != nil {
			t.Fatal(err)
		}
		if err := r.pg.SetAgentSummary(ctx, first.ID, "the prover filed no proofs"); err != nil {
			t.Fatal(err)
		}
	}
	end()
	r.runner.CriteriaPass(ctx)
	if got := prover(); got.Status != "queued" || got.AgentSummary != "" || got.PlanRevision != first.PlanRevision {
		t.Fatalf("the ended prover: %s, summary %q, revision %d; want it queued again, its summary gone, at revision %d",
			got.Status, got.AgentSummary, got.PlanRevision, first.PlanRevision)
	}
	end()
	if _, _, err := r.pg.OpenCase(ctx, cases.Case{TaskID: first.ID, Repository: repoFull, Kind: casekinds.CaseOther, StateKey: "unproved", Problem: "The prover stored no proof."}); err != nil {
		t.Fatal(err)
	}
	r.runner.CriteriaPass(ctx)
	if got := prover(); got.Status != "done" {
		t.Fatalf("the prover with an open case: %s; want it done, waiting for the answer", got.Status)
	}
}

// A replan that replaces criterion door by door_twice owes door_twice a
// proof: door's stored proof is none of it, so the prover that filed for
// revision 1 runs again for revision 2.
func TestTheProverRunsAgainForTheCriterionThatReplacedAProvenOne(t *testing.T) {
	r, _ := newProverRig(t)
	ctx := context.Background()
	p := filingPlan()
	var rows []gateresults.PlanProof
	for i, c := range p.Criteria[:4] {
		pp := stored(c.ID, "", "")
		pp.Idx, pp.State, pp.Claim, pp.Inputs, pp.Expected = i+1, gateresults.ProofStored, c.Claim, c.Inputs, c.Expected
		rows = append(rows, pp)
	}
	r.seedPlan(p, "done", rows...)
	r.cardOf("c-base-"+r.task, "base", "done")
	r.cardOf("c-integ-"+r.task, "integ", "queued")
	r.runner.CriteriaPass(ctx)
	prover := func() kernel.Task {
		got, ok, err := r.pg.ReportOf(ctx, r.plan(), kernel.SourceProver)
		if err != nil || !ok {
			t.Fatalf("the prover: %v, %v", ok, err)
		}
		return got
	}
	first := prover()
	if err := r.pg.TransitionTask(ctx, first.ID, []string{"queued"}, "done"); err != nil {
		t.Fatal(err)
	}
	r.runner.CriteriaPass(ctx)
	if got := prover(); got.Status != "done" || got.PlanRevision != 1 {
		t.Fatalf("the prover with every proof stored: %s for revision %d; want done for revision 1", got.Status, got.PlanRevision)
	}
	twice := p.Criteria[1]
	twice.ID, twice.Replaces = "door_twice", "door"
	p.Criteria[1], p.Replaced = twice, map[string]string{"door": "door_twice"}
	if _, err := r.pg.AddPlanRevision(ctx, r.plan(), mustMarshal(p), "sha2"); err != nil {
		t.Fatal(err)
	}
	r.runner.CriteriaPass(ctx)
	if got := prover(); got.ID != first.ID || got.Status != "queued" || got.PlanRevision != 2 {
		t.Fatalf("the prover after the replacement: %s %s for revision %d; want %s queued for revision 2", got.ID, got.Status, got.PlanRevision, first.ID)
	}
}

// A stage's prover waits for the foundation card of that stage: at stage
// two, stage one's foundation is long done and opens nothing, and stage
// two's foundation card opens the prover once it is done.
func TestTheProverOfAStageWaitsForThatStagesFoundation(t *testing.T) {
	r, wf := newProverRig(t)
	ctx := context.Background()
	r.watch()
	p := filingPlan()
	p.OrderWhy, p.Stage = "The doors come after the sizes.", "doors"
	p.Stages = []plans.Stage{{ID: "sizes", Title: "Sizes", Summary: "Sizes over the bound are refused."}, {ID: "doors", Title: "Doors", Summary: "Every key turn is logged."}}
	for i := range p.Cards {
		p.Cards[i].Stage = "sizes"
	}
	p.Cards = append(p.Cards, plans.PlanCard{Key: "base2", Role: kernel.RoleFoundation, Brief: "Lay out the door log.", Stage: "doors"},
		plans.PlanCard{Key: "integ2", Role: kernel.RoleIntegration, Stage: "doors"})
	r.seedPlan(p, "done")
	for _, key := range []string{"base", "sizes", "integ"} {
		r.cardOf("c-"+key+"-"+r.task, key, "done")
	}
	base2 := "c-base2-" + r.task
	r.cardOf(base2, "base2", "running")
	r.cardOf("c-integ2-"+r.task, "integ2", "queued")
	r.runner.CriteriaPass(ctx)
	if _, ok, err := r.pg.ReportOf(ctx, r.plan(), kernel.SourceProver); err != nil || ok || len(wf.starts()) != 0 {
		t.Fatalf("a prover before stage two's foundation is done (%v); started %v", err, wf.starts())
	}
	if err := r.pg.TransitionTask(ctx, base2, []string{"running"}, "done"); err != nil {
		t.Fatal(err)
	}
	r.runner.CriteriaPass(ctx)
	if got, ok, err := r.pg.ReportOf(ctx, r.plan(), kernel.SourceProver); err != nil || !ok || !slices.Equal(wf.starts(), []string{got.ID}) {
		t.Fatalf("prover %+v, %v (%v), started %v; want it opened once stage two's foundation is done", got, ok, err, wf.starts())
	}
}

// A stage turn that adds a criterion owes it a proof, so the prover that
// ran for stage one's revision runs again for stage two's, once stage
// two's foundation card is done, and as a new session: its earlier run's
// summary goes.
func TestTheProverRunsAgainAtAStageTurnOnceThatStagesFoundationIsDone(t *testing.T) {
	r, _ := newProverRig(t)
	ctx := context.Background()
	p := filingPlan()
	p.OrderWhy, p.Stage = "The doors come after the sizes.", "sizes"
	p.Stages = []plans.Stage{{ID: "sizes", Title: "Sizes", Summary: "Sizes over the bound are refused."}, {ID: "doors", Title: "Doors", Summary: "Every key turn is logged."}}
	for i := range p.Cards {
		p.Cards[i].Stage = "sizes"
	}
	var rows []gateresults.PlanProof
	for i, c := range p.Criteria[:4] {
		pp := stored(c.ID, "", "")
		pp.Idx, pp.State, pp.Claim, pp.Inputs, pp.Expected = i+1, gateresults.ProofStored, c.Claim, c.Inputs, c.Expected
		rows = append(rows, pp)
	}
	r.seedPlan(p, "done", rows...)
	for _, key := range []string{"base", "sizes", "integ"} {
		r.cardOf("c-"+key+"-"+r.task, key, "done")
	}
	r.runner.CriteriaPass(ctx)
	prover := func() kernel.Task {
		got, ok, err := r.pg.ReportOf(ctx, r.plan(), kernel.SourceProver)
		if err != nil || !ok {
			t.Fatalf("the prover: %v, %v", ok, err)
		}
		return got
	}
	first := prover()
	if err := r.pg.TransitionTask(ctx, first.ID, []string{"queued"}, "done"); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.SetAgentSummary(ctx, first.ID, "every proof stored"); err != nil {
		t.Fatal(err)
	}
	p.Stage = "doors"
	p.Criteria = append(p.Criteria, plans.PlanCriterion{ID: "door_log", Kind: plans.CriterionTest, Claim: "claim of door_log", Inputs: "inputs of door_log", Expected: "expected of door_log", Stage: "doors"})
	p.Cards = append(p.Cards, plans.PlanCard{Key: "base2", Role: kernel.RoleFoundation, Brief: "Lay out the door log.", Stage: "doors"},
		plans.PlanCard{Key: "integ2", Role: kernel.RoleIntegration, Stage: "doors"})
	if _, err := r.pg.AddPlanRevision(ctx, r.plan(), mustMarshal(p), "sha2"); err != nil {
		t.Fatal(err)
	}
	base2 := "c-base2-" + r.task
	r.cardOf(base2, "base2", "running")
	r.cardOf("c-integ2-"+r.task, "integ2", "queued")
	r.runner.CriteriaPass(ctx)
	if got := prover(); got.Status != "done" || got.PlanRevision != 1 {
		t.Fatalf("the prover while stage two's foundation runs: %s for revision %d; want done for revision 1", got.Status, got.PlanRevision)
	}
	if err := r.pg.TransitionTask(ctx, base2, []string{"running"}, "done"); err != nil {
		t.Fatal(err)
	}
	r.runner.CriteriaPass(ctx)
	if got := prover(); got.ID != first.ID || got.Status != "queued" || got.PlanRevision != 2 || got.AgentSummary != "" {
		t.Fatalf("the prover once stage two's foundation is done: %s %s for revision %d, summary %q; want %s queued for revision 2 with none", got.ID, got.Status, got.PlanRevision, got.AgentSummary, first.ID)
	}
}

// A prover that ended failed with proofs owed and no case runs again once
// for its revision: ended failed again with no case, as a fault before its
// ask leaves it, the pass leaves it to the plan's proofs_missing flag and
// does not open it every minute.
func TestAnEndedProverRunsAgainOncePerRevision(t *testing.T) {
	r, _ := newProverRig(t)
	ctx := context.Background()
	r.seedPlan(filingPlan(), "done")
	r.cardOf("c-base-"+r.task, "base", "done")
	r.cardOf("c-integ-"+r.task, "integ", "queued")
	r.runner.CriteriaPass(ctx)
	prover, ok, err := r.pg.ReportOf(ctx, r.plan(), kernel.SourceProver)
	if err != nil || !ok {
		t.Fatalf("the prover: %v, %v", ok, err)
	}
	fail := func() {
		if err := r.pg.TransitionTask(ctx, prover.ID, []string{"queued"}, "failed"); err != nil {
			t.Fatal(err)
		}
	}
	status := func() string {
		got, _, err := r.pg.Task(ctx, prover.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.Status
	}
	fail()
	r.runner.CriteriaPass(ctx)
	if got := status(); got != "queued" {
		t.Fatalf("the failed prover after the pass: %s; want it queued again", got)
	}
	fail()
	r.runner.CriteriaPass(ctx)
	if got := status(); got != "failed" {
		t.Fatalf("the prover failed again after the pass: %s; want it left failed", got)
	}
}

// pricedAt prices every alias at one euro per token, so a session's
// opening needs more than any card's spare money.
type pricedAt struct{}

func (pricedAt) Price(context.Context, string) (policy.Price, error) {
	return policy.Price{In: 1, Out: 1}, nil
}

// A prover the pass runs again with proofs owed and no money left asks:
// its run starts no session, and its answer is the run's Unproved, whose
// wait opens the prover's case, the budget's floor its reason. While it
// waits on that case the next pass opens nothing.
func TestAnEndedProverWithNoMoneyRunsAgainAndAsks(t *testing.T) {
	r, _ := newProverRig(t)
	ctx := context.Background()
	r.cfg.Prices = pricedAt{}
	r.build()
	r.filingSeed()
	r.cardOf("c-base-"+r.task, "base", "done")
	r.cardOf("c-integ-"+r.task, "integ", "queued")
	if err := r.pg.SetAgentSummary(ctx, r.prover(), "the prover filed no proofs"); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.SetTaskPlanRevision(ctx, r.prover(), 1); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.TransitionTask(ctx, r.prover(), []string{"running"}, "done"); err != nil {
		t.Fatal(err)
	}
	r.runner.CriteriaPass(ctx)
	if tk, _, _ := r.pg.Task(ctx, r.prover()); tk.Status != "queued" || tk.AgentSummary != "" {
		t.Fatalf("prover = %s with summary %q, want queued with none", tk.Status, tk.AgentSummary)
	}
	val, err := r.activity(ctx, stepnames.ActivityRunReport, r.prover(), "factory/small")
	if err != nil {
		t.Fatalf("the run: %v", err)
	}
	var got activityio.ReportResult
	if err := val.Get(&got); err != nil {
		t.Fatal(err)
	}
	if got.Unproved == nil || got.Unproved.Owed != 5 || got.Unproved.Stored != 0 || !strings.HasPrefix(got.Unproved.Why, "the remaining budget cannot fund a call") {
		t.Fatalf("the run's answer %+v; want Unproved, five owed, the budget's floor its reason", got)
	}
	if n := len(r.cluster.created()); n != 0 {
		t.Fatalf("pods = %d, want none: no money for a session", n)
	}
	if err := r.pg.TransitionTask(ctx, r.prover(), []string{"queued"}, "waiting-human"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.pg.OpenCase(ctx, cases.Case{TaskID: r.prover(), Repository: repoFull, Kind: casekinds.CaseOther, StateKey: "unproved", Problem: got.Unproved.Why}); err != nil {
		t.Fatal(err)
	}
	r.runner.CriteriaPass(ctx)
	if tk, _, _ := r.pg.Task(ctx, r.prover()); tk.Status != "waiting-human" {
		t.Fatalf("prover = %s after the next pass, want it waiting on its case", tk.Status)
	}
}

// labelledRig is a plan at revision 2 whose judgment of revision 1 found
// the stored tests of ids unable to pass, with its prover's run for
// revision 1 done.
func labelledRig(t *testing.T, ids ...string) *rig {
	t.Helper()
	r, _ := newProverRig(t)
	ctx := context.Background()
	r.watch()
	var rows []gateresults.PlanProof
	var judged []string
	for i, id := range ids {
		rows = append(rows, promise(i+1, id, true))
		judged = append(judged, fmt.Sprintf(`{"proof":"holdout-%d","judgment":"cannot_pass","blocker":"outside_the_plan","reason":"No card changes it.","recommendation":"Add a card."}`, i+1))
	}
	r.seedPlan(stagePlan(), "done", rows...)
	r.cardOf("c-integ-"+r.task, "integ", "queued")
	r.proverTask()
	if err := r.pg.TransitionTask(ctx, r.prover(), []string{"running"}, "done"); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.SetTaskPlanRevision(ctx, r.prover(), 1); err != nil {
		t.Fatal(err)
	}
	r.gateway.answer(`{"proofs":[` + strings.Join(judged, ",") + `]}`)
	r.pass()
	if n := len(r.judgedEvents(t)); n != 1 {
		t.Fatalf("proofs_judged = %d, want revision 1's", n)
	}
	if _, err := r.pg.AddPlanRevision(ctx, r.plan(), mustMarshal(stagePlan()), "sha2"); err != nil {
		t.Fatal(err)
	}
	return r
}

// A replan that owes no new test runs the tests labelled cannot_pass in
// revision 1 again before their labels count in revision 2: the pass
// judges nothing and opens the prover, whose run starts no session. Of the
// two tests holdout-1 now passes, so it climbs no more, and holdout-2 still
// fails, so it is judged on its new output and climbs alone. One run
// settles the revision.
func TestAReplanRunsTheOldLabelsAgainWithNoFiling(t *testing.T) {
	r := labelledRig(t, "add_node", "parse")
	ctx := context.Background()
	if got := r.flagCases(t, "proof_cannot_pass"); len(got) != 1 || got[0].StateKey != "proof_cannot_pass|holdout-1 holdout-2" {
		t.Fatalf("cases of revision 1 = %+v, want one for both", got)
	}
	r.pass()
	prover, _, err := r.pg.Task(ctx, r.prover())
	if err != nil || prover.Status != "queued" || prover.PlanRevision != 2 || prover.SHA != r.mainHead() {
		t.Fatalf("the prover = %s for revision %d at %s, %v; want it queued for revision 2 at main's head", prover.Status, prover.PlanRevision, prover.SHA, err)
	}
	if n, asked := len(r.judgedEvents(t)), len(r.gateway.asked()); n != 1 || asked != 1 {
		t.Fatalf("before the run: %d proofs_judged and %d model calls, want revision 1's alone", n, asked)
	}
	if err := r.pg.TransitionTask(ctx, r.prover(), []string{"queued"}, "running"); err != nil {
		t.Fatal(err)
	}
	val, err := r.activity(ctx, stepnames.ActivityRunReport, r.prover(), "factory/small")
	if err != nil {
		t.Fatal(err)
	}
	var report activityio.ReportResult
	if err := val.Get(&report); err != nil || !report.Filed || len(r.cluster.created()) != 0 {
		t.Fatalf("the report = %+v, %v with pods %v; want Filed and no session", report, err, r.cluster.created())
	}
	r.cluster.script(runs(proofLines(passedRun(t, "holdout-1", "TestAdd_node"), failedRun(t, "holdout-2", "TestParse", "want 3 nodes, got 2"))))
	r.gateway.answer(`{"proofs":[{"proof":"holdout-1","judgment":"can_pass","asserts":"claim","reason":"The route takes the node."},` +
		`{"proof":"holdout-2","judgment":"cannot_pass","blocker":"contradicts_the_plan","reason":"The parser drops the last node.","recommendation":"Keep the last node."}]}`)
	if got := r.runFiled(); got != (activityio.FiledRun{}) {
		t.Fatalf("the run at main = %+v, want it done", got)
	}
	if asked := r.gateway.asked(); len(asked) != 2 || !strings.Contains(asked[1], "want 3 nodes, got 2") {
		t.Fatalf("model calls = %q, want a second on the new output", asked)
	}
	want := []string{"add_node stored 0 can_pass ", "parse stored 0 cannot_pass contradicts_the_plan"}
	if got := r.rowStates(t); !slices.Equal(got, want) {
		t.Fatalf("rows = %q, want %q", got, want)
	}
	judged := r.judgedEvents(t)
	if len(judged) != 2 || detailJSON(judged[1]) != `{"climbs":["holdout-2"],"judged":[{"blocker":"","judgment":"can_pass","proof":"holdout-1"},`+
		`{"blocker":"contradicts_the_plan","judgment":"cannot_pass","proof":"holdout-2"}],"revision":2}` {
		t.Fatalf("proofs_judged = %+v, want a second that climbs holdout-2 alone", judged)
	}
	asks := r.flagCases(t, "proof_cannot_pass")
	i := slices.IndexFunc(asks, func(c cases.Case) bool { return c.StateKey == "proof_cannot_pass|holdout-2" })
	if len(asks) != 2 || i < 0 || !strings.Contains(asks[i].Facts["judgment"].(string), "want 3 nodes, got 2") {
		t.Fatalf("cases = %+v, want a second for holdout-2 with its new output", asks)
	}
	if err := r.pg.TransitionTask(ctx, r.prover(), []string{"running"}, "done"); err != nil {
		t.Fatal(err)
	}
	r.pass()
	if got, _, _ := r.pg.Task(ctx, r.prover()); got.Status != "done" || len(r.judgedEvents(t)) != 2 {
		t.Fatalf("after the run: the prover %s, %d proofs_judged; want it done and two", got.Status, len(r.judgedEvents(t)))
	}
}

// A filing of revision 2 runs beside the test labelled in revision 1 in
// one pod, and one call judges both: the old test passes now, so nothing
// climbs and no flag rises.
func TestAFilingRunsTheOldLabelsInItsPod(t *testing.T) {
	r := labelledRig(t, "add_node")
	ctx := context.Background()
	if _, err := r.pg.PutPlanProofs(ctx, r.plan(), 2, []gateresults.PlanProof{promise(2, "parse", false)}); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.TransitionTask(ctx, r.prover(), []string{"done"}, "running"); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.SetTaskPlanRevision(ctx, r.prover(), 2); err != nil {
		t.Fatal(err)
	}
	r.file([]factoryd.FiledProof{filingEntry("parse", "TestParse")})
	r.cluster.script(runs(proofLines(failedRun(t, "holdout-2", "TestParse", "want 3 nodes"), passedRun(t, "holdout-1", "TestAdd_node"))))
	r.gateway.answer(`{"proofs":[{"proof":"holdout-1","judgment":"can_pass","asserts":"claim","reason":"The route takes the node."},` +
		`{"proof":"holdout-2","judgment":"can_pass","reason":"The parse card reads three nodes."}]}`)
	if got := r.runFiled(); got != (activityio.FiledRun{}) {
		t.Fatalf("the run at main = %+v, want it done", got)
	}
	if pods, asked := r.cluster.created(), r.gateway.asked(); len(pods) != 1 || len(asked) != 2 {
		t.Fatalf("pods %v and %d model calls, want one pod and one call for revision 2", pods, len(asked))
	}
	judged := r.judgedEvents(t)
	if len(judged) != 2 || detailJSON(judged[1]) != `{"climbs":[],"judged":[{"blocker":"","judgment":"can_pass","proof":"holdout-1"},{"blocker":"","judgment":"can_pass","proof":"holdout-2"}],"revision":2}` {
		t.Fatalf("proofs_judged = %+v, want a second that climbs nothing", judged)
	}
	if got := r.flagCases(t, "proof_cannot_pass"); len(got) != 0 {
		t.Fatalf("cases = %+v, want none", got)
	}
}

// A prover that started for revision 1 and files in revision 2 runs its
// own test alone, as its commit may be older than the replan: the old
// label neither runs nor climbs there, and the pass opens the prover again
// for it. A row a gate opened meanwhile takes no new run.
func TestAProverOfAnEarlierRevisionLeavesTheOldLabels(t *testing.T) {
	r := labelledRig(t, "add_node")
	ctx := context.Background()
	if _, err := r.pg.PutPlanProofs(ctx, r.plan(), 2, []gateresults.PlanProof{promise(2, "parse", false)}); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.TransitionTask(ctx, r.prover(), []string{"done"}, "running"); err != nil {
		t.Fatal(err)
	}
	r.file([]factoryd.FiledProof{filingEntry("parse", "TestParse")})
	r.cluster.script(runs(proofLines(failedRun(t, "holdout-2", "TestParse", "want 3 nodes"))))
	r.gateway.answer(`{"proofs":[{"proof":"holdout-2","judgment":"can_pass","reason":"The parse card reads three nodes."}]}`)
	if got := r.runFiled(); got != (activityio.FiledRun{}) {
		t.Fatalf("the run at main = %+v, want it done", got)
	}
	judged := r.judgedEvents(t)
	if len(judged) != 2 || detailJSON(judged[1]) != `{"climbs":[],"judged":[{"blocker":"","judgment":"can_pass","proof":"holdout-2"}],"revision":2}` {
		t.Fatalf("proofs_judged = %+v, want a second for holdout-2 alone", judged)
	}
	if err := r.pg.TransitionTask(ctx, r.prover(), []string{"running"}, "done"); err != nil {
		t.Fatal(err)
	}
	r.pass()
	if got, _, err := r.pg.Task(ctx, r.prover()); err != nil || got.Status != "queued" || got.PlanRevision != 2 {
		t.Fatalf("the prover = %s for revision %d, %v; want it queued for revision 2", got.Status, got.PlanRevision, err)
	}
	if _, err := r.pg.OpenPlanProof(ctx, r.plan(), 1); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.RerunPlanProofs(ctx, r.plan(), []gateresults.PlanProof{{Idx: 1, Result: gateresults.ProofPassed}}); err != nil {
		t.Fatal(err)
	}
	if pp := r.filedRows()["add_node"]; pp.State != gateresults.ProofOpened || pp.Result != "" || pp.Judgment != gateresults.JudgmentCannotPass {
		t.Fatalf("the opened row = %s %q %s, want it as it was", pp.State, pp.Result, pp.Judgment)
	}
}

// The run of a filing stores its tests before it judges them, and the
// pass leaves them to it while the prover runs, so one filing costs one
// call. Once the prover ended without that judgment, the pass makes it.
func TestThePassLeavesTheJudgmentToARunningProver(t *testing.T) {
	r, _ := newProverRig(t)
	r.seedPlan(stagePlan(), "done", promise(1, "add_node", true))
	r.cardOf("c-integ-"+r.task, "integ", "queued")
	r.proverTask()
	r.gateway.answer(`{"proofs":[{"proof":"holdout-1","judgment":"can_pass","reason":"The route takes the node."}]}`)
	r.pass()
	if n := len(r.gateway.asked()); n != 0 {
		t.Fatalf("%d model calls while the prover runs, want none", n)
	}
	if err := r.pg.TransitionTask(context.Background(), r.prover(), []string{"running"}, "done"); err != nil {
		t.Fatal(err)
	}
	r.pass()
	if n := len(r.gateway.asked()); n != 1 || len(r.judgedEvents(t)) != 1 {
		t.Fatalf("%d model calls once it ended, want one", n)
	}
}
