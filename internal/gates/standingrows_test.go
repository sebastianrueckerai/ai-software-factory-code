package gates_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

func g3Verdict(criterion, source, verdict, kind string) factoryd.CriterionVerdict {
	return factoryd.CriterionVerdict{Criterion: criterion, Source: source, Verdict: verdict, Kind: kind}
}

func TestACriterionsStandingRowRanksTheApproverOverTheGateOverTheJudgementOverTheReview(t *testing.T) {
	inv := factoryd.PlanCriterion{ID: "c1", Kind: factoryd.CriterionInvariant}
	judging := factoryd.PlanCriterion{ID: "c1", Kind: factoryd.CriterionJudgement}
	review := g3Verdict("c1", factoryd.CriteriaSourceReview, "met", factoryd.CriterionInvariant)
	gate := g3Verdict("c1", factoryd.CriteriaSourceGate, "unmet", factoryd.CriterionInvariant)
	approver := g3Verdict("c1", factoryd.CriteriaSourceApprover, "waived", factoryd.CriterionInvariant)
	jReview := g3Verdict("c1", factoryd.CriteriaSourceReview, "met", factoryd.CriterionJudgement)
	jJudged := g3Verdict("c1", factoryd.CriteriaSourceJudgement, "unmet", factoryd.CriterionJudgement)
	jGate := g3Verdict("c1", factoryd.CriteriaSourceGate, "met", factoryd.CriterionJudgement)
	jApprover := g3Verdict("c1", factoryd.CriteriaSourceApprover, "waived", factoryd.CriterionJudgement)
	for _, tc := range []struct {
		name string
		rows []factoryd.CriterionVerdict
		c    factoryd.PlanCriterion
		want factoryd.CriterionVerdict
	}{
		{"the gate over the review", []factoryd.CriterionVerdict{review, gate}, inv, gate},
		{"the gate over the review, whatever the order", []factoryd.CriterionVerdict{gate, review}, inv, gate},
		{"the approver over the gate", []factoryd.CriterionVerdict{review, gate, approver}, inv, approver},
		{"the judgement over the review", []factoryd.CriterionVerdict{jReview, jJudged}, judging, jJudged},
		{"the gate over the judgement", []factoryd.CriterionVerdict{jReview, jJudged, jGate}, judging, jGate},
		{"the approver over the judgement and the gate", []factoryd.CriterionVerdict{jReview, jJudged, jGate, jApprover}, judging, jApprover},
		{"the review alone", []factoryd.CriterionVerdict{g3Verdict("c2", factoryd.CriteriaSourceReview, "met", factoryd.CriterionJudgement)}, factoryd.PlanCriterion{ID: "c2", Kind: factoryd.CriterionJudgement}, g3Verdict("c2", factoryd.CriteriaSourceReview, "met", factoryd.CriterionJudgement)},
	} {
		got, ok := factoryd.StandingRow(tc.rows, tc.c)
		if !ok || got != tc.want {
			t.Errorf("%s: StandingRow = %+v, %v; want %+v", tc.name, got, ok, tc.want)
		}
	}
	if got, ok := factoryd.StandingRow([]factoryd.CriterionVerdict{review, gate, approver}, factoryd.PlanCriterion{ID: "c9", Kind: factoryd.CriterionTest}); ok {
		t.Errorf("a criterion no row names has a standing row %+v", got)
	}
}
