package gates_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

const ruleFile = "architecture/layers.json"

func architectTree(t *policy.Tree) {
	g1Classes(0)(t)
	d := &t.Document.Risk
	d.Classes = slices.Insert(d.Classes, 1, policy.RiskClass{Name: "architecture", Outcome: policy.OutcomeArchitect})
	d.Rules = append(d.Rules, policy.RiskRule{Class: "architecture", Paths: []string{"architecture/**"}})
	p := t.Projects["repo"]
	p.Architect = &policy.Architect{Rules: []string{"structure/*"}, File: ruleFile}
	t.Projects["repo"] = p
}

// The finding names every refused path and the action that fits.
func TestTheArchitectFindingNamesThePaths(t *testing.T) {
	want := "this card changes architecture/decisions/0004-x.md, architecture/layers.json, which only the factory's switch and the architect's audit may change. " +
		"Undo that change. If a structure rule stands in the way of the card, leave the code as the card needs it: the architect decides after the second refusal."
	if got := factoryd.ArchitectFinding([]string{"architecture/decisions/0004-x.md", ruleFile}); got != want {
		t.Fatalf("finding\n%s\nwant\n%s", got, want)
	}
}

// Only the factory's switch, the architect's own cards and the cards below
// a card of the architect, walked to the root, may change a path of the
// class architect. A card of an architect's plan, which switches its rule
// off, may not change the rule file.
func TestOnlyTheSwitchAndTheArchitectMayChangeArchitecture(t *testing.T) {
	record := "architecture/decisions/0004-the-board-reader-leaves-the-engine.md"
	for name, tc := range map[string]struct {
		source string
		chain  []string // the sources of the card's parents, its parent first
		file   string
		want   []string
	}{
		"the switch":                                     {kernel.SourceRulesSwitch, []string{kernel.SourceWebhook}, ruleFile, nil},
		"the architect's audit":                          {kernel.SourceArchitect, nil, ruleFile, nil},
		"a card of an architect's plan":                  {kernel.SourcePlan, []string{kernel.SourceArchitect}, record, nil},
		"a grandchild of an architect's plan":            {kernel.SourceDelegate, []string{kernel.SourcePlan, kernel.SourceArchitect}, record, nil},
		"a card of an architect's plan on the rule file": {kernel.SourcePlan, []string{kernel.SourceArchitect}, ruleFile, []string{ruleFile}},
		"a card of another plan":                         {kernel.SourcePlan, []string{kernel.SourceWebhook}, ruleFile, []string{ruleFile}},
		"a grandchild of another plan":                   {kernel.SourceDelegate, []string{kernel.SourcePlan, kernel.SourceWebhook}, record, []string{record}},
		"a card with no plan":                            {kernel.SourceAPI, nil, ruleFile, []string{ruleFile}},
		"the successor of the architect's audit":         {kernel.SourceSuccessor, []string{kernel.SourceWebhook}, ruleFile, nil},
		"a factory revert":                               {kernel.SourceRevert, nil, ruleFile, nil},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, architectTree)
			g1Pull(r, map[string]string{tc.file: "{}\n"})
			parent := ""
			for i := len(tc.chain) - 1; i >= 0; i-- {
				id := "up" + string(rune('a'+i))
				k := kernel.Task{ID: id, Kind: "agent", Track: "direct", Status: "running", Repository: repoFull, Objective: "the parent", Source: tc.chain[i], Parent: parent, IssueNumber: int64(10 + i)}
				if i == len(tc.chain)-1 {
					k.Track = policy.TrackPlan
					if tc.chain[i] == kernel.SourceArchitect {
						k.Objective = "Architecture: The board reader leaves the engine\n\nStructure rule this plan switches off: structure/engine-importers.\n\nMove it.\n\nDecision record."
					}
				}
				if err := r.pg.CreateTask(t.Context(), k); err != nil {
					t.Fatal(err)
				}
				parent = id
			}
			if tc.source == kernel.SourceSuccessor {
				// the audit card, the root's child, whose work the card carries on
				if err := r.pg.CreateTask(t.Context(), kernel.Task{ID: "t-audit", Kind: "agent", Track: "direct", Status: "closed", Repository: repoFull, Objective: "Architecture audit: X\n\nSwitch them on.",
					Source: kernel.SourceArchitect, Parent: parent, IssueNumber: 30}); err != nil {
					t.Fatal(err)
				}
				exec(t, r.pg, `DELETE FROM tasks WHERE id = $1`, r.task)
				r.task = activityio.SuccessorID("t-audit")
			}
			r.card(func(c *kernel.Task) { c.Source, c.Parent = tc.source, parent })
			g, err := g1Policy(r)
			if err != nil {
				t.Fatal(err)
			}
			if g.Class != "normal" || g.Outcome != policy.OutcomeAuto {
				t.Fatalf("class %q outcome %q, want the default class normal", g.Class, g.Outcome)
			}
			var want []string
			if tc.want != nil {
				want = []string{factoryd.ArchitectFinding(tc.want)}
			}
			if !slices.Equal(g.Cheats, want) {
				t.Fatalf("findings %q, want %q", g.Cheats, want)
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
