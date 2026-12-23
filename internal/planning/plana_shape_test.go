package planning_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// A test criterion names its suite and its test, and a card of the stage that
// brought it in must carry it: its acceptance cites it and its directories hold
// the suite. A multi-card integration card carries it only when no other card
// of its stage cites it. The refusal names the test.
func TestRequestPlanRefusesAnUncarriedTestCriterion(t *testing.T) {
	refusal := criterionNotCarried("redirect_302", "TestRedirect", "internal/links")
	one := testPlan()
	one.Cards = []plans.PlanCard{one.Cards[3]}
	one.Cards[0].Acceptance = []plans.PlanItem{{Criterion: "links_crud", Text: "a link created through the API is stored"},
		{Criterion: "redirect_302", Text: "a slug redirects"}, {Criterion: "all_green", Text: "./..."}}
	leftOut := testPlan()
	leftOut.Cards = append(leftOut.Cards[:2], leftOut.Cards[3])
	leftOut.Cards[2].Acceptance = one.Cards[0].Acceptance
	missed := testPlan()
	missed.Cards[2].Directories = []string{"internal/stats"}
	later := twoStages()
	later.Cards[4].Acceptance[0].Criterion = "redirect_302"
	for name, tc := range map[string]struct {
		shape policy.PlanShape
		plan  plans.Plan
		later bool
		want  []string
	}{
		"a feature card carries the suite":                                                 {policy.PlanShape{MaxCards: 12, Foundation: true, Integration: true}, testPlan(), false, nil},
		"the plan's one card, its integration, carries":                                    {policy.PlanShape{MinCards: 1, MaxCards: 12, Foundation: true, Integration: true}, one, false, nil},
		"the integration card carries what no other card cites":                            {policy.PlanShape{MaxCards: 12, Foundation: true, Integration: true}, leftOut, false, nil},
		"a citing card whose directories miss the suite keeps it off the integration card": {policy.PlanShape{MaxCards: 12, Foundation: true, Integration: true}, missed, false, []string{refusal}},
		"a later integration card of a multi-card stage":                                   {policy.PlanShape{MaxCards: 12, Foundation: true, Integration: true}, later, true, []string{criterionNotCarried("stats_count", "TestStats", "internal/stats")}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.shape(tc.shape)
			find := w.refusedFindings
			if tc.later {
				find = w.laterStage
			}
			if got := find(tc.plan); !slices.Equal(got, tc.want) {
				t.Fatalf("findings = %q\nwant %q", got, tc.want)
			}
		})
	}
}
