package planning_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The process's minimum bounds a plan's first round, and a later round files 1 to
// max_cards. A shape without a foundation counts none in any round. Under
// min_cards 1 a lone integration card holds. Without min_cards the floor is two.
func TestRequestPlanJudgesUnderTheProcessShape(t *testing.T) {
	contracts := func(key string) factoryd.PlanCard {
		return factoryd.PlanCard{Key: key, Role: kernel.RoleFoundation, Title: "Contracts", Why: "So the plan's feature gets built.", Summary: "It builds the card's part of the plan. Its acceptance tests check it.", Brief: "The stats contract.", Acceptance: []factoryd.PlanItem{{Text: "x"}}, Round: 2}
	}
	integrationAlone := twoRounds()
	integrationAlone.Cards = append(integrationAlone.Cards[:3], integrationAlone.Cards[4])
	empty := twoRounds()
	empty.Cards, empty.Outline = empty.Cards[:3], []string{"dashboards"}
	twoFoundations := twoRounds()
	twoFoundations.Cards = append(twoFoundations.Cards, contracts("contracts-a"), contracts("contracts-b"))
	one := func(role string) factoryd.Plan {
		p := testPlan()
		card := p.Cards[3]
		card.Role = role
		p.Cards = []factoryd.PlanCard{card}
		return p
	}
	base := policy.PlanShape{MaxCards: 12, Foundation: true, Integration: true}
	min := func(n int) policy.PlanShape { s := base; s.MinCards = n; return s }
	for name, tc := range map[string]struct {
		shape policy.PlanShape
		plan  factoryd.Plan
		later bool
		want  []string
	}{
		"integration alone under min_cards 2":    {min(2), integrationAlone, true, nil},
		"no card":                                {base, empty, true, []string{"plan: 0 cards; a later round files 1 to 12"}},
		"no foundation in the shape":             {policy.PlanShape{MaxCards: 12, Integration: true}, twoFoundations, true, nil},
		"one integration card under min_cards 1": {min(1), one(kernel.RoleIntegration), false, nil},
		"one card under the two-card floor":      {base, one(kernel.RoleIntegration), false, []string{"plan: 1 cards; this process allows 2 to 12"}},
		"one foundation card under min_cards 1":  {min(1), one(kernel.RoleFoundation), false, []string{"plan: 0 cards with role integration; the process wants exactly one"}},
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
