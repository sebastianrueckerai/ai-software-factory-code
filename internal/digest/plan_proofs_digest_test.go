package digest_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// flagPlan is a plan of six test or invariant or judgement criteria, a human criterion, an
// integration card integ and a feature card sizes.
func flagPlan() plans.Plan {
	test := func(id string) plans.PlanCriterion {
		return plans.PlanCriterion{ID: id, Kind: plans.CriterionTest, Claim: "c", Inputs: "i", Expected: "e"}
	}
	return plans.Plan{
		Criteria: []plans.PlanCriterion{test("size_bound"), test("group_open"), test("door"), test("no_proof"),
			{ID: "all_green", Kind: plans.CriterionInvariant, Suite: "./..."},
			{ID: "judged", Kind: plans.CriterionJudgement, Claim: "j", Inputs: "i", Prompt: "p"},
			{ID: "pages_ok", Kind: plans.CriterionHuman, Claim: "The help page names every panel", Inputs: "the help page", Expected: "every panel"}},
		Cards: []plans.PlanCard{{Key: "integ", Role: kernel.RoleIntegration, Title: "integrate", Brief: "b"},
			{Key: "sizes", Role: kernel.RoleFeature, Title: "sizes", Brief: "b"}},
	}
}

// flagPlanCard is card t1410 as plan1's card under key, plan1 done with flagPlan as its revision 1.
func flagPlanCard(t *testing.T, now int, key string, change func(*kernel.Task)) *digestWorld {
	t.Helper()
	g := bareDigest(t, now)
	g.task(kernel.Task{ID: "plan1", Kind: "agent", Repository: "sf/app", IssueNumber: 1340, Track: policy.TrackPlan, Status: "done", PlanName: "blind proofs"})
	g.card(func(c *kernel.Task) {
		c.Source, c.Parent, c.PlanKey = kernel.SourcePlan, "plan1", key
		if change != nil {
			change(c)
		}
	})
	if _, err := g.pg.AddPlanRevision(t.Context(), "plan1", mustJSON(flagPlan()), "r1"); err != nil {
		t.Fatal(err)
	}
	return g
}

// The digest of the successor that carries the integration card's key counts the plan's
// criteria and reads their rows on the integration card. At its approval the test criterion
// no row holds flags, and a human criterion does not.
func TestADigestOfASuccessorReadsTheIntegrationCardsRows(t *testing.T) {
	g := flagPlanCard(t, 60, "integ", func(c *kernel.Task) {
		c.Source, c.Status, c.Gate = kernel.SourceSuccessor, "in-review", gateresults.GateApproval
	})
	g.task(kernel.Task{ID: "t-int", Kind: "agent", Repository: "sf/app", IssueNumber: 1400, Source: kernel.SourcePlan, Parent: "plan1", PlanKey: "integ", Status: "failed"})
	var rows []gateresults.CriterionVerdict
	for _, c := range flagPlan().Criteria {
		if c.ID != "pages_ok" && c.ID != "group_open" {
			rows = append(rows, gateresults.CriterionVerdict{Criterion: c.ID, Verdict: "met", Kind: c.Kind})
		}
	}
	if err := g.pg.PutCriteriaVerdicts(t.Context(), "t-int", factoryd.CriteriaSourceGate, kernel.FactoryDecider, rows); err != nil {
		t.Fatal(err)
	}
	if _, err := g.pg.PutPlanProofs(t.Context(), "plan1", 1, []gateresults.PlanProof{{Idx: 1, Origin: gateresults.ProofOriginCriterion, Criterion: "group_open", ID: "group_open",
		Claim: "c", Inputs: "i", Expected: "e", State: gateresults.ProofStored, Suite: "proofs/group_open", Name: "TestGroupOpen", Path: "proofs/group_open/group_open_test.go", Code: "package group_open"}}); err != nil {
		t.Fatal(err)
	}
	d := g.digest()
	if want := []carddigest.DigestFlag{{Name: "criterion_unproven", Detail: "group_open"}}; d.Head.Criteria != 7 || !slices.Equal(d.Flags, want) {
		t.Fatalf("Head criteria %d, flags %+v; want 7 and %+v", d.Head.Criteria, d.Flags, want)
	}
}
