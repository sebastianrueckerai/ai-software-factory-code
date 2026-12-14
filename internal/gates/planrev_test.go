package gates_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// g2Plan stores a plan with two gate-judged criteria and one human's, and answers its
// integration card.
func g2Plan(t *testing.T, r *rig, key, source string) {
	t.Helper()
	if err := r.pg.CreateTask(t.Context(), kernel.Task{ID: "t-plan", Kind: "agent", Track: "direct", Status: "done", Repository: repoFull, Objective: "the plan", Source: "api", BudgetEUR: 5}); err != nil {
		t.Fatal(err)
	}
	plan := factoryd.Plan{
		Summary: "three",
		Criteria: []factoryd.PlanCriterion{
			{ID: "c1", Kind: factoryd.CriterionTest, Claim: "a link is stored", Inputs: "POST /api/links with a url", Expected: "201"},
			{ID: "c2", Kind: factoryd.CriterionHuman, Claim: "the feature reads well"},
			{ID: "c3", Kind: factoryd.CriterionInvariant, Suite: "./..."},
		},
		Cards: []factoryd.PlanCard{{Key: "integration", Role: factoryd.RoleIntegration, Title: "the integration card"}},
	}
	b, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.pg.AddPlanRevision(context.Background(), "t-plan", b, "s1"); err != nil {
		t.Fatal(err)
	}
	r.card(func(task *kernel.Task) {
		task.Source, task.Parent, task.PlanKey, task.PlanRevision = source, "t-plan", key, 1
	})
}

func TestASuccessorsReviewCarriesTheIntegrationCardsCriteria(t *testing.T) {
	r := newRig(t, nil)
	g2Plan(t, r, "integration", factoryd.SourceSuccessor)
	r.gateway.answer(`{"verdict":"approve","summary":"ok","findings":[],"strict_improvement":false}`)
	rv, err := run[factoryd.Review](t, r, factoryd.ActivityModelReview, r.task, r.pull(), r.head, factoryd.GateResults{}, []factoryd.Review(nil), 1)
	if err != nil {
		t.Fatal(err)
	}
	want := &factoryd.GateLeft{IDs: []string{"c1", "c3"}, Integration: true}
	if rv.GateCriteria == nil || !slices.Equal(rv.GateCriteria.IDs, want.IDs) || rv.GateCriteria.Integration != want.Integration {
		t.Fatalf("gate criteria = %+v, want %+v", rv.GateCriteria, want)
	}
}

func TestGatePolicyTakesThePinAndTheReviewTheVersionInForce(t *testing.T) {
	r := newRig(t, nil)
	vInForce := r.v
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	pinnedTree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	pinnedTree.Document.Risk.Rules = append(pinnedTree.Document.Risk.Rules, policy.RiskRule{Class: policy.ClassHigh, Paths: []string{"Makefile"}})
	pinnedTree.Document.Classes["coder"] = policy.Class{ReviewModel: "review-pinned"}
	r.tree = pinnedTree
	r.record()
	vPinned := r.v
	r.cfg.Policy = func() policy.Version { return vInForce }
	r.cfg.PolicyVersion = func(_ context.Context, id int64) (policy.Version, bool, error) {
		if id == vPinned.ID {
			return vPinned, true, nil
		}
		return vInForce, true, nil
	}
	r.build()
	g, err := run[factoryd.PolicyGate](t, r, factoryd.ActivityGatePolicy, r.task, r.pr, r.head, vPinned.ID)
	if err != nil {
		t.Fatal(err)
	}
	if g.Class != policy.ClassHigh || g.PolicyVersion != vPinned.ID {
		t.Fatalf("pinned gate = %+v, want class high under version %d", g, vPinned.ID)
	}
	g, err = run[factoryd.PolicyGate](t, r, factoryd.ActivityGatePolicy, r.task, r.pr, r.head, 0)
	if err != nil {
		t.Fatal(err)
	}
	if g.Class != policy.ClassNormal || g.PolicyVersion != vInForce.ID {
		t.Fatalf("unpinned gate = %+v, want class normal under version %d", g, vInForce.ID)
	}
	// the review calls the version in force's model, not the pin's
	const answer = `{"verdict":"approve","summary":"ok","findings":[],"strict_improvement":false}`
	r.gateway.answer(answer)
	if _, err := run[factoryd.Review](t, r, factoryd.ActivityModelReview, r.task, r.pull(), r.head, factoryd.GateResults{Pin: vPinned.ID}, []factoryd.Review(nil), 1); err != nil {
		t.Fatal(err)
	}
	r.gateway.answer(answer)
	if _, err := run[factoryd.Review](t, r, factoryd.ActivityModelReview, r.task, r.pull(), r.head, factoryd.GateResults{}, []factoryd.Review(nil), 2); err != nil {
		t.Fatal(err)
	}
	calls := r.gateway.asked()
	if len(calls) != 2 || calls[0].model == "" || calls[0].model != calls[1].model || strings.Contains(calls[0].model, "pinned") {
		t.Fatalf("models = %q, %q; want the version in force's alias on both", calls[0].model, calls[1].model)
	}
}

func TestAMergeRefusesAPlanRevisionThatDropsTheCard(t *testing.T) {
	r := newRig(t, nil)
	g2Green(r)
	if err := r.pg.CreateTask(t.Context(), kernel.Task{ID: "t-plan", Kind: "agent", Track: "direct", Status: "done", Repository: repoFull, Objective: "the plan", Source: "api", BudgetEUR: 5}); err != nil {
		t.Fatal(err)
	}
	for i, rev := range []string{
		`{"summary":"one","cards":[{"key":"integration"}]}`,
		`{"summary":"two","cards":[{"key":"integration"},{"key":"ui"}]}`,
		`{"summary":"three","cards":[{"key":"integration"}]}`,
	} {
		if _, err := r.pg.AddPlanRevision(t.Context(), "t-plan", json.RawMessage(rev), fmt.Sprintf("s%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	r.card(func(task *kernel.Task) {
		task.Source, task.Parent, task.PlanKey, task.PlanRevision = factoryd.SourcePlan, "t-plan", "ui", 2
	})
	res, err := g2Merge(t, r, "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if res.Merged || !strings.Contains(res.Refusal, "the plan's revision 3 drops the card ui") || g2Merged(r) {
		t.Fatalf("result = %+v, merged %v; want the dropped card's refusal", res, g2Merged(r))
	}
}

func TestAMergeKeepsADeltaCardANewerRevisionDropsNot(t *testing.T) {
	r := newRig(t, nil)
	g2Green(r)
	if err := r.pg.CreateTask(t.Context(), kernel.Task{ID: "t-plan", Kind: "agent", Track: "direct", Status: "done", Repository: repoFull, Objective: "the plan", Source: "api", BudgetEUR: 5}); err != nil {
		t.Fatal(err)
	}
	for i, rev := range []string{
		`{"summary":"one","cards":[{"key":"integration"}]}`,
		`{"summary":"two","cards":[{"key":"integration"}]}`,
	} {
		if _, err := r.pg.AddPlanRevision(t.Context(), "t-plan", json.RawMessage(rev), fmt.Sprintf("s%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	r.card(func(task *kernel.Task) {
		task.Source, task.Parent, task.PlanKey, task.PlanRevision = factoryd.SourcePlan, "t-plan", "d1", 1
	})
	res, err := g2Merge(t, r, "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Merged || strings.Contains(res.Refusal, "drops the card") {
		t.Fatalf("result = %+v; want the delta card merged", res)
	}
}
