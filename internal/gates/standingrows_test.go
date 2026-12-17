package gates_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

func g3Verdict(criterion, source, verdict, kind string) gateresults.CriterionVerdict {
	return gateresults.CriterionVerdict{Criterion: criterion, Source: source, Verdict: verdict, Kind: kind}
}

func TestACriterionsStandingRowRanksTheApproverOverTheGateOverTheJudgementOverTheReview(t *testing.T) {
	inv := plans.PlanCriterion{ID: "c1", Kind: plans.CriterionInvariant}
	judging := plans.PlanCriterion{ID: "c1", Kind: plans.CriterionJudgement}
	review := g3Verdict("c1", factoryd.CriteriaSourceReview, "met", plans.CriterionInvariant)
	gate := g3Verdict("c1", factoryd.CriteriaSourceGate, "unmet", plans.CriterionInvariant)
	approver := g3Verdict("c1", factoryd.CriteriaSourceApprover, "waived", plans.CriterionInvariant)
	jReview := g3Verdict("c1", factoryd.CriteriaSourceReview, "met", plans.CriterionJudgement)
	jJudged := g3Verdict("c1", factoryd.CriteriaSourceJudgement, "unmet", plans.CriterionJudgement)
	jGate := g3Verdict("c1", factoryd.CriteriaSourceGate, "met", plans.CriterionJudgement)
	jApprover := g3Verdict("c1", factoryd.CriteriaSourceApprover, "waived", plans.CriterionJudgement)
	for _, tc := range []struct {
		name string
		rows []gateresults.CriterionVerdict
		c    plans.PlanCriterion
		want gateresults.CriterionVerdict
	}{
		{"the gate over the review", []gateresults.CriterionVerdict{review, gate}, inv, gate},
		{"the gate over the review, whatever the order", []gateresults.CriterionVerdict{gate, review}, inv, gate},
		{"the approver over the gate", []gateresults.CriterionVerdict{review, gate, approver}, inv, approver},
		{"the judgement over the review", []gateresults.CriterionVerdict{jReview, jJudged}, judging, jJudged},
		{"the gate over the judgement", []gateresults.CriterionVerdict{jReview, jJudged, jGate}, judging, jGate},
		{"the approver over the judgement and the gate", []gateresults.CriterionVerdict{jReview, jJudged, jGate, jApprover}, judging, jApprover},
		{"the review alone", []gateresults.CriterionVerdict{g3Verdict("c2", factoryd.CriteriaSourceReview, "met", plans.CriterionJudgement)}, plans.PlanCriterion{ID: "c2", Kind: plans.CriterionJudgement}, g3Verdict("c2", factoryd.CriteriaSourceReview, "met", plans.CriterionJudgement)},
	} {
		got, ok := factoryd.StandingRow(tc.rows, tc.c)
		if !ok || got != tc.want {
			t.Errorf("%s: StandingRow = %+v, %v; want %+v", tc.name, got, ok, tc.want)
		}
	}
	if got, ok := factoryd.StandingRow([]gateresults.CriterionVerdict{review, gate, approver}, plans.PlanCriterion{ID: "c9", Kind: plans.CriterionTest}); ok {
		t.Errorf("a criterion no row names has a standing row %+v", got)
	}
}
