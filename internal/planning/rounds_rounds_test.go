package planning_test

import (
	"reflect"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// roundsFive is a round-2 plan with two parts still to plan: card a of
// round 1, done, and five cards of round 2, four of them done.
func roundsFive() (factoryd.Plan, []kernel.Task) {
	p := factoryd.Plan{Round: 2, Outline: []string{"the console", "the scheduler"}, Cards: []factoryd.PlanCard{{Key: "a", Round: 1}}}
	cards := []kernel.Task{{ID: "t-a", PlanKey: "a", Status: "done"}}
	for i, status := range []string{"done", "done", "running", "done", "done"} {
		key := "b" + string(rune('0'+i))
		p.Cards = append(p.Cards, factoryd.PlanCard{Key: key, Round: 2})
		cards = append(cards, kernel.Task{ID: "t-" + key, PlanKey: key, Status: status})
	}
	return p, cards
}

// The board's line of a plan's round: its cards and how many are done,
// then the parts still to plan. Empty for one round without an outline
// and for a plan filed before rounds.
func TestRoundLine(t *testing.T) {
	five, cards := roundsFive()
	for _, tc := range []struct {
		name  string
		p     factoryd.Plan
		cards []kernel.Task
		want  string
	}{
		{"round 2 of five", five, cards, "round 2: 5 cards, 4 done. Still to plan: the console, the scheduler."},
		{"round 3", factoryd.Plan{Round: 3, Cards: []factoryd.PlanCard{{Key: "z", Round: 3}}}, []kernel.Task{{ID: "t-z", PlanKey: "z", Status: "queued"}}, "round 3: 1 card, 0 done."},
		{"round 1 with x", factoryd.Plan{Round: 1, Outline: []string{"x"}, Cards: []factoryd.PlanCard{{Key: "a", Round: 1}}}, []kernel.Task{{ID: "t-a", PlanKey: "a", Status: "done"}}, "round 1: 1 card, 1 done. Still to plan: x."},
		{"round 1 alone", factoryd.Plan{Round: 1, Cards: []factoryd.PlanCard{{Key: "a", Round: 1}}}, []kernel.Task{{ID: "t-a", PlanKey: "a", Status: "done"}}, ""},
		{"before rounds", factoryd.Plan{Cards: []factoryd.PlanCard{{Key: "a"}}}, []kernel.Task{{ID: "t-a", PlanKey: "a", Status: "done"}}, ""},
	} {
		if got := factoryd.RoundLine(tc.p, tc.cards); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// The board's lines of a plan's rounds: one per round with a card in the
// plan, the plan's round marked current, then one per part still to plan.
// nil when the line is empty.
func TestRoundItems(t *testing.T) {
	five, cards := roundsFive()
	for _, tc := range []struct {
		name  string
		p     factoryd.Plan
		cards []kernel.Task
		want  []factoryd.RoundItem
	}{
		{"round 2 of five", five, cards, []factoryd.RoundItem{
			{Text: "round 1: 1 card, 1 done."},
			{Text: "round 2: 5 cards, 4 done. This round.", Current: true},
			{Text: "still to plan: the console", Still: true},
			{Text: "still to plan: the scheduler", Still: true},
		}},
		{"round 3", factoryd.Plan{Round: 3, Cards: []factoryd.PlanCard{{Key: "z", Round: 3}}}, []kernel.Task{{ID: "t-z", PlanKey: "z", Status: "queued"}},
			[]factoryd.RoundItem{{Text: "round 3: 1 card, 0 done. This round.", Current: true}}},
		{"round 1 with x", factoryd.Plan{Round: 1, Outline: []string{"x"}, Cards: []factoryd.PlanCard{{Key: "a", Round: 1}}}, []kernel.Task{{ID: "t-a", PlanKey: "a", Status: "done"}},
			[]factoryd.RoundItem{{Text: "round 1: 1 card, 1 done. This round.", Current: true}, {Text: "still to plan: x", Still: true}}},
		{"round 1 alone", factoryd.Plan{Round: 1, Cards: []factoryd.PlanCard{{Key: "a", Round: 1}}}, []kernel.Task{{ID: "t-a", PlanKey: "a", Status: "done"}}, nil},
		{"before rounds", factoryd.Plan{Cards: []factoryd.PlanCard{{Key: "a"}}}, []kernel.Task{{ID: "t-a", PlanKey: "a", Status: "done"}}, nil},
	} {
		if got := factoryd.RoundItems(tc.p, tc.cards); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}
