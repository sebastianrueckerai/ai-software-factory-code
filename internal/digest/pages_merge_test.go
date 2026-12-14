package digest_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The merge request of a successor that carries the integration card's key
// shows the plan's promises with their standing rows, and a human promise with
// no verdict holds the merge.
func TestMergeRowsOfASuccessorOfTheIntegrationCard(t *testing.T) {
	g := bareDigest(t, 0)
	g.task(kernel.Task{ID: "t-plan", Kind: "agent", Repository: "sf/app", Status: "done", Track: policy.TrackPlan, CreatedAt: g.start})
	if _, err := g.pg.AddPlanRevision(t.Context(), "t-plan", mustJSON(factoryd.Plan{Criteria: []factoryd.PlanCriterion{
		{ID: "c1", Kind: "test", Claim: "a link is stored", Inputs: "POST /api/links", Expected: "201"},
		{ID: "c2", Kind: "human", Claim: "the feature reads well"},
	}, Cards: []factoryd.PlanCard{{Key: "integration", Role: factoryd.RoleIntegration}}}), "r1"); err != nil {
		t.Fatal(err)
	}
	g.task(kernel.Task{ID: "t-int", Kind: "agent", Repository: "sf/app", Parent: "t-plan", Source: factoryd.SourcePlan, PlanKey: "integration", Status: "failed", CreatedAt: g.start})
	if err := g.pg.PutCriteriaVerdicts(t.Context(), "t-int", factoryd.CriteriaSourceGate, factoryd.FactoryDecider,
		[]factoryd.CriterionVerdict{{Criterion: "c1", Kind: "test", Verdict: "met", Evidence: "TestLink passed", CreatedAt: g.start}}); err != nil {
		t.Fatal(err)
	}
	succ := kernel.Task{ID: "t-succ", Parent: "t-plan", Source: factoryd.SourceSuccessor, PlanKey: "integration"}
	rows, unsettled, integration, err := factoryd.MergeRows(t.Context(), g.pg, succ)
	var got []string
	for _, r := range rows {
		got = append(got, fmt.Sprintf("%s %s %q %q", r.ID, r.Kind, r.Verdict, r.Evidence))
	}
	want := []string{`c1 test "met" "TestLink passed"`, `c2 human "" ""`}
	if err != nil || !slices.Equal(got, want) || !slices.Equal(unsettled, []string{"c2"}) || integration != "t-int" {
		t.Fatalf("the successor's merge rows = %q, unsettled %q on %q (%v); want %q, c2 unsettled on t-int", got, unsettled, integration, err, want)
	}
}
