package cases_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// On a plan's criteria case rung 2 waives a criterion and confirms the
// delivered cards at full auto, and hands both up below it; a criterion's
// verdict on a criteria card's merge stays the human's at full auto too.
func TestRung2SettlesAPlansCriteriaAtFullAutoAlone(t *testing.T) {
	const below = "below full auto, settling a plan's criteria by word is the human's: take `grant_criteria` for one more bounded card, " +
		"or hand the case up (`hand_up`) with `answer_criteria` (waive) or `confirm_criteria` as the recommendation"
	const merge = "settling a plan's criteria by word is the human's: hand the case up (`hand_up`) with `answer_criteria` as the recommendation"
	waive := cases.Resolution{Action: cases.ActAnswerCriteria, Args: map[string]any{"criterion": "calm", "verdict": "waive"}, Note: "out of scope"}
	confirm := cases.Resolution{Action: cases.ActConfirmCriteria, Note: "main serves the page"}
	met := cases.Resolution{Action: cases.ActAnswerCriteria, Args: map[string]any{"criterion": "calm", "verdict": "met"}}
	for _, tc := range []struct {
		name     string
		kind     casekinds.CaseKind
		autonomy string
		res      cases.Resolution
		want     string
	}{
		{"a waiver at full auto", casekinds.CasePlanCriteria, policy.AutonomyFullAuto, waive, ""},
		{"a confirmation at full auto", casekinds.CasePlanCriteria, policy.AutonomyFullAuto, confirm, ""},
		{"a waiver at autonomous", casekinds.CasePlanCriteria, policy.AutonomyAutonomous, waive, below},
		{"a confirmation at autonomous", casekinds.CasePlanCriteria, policy.AutonomyAutonomous, confirm, below},
		{"a verdict on a merge at full auto", casekinds.CaseMergeApproval, policy.AutonomyFullAuto, met, merge},
	} {
		f := cases.CaseFacts{Kind: tc.kind, Autonomy: tc.autonomy, Criteria: tc.kind == casekinds.CaseMergeApproval, PROpen: true}
		a, _ := cases.ActionByName(tc.res.Action)
		if got := a.Refusal(f, 2, tc.res); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A restart's close waives the plan's open criteria: rung 2 takes it at
// full auto, where it waives, and hands it up below.
func TestRung2RestartsAPlanWithOpenCriteriaAtFullAutoAlone(t *testing.T) {
	restart := cases.Resolution{Action: cases.ActRestartPlan, Note: "one card per page"}
	a, _ := cases.ActionByName(cases.ActRestartPlan)
	for autonomy, want := range map[string]string{
		policy.AutonomyFullAuto: "",
		policy.AutonomyAutonomous: "the plan holds 2 open criteria, which a restart's close waives, and below full auto a waiver drops a requirement of the spec, " +
			"which is the human's: hand it up (`hand_up`) with `restart_plan` as the recommendation",
	} {
		f := cases.CaseFacts{Kind: casekinds.CaseOther, Plan: "plan1", PlanStatus: "done", OpenCriteria: 2, Autonomy: autonomy}
		if got := a.Refusal(f, 2, restart); got != want {
			t.Errorf("at %s: %q, want %q", autonomy, got, want)
		}
	}
}
