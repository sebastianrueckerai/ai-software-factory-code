package gates_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func architectTree(t *policy.Tree) {
	g1Classes(0)(t)
	d := &t.Document.Risk
	d.Classes = slices.Insert(d.Classes, 1, policy.RiskClass{Name: "architecture", Outcome: policy.OutcomeArchitect})
	d.Rules = append(d.Rules, policy.RiskRule{Class: "architecture", Paths: []string{"architecture/**"}})
}

const architectFinding = "This card changes architecture/layers.json, and only a plan that the architect started may change architecture/. Undo that change. If the card cannot be done without it, say so and stop: the architect decides."

func TestOnlyAnArchitectsPlanMayChangeArchitecture(t *testing.T) {
	for name, tc := range map[string]struct {
		parentSource string
		want         bool
	}{
		"a card of an architect's plan": {kernel.SourceArchitect, true},
		"a card of another plan":        {kernel.SourcePlan, false},
		"a card with no plan":           {"", false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, architectTree)
			g1Pull(r, map[string]string{"architecture/layers.json": "{}\n"})
			card := func(c *kernel.Task) {}
			if tc.parentSource != "" {
				if err := r.pg.CreateTask(t.Context(), kernel.Task{ID: "plan1", Kind: "agent", Track: "direct", Status: "running", Repository: repoFull, Objective: "the plan", Source: tc.parentSource, IssueNumber: 3}); err != nil {
					t.Fatal(err)
				}
				card = func(c *kernel.Task) { c.Parent, c.Source = "plan1", kernel.SourcePlan }
			}
			r.card(card)
			g, err := g1Policy(r)
			if err != nil {
				t.Fatal(err)
			}
			if g.Class != "normal" || g.Outcome != policy.OutcomeAuto {
				t.Fatalf("class %q outcome %q, want the default class normal", g.Class, g.Outcome)
			}
			if got := slices.Contains(g.Cheats, architectFinding); got == tc.want {
				t.Fatalf("findings %q: finding present = %v, want %v", g.Cheats, got, !tc.want)
			}
		})
	}
}

func TestACardOutsideArchitectureIsUnaffected(t *testing.T) {
	r := newRig(t, architectTree)
	g1Pull(r, map[string]string{"README.md": "x\n"})
	g, err := g1Policy(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Cheats) != 0 {
		t.Fatalf("findings = %q, want none", g.Cheats)
	}
}
