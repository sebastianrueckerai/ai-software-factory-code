package planning_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A test criterion names its suite and its test, and a card must carry it once no
// later round is left: its acceptance cites it and its directories hold the suite.
// A multi-card integration card does not carry it. The refusal names the test.
func TestRequestPlanRefusesAnUncarriedTestCriterion(t *testing.T) {
	refusal := criterionNotCarried("redirect_302", "TestRedirect", "internal/links")
	one := testPlan()
	one.Cards = []factoryd.PlanCard{one.Cards[3]}
	leftOut := testPlan()
	leftOut.Cards = append(leftOut.Cards[:2], leftOut.Cards[3])
	missed := testPlan()
	missed.Cards[2].Directories = []string{"internal/stats"}
	later := twoRounds()
	later.Cards[2].Acceptance[0].Criterion = "links_crud"
	later.Cards[3].Acceptance[0].Criterion = "links_crud"
	for name, tc := range map[string]struct {
		shape policy.PlanShape
		plan  factoryd.Plan
		later bool
		want  []string
	}{
		"a feature card carries the suite":               {policy.PlanShape{MaxCards: 12, Foundation: true, Integration: true}, testPlan(), false, nil},
		"the plan's one card, its integration, carries":  {policy.PlanShape{MinCards: 1, MaxCards: 12, Foundation: true, Integration: true}, one, false, nil},
		"the carrying card left out":                     {policy.PlanShape{MaxCards: 12, Foundation: true, Integration: true}, leftOut, false, []string{refusal}},
		"the carrier's directories miss the suite":       {policy.PlanShape{MaxCards: 12, Foundation: true, Integration: true}, missed, false, []string{refusal}},
		"a later integration card of a multi-card round": {policy.PlanShape{MaxCards: 12, Foundation: true, Integration: true}, later, true, []string{refusal}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.shape(tc.shape)
			find := w.refusedFindings
			if tc.later {
				find = w.laterRound
			}
			if got := find(tc.plan); !slices.Equal(got, tc.want) {
				t.Fatalf("findings = %q\nwant %q", got, tc.want)
			}
		})
	}
}
