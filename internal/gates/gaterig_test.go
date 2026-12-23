package gates_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

const gateRigPlan = "plan1"

// gateRig is the rig with a cluster behind the runner and the worker of a proofs pod, and card t1
// the integration card ("integ") of the plan task plan1.
type gateRig struct {
	*rig
	cluster *podCluster
	worker  *proofsWorker
}

// gateRigCards is the plan's cards: the integration card "integ" and a feature card "sizes".
func gateRigCards() []plans.PlanCard {
	return []plans.PlanCard{
		{Key: "integ", Role: kernel.RoleIntegration, Title: "t", Brief: "b"},
		{Key: "sizes", Role: kernel.RoleFeature, Title: "t", Brief: "b"},
	}
}

// gateRigCriteria is a plan holding criteria, on the cards of gateRigCards.
func gateRigCriteria(criteria ...plans.PlanCriterion) plans.Plan {
	return plans.Plan{Summary: "s", Criteria: criteria, Cards: gateRigCards()}
}

// newGateRig files plan p and its proof rows under plan1 and makes card t1 its integration card.
func newGateRig(t *testing.T, p plans.Plan, rows ...gateresults.PlanProof) *gateRig {
	t.Helper()
	return newGateRigIn(t, false, p, rows...)
}

// proverClass is the policy's prover class: a session that files the plan's proofs.
const proverClass = `  prover:
    session: report
    models: [small, big]
    session_model: big
    supervisor_model: big
    time: {agent_time: 190m, check_in: 0s}
    tools: {file_proofs: {}, manual: {}}
`

// newGateRigIn is newGateRig under a policy that runs a prover when withProver.
func newGateRigIn(t *testing.T, withProver bool, p plans.Plan, rows ...gateresults.PlanProof) *gateRig {
	t.Helper()
	g := gateRigBase(t, withProver, nil)
	g.plan(p, rows...)
	g.card("integ", "in-review")
	return g
}

// gateRigBase is the rig with its cluster and worker and no plan filed; change edits the runner's configuration first.
func gateRigBase(t *testing.T, withProver bool, change func(*factoryd.RunnerConfig)) *gateRig {
	t.Helper()
	r := newRig(t, nil)
	if withProver {
		files, err := policy.ReadDir("../policy/testdata/tree")
		if err != nil {
			t.Fatal(err)
		}
		files[policy.FilePolicy] = []byte(strings.Replace(string(files[policy.FilePolicy]), "\nprices:", "\n"+proverClass+"prices:", 1))
		if r.tree, err = policy.ParseTree(files); err != nil {
			t.Fatal(err)
		}
		r.tree.Projects = map[string]policy.ProjectConfig{"repo": {Repository: repoFull, Objects: policy.ObjectsFactory}}
		r.record()
	}
	g := &gateRig{rig: r, cluster: newPodCluster(t)}
	r.cfg.Cluster = r.pg
	g.worker = newProofsWorker(t, &r.cfg)
	if change != nil {
		change(&r.cfg)
	}
	runner, err := factoryd.NewRunner(r.cfg, r.pg, g.cluster.kube, r.f, &factoryd.Completion{Store: r.pg, Forgejo: r.f, LiteLLM: r.gateway.litellm()}, r.objects, r.gateway.supervisor())
	if err != nil {
		t.Fatal(err)
	}
	// the next test empties the database and restarts its ids: work left
	// running here would write into that test's cases
	t.Cleanup(runner.WaitRungs)
	r.runner = runner
	return g
}

// plan files plan p with its proof rows under plan1, once.
func (g *gateRig) plan(p plans.Plan, rows ...gateresults.PlanProof) {
	g.t.Helper()
	ctx := context.Background()
	if err := g.pg.CreateTask(ctx, kernel.Task{ID: gateRigPlan, Kind: "agent", Track: policy.TrackPlan, Status: "running", Repository: repoFull,
		IssueNumber: 9, Process: "maintenance", RequiredCapabilities: []string{policy.ClassCoder}, BudgetEUR: 2}); err != nil {
		g.t.Fatal(err)
	}
	b, err := json.Marshal(p)
	if err != nil {
		g.t.Fatal(err)
	}
	if _, err := g.pg.AddPlanRevision(ctx, gateRigPlan, b, "sha1"); err != nil {
		g.t.Fatal(err)
	}
	if len(rows) > 0 {
		if _, err := g.pg.PutPlanProofs(ctx, gateRigPlan, 1, rows); err != nil {
			g.t.Fatal(err)
		}
	}
}

// card makes card t1 the plan's card key, in status.
func (g *gateRig) card(key, status string) {
	g.t.Helper()
	g.rig.card(func(t *kernel.Task) {
		t.Source, t.Parent, t.PlanKey, t.Status = kernel.SourcePlan, gateRigPlan, key, status
	})
}

// gate runs the criteria gate on card t1's pull request at the card's head.
func (g *gateRig) gate() (gateresults.CriteriaResult, error) {
	g.t.Helper()
	return run[gateresults.CriteriaResult](g.t, g.rig, stepnames.ActivityGateCriteria, g.task, g.pr, g.head, "")
}

// verdicts are the criteria verdict rows of card id by criterion, without their times.
func (g *gateRig) verdicts(id string) []gateresults.CriterionVerdict {
	g.t.Helper()
	rows, err := g.pg.CriteriaVerdicts(context.Background(), id)
	if err != nil {
		g.t.Fatal(err)
	}
	for i := range rows {
		rows[i].CreatedAt = time.Time{}
	}
	slices.SortFunc(rows, func(a, b gateresults.CriterionVerdict) int { return strings.Compare(a.Criterion, b.Criterion) })
	return rows
}

// testCriterion is a test criterion with a claim, naming no suite.
func testCriterion(id string) plans.PlanCriterion {
	return plans.PlanCriterion{ID: id, Kind: plans.CriterionTest, Claim: "claim of " + id, Inputs: "inputs of " + id, Expected: "expected of " + id}
}

// carriedCriterion is a test criterion that names its suite and its test, so it runs from the tree.
func carriedCriterion(id, suite, name string) plans.PlanCriterion {
	c := testCriterion(id)
	c.Suite, c.Name = suite, name
	return c
}

// storedCriterion is the stored proof row of criterion id, of testCriterion's definition.
func storedCriterion(idx int, id string) gateresults.PlanProof {
	c := testCriterion(id)
	return gateresults.PlanProof{Idx: idx, Round: 1, Origin: gateresults.ProofOriginCriterion, Criterion: id, ID: id, State: gateresults.ProofStored,
		Claim: c.Claim, Inputs: c.Inputs, Expected: c.Expected, Suite: "proofs/" + id, Name: "Test" + id, Path: "proofs/" + id + "/" + id + "_test.go", Code: "package " + id}
}

func passCriterion(t *testing.T, id, name string) harness.ProofRun {
	return harness.ProofRun{ID: id, Started: true, Report: proofGzip(t, proofJunit(`<testcase name="`+name+`"></testcase>`))}
}
