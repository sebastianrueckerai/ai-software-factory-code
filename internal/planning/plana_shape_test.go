package planning_test

import (
	"encoding/json"
	"slices"
	"strings"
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

// The outline holds at most ten parts, each one line of any length: the
// face shortens a long part.
func TestRequestPlanJudgesTheOutline(t *testing.T) {
	for name, tc := range map[string]struct {
		outline []string
		want    []string
	}{
		"eleven parts":  {slices.Repeat([]string{"a part"}, 11), []string{"plan: outline: 11 parts, want at most 10"}},
		"empty part":    {[]string{"a", ""}, []string{"plan: outline part 2 is empty"}},
		"long part":     {[]string{strings.Repeat("x", 300)}, nil},
		"two lines":     {[]string{"a\nb"}, []string{"plan: outline part 1: one line"}},
		"blanks":        {[]string{"  "}, []string{"plan: outline part 1 is empty"}},
		"a return":      {[]string{"\r"}, []string{"plan: outline part 1 is empty"}},
		"return inside": {[]string{"a\rb"}, []string{"plan: outline part 1: one line"}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			p := roundOne()
			p.Outline = tc.outline
			if got := w.refusedFindings(p); !slices.Equal(got, tc.want) {
				t.Fatalf("findings = %q\nwant %q", got, tc.want)
			}
		})
	}
}

// A shape without an integration card has no card to run the criteria gate, so
// filing refuses criteria on one.
func TestRequestPlanRefusesCriteriaWithoutAnIntegrationCard(t *testing.T) {
	const want = "plan: criteria want an integration card: no card of this plan runs the criteria gate"
	p := testPlan()
	p.Cards = p.Cards[:2] // the foundation and links-api
	p.Spec = nil          // a process with no integration card asks for no spec
	w := newWorld(t)
	w.shape(policy.PlanShape{MaxCards: 3})
	if got := w.refusedFindings(p); !slices.Contains(got, want) {
		t.Fatalf("findings = %q, want %q", got, want)
	}
	p.Criteria = nil
	if got := w.refusedFindings(p); slices.Contains(got, want) {
		t.Fatalf("findings = %q, want no refusal once the criteria are gone", got)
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

// A stored revision's test criteria may name no suite and no test. Filing one
// is refused by the shape rule alone.
func TestRequestPlanRefusesALegacyTestCriterionByTheShapeRule(t *testing.T) {
	p := testPlan()
	p.Criteria[0].Suite, p.Criteria[0].Name = "", ""
	p.Criteria[1].Suite, p.Criteria[1].Name = "", ""
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"name"`) || strings.Contains(string(raw), `"suite":"internal/links"`) {
		t.Fatalf("the stored revision still names a suite: %s", raw)
	}
	const shape = "plan: criterion %s: kind test names its claim, its inputs, its expected numbers, its suite and its test's name"
	want := []string{strings.Replace(shape, "%s", "links_crud", 1), strings.Replace(shape, "%s", "redirect_302", 1)}
	w := newWorld(t)
	if got := w.refusedFindings(json.RawMessage(raw)); !slices.Equal(got, want) {
		t.Fatalf("findings = %q, want the shape rule %q", got, want)
	}
}
