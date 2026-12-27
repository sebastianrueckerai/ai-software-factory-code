package gates_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

const (
	ruleFile   = "architecture/layers.json"
	engineRule = "structure/engine-importers"
)

func architectTree(t *policy.Tree) {
	g1Classes(0)(t)
	d := &t.Document.Risk
	d.Classes = slices.Insert(d.Classes, 1, policy.RiskClass{Name: "architecture", Outcome: policy.OutcomeArchitect})
	d.Rules = append(d.Rules, policy.RiskRule{Class: "architecture", Paths: []string{"architecture/**"}})
	p := t.Projects["repo"]
	a := layers
	p.Architect = &a
	t.Projects["repo"] = p
}

// layers is the architect of architectTree's project.
var layers = policy.Architect{Rules: []string{"structure/*"}, File: ruleFile}

// The finding names every refused path and the action that fits it: the
// rule file's change is undone, as the architect decides a structure rule
// that stands in the card's way once it refused the card one time more
// than the project's attempts; a change to another path the card needs
// stays, and the session asks a human with escalate whether to land it.
func TestTheArchitectFindingNamesThePathsAndTheWayOn(t *testing.T) {
	const (
		record = "architecture/decisions/0004-x.md"
		module = ".forgejo/layers/go.mod"
		state  = " which only the factory's switch and the architect's audit may change."
		undo   = " Undo the change to architecture/layers.json: if a structure rule stands in the way of the card, leave the code as the card needs it, and the architect decides after 2 refusals."
	)
	twice := 2
	for _, tc := range []struct {
		paths []string
		arch  policy.Architect
		want  string
	}{
		{[]string{ruleFile}, policy.Architect{File: ruleFile, Attempts: &twice}, "this card changes architecture/layers.json," + state +
			" Undo the change to architecture/layers.json: if a structure rule stands in the way of the card, leave the code as the card needs it, and the architect decides after 3 refusals."},
		{[]string{ruleFile}, layers, "this card changes architecture/layers.json," + state + undo},
		{[]string{module}, layers, "this card changes .forgejo/layers/go.mod," + state +
			" If the card needs the change to .forgejo/layers/go.mod, keep it and build nothing around it: ask a human with `escalate` whether to land it, naming the path, what it changes and why; else undo it."},
		{[]string{record, ruleFile}, layers, "this card changes architecture/decisions/0004-x.md, architecture/layers.json," + state + undo +
			" If the card needs the change to architecture/decisions/0004-x.md, keep it and build nothing around it: ask a human with `escalate` whether to land it, naming the path, what it changes and why; else undo it."},
	} {
		if got := factoryd.ArchitectFinding(tc.paths, &tc.arch); got != tc.want {
			t.Errorf("finding on %v\n%s\nwant\n%s", tc.paths, got, tc.want)
		}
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
				want = []string{factoryd.ArchitectFinding(tc.want, &layers)}
			}
			if !slices.Equal(g.Cheats, want) {
				t.Fatalf("findings %q, want %q", g.Cheats, want)
			}
		})
	}
}

// With the rule program in the class architecture ahead of the forbidden
// rest of .forgejo, as the infra policy holds it, a card that changes the
// program gets the architect's finding, and the architect's card and a
// card of its plan change it.
func TestTheRuleProgramIsTheArchitects(t *testing.T) {
	const program = ".forgejo/layers/main.go"
	for name, tc := range map[string]struct {
		source string
		parent string // the source of the card's parent, the plan's root; "" for none
		want   []string
	}{
		"a card with no plan":           {kernel.SourceAPI, "", []string{factoryd.ArchitectFinding([]string{program}, &layers)}},
		"a card of another plan":        {kernel.SourcePlan, kernel.SourceWebhook, []string{factoryd.ArchitectFinding([]string{program}, &layers)}},
		"the architect's audit":         {kernel.SourceArchitect, kernel.SourceWebhook, nil},
		"a card of an architect's plan": {kernel.SourcePlan, kernel.SourceArchitect, nil},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, func(tr *policy.Tree) {
				architectTree(tr)
				d := &tr.Document.Risk
				d.Rules = slices.Insert(d.Rules, 0, policy.RiskRule{Class: "architecture", Paths: []string{".forgejo/layers/**"}})
			})
			g1Pull(r, map[string]string{program: "package main\n", "main.go": "package main\n"})
			parent := ""
			if tc.parent != "" {
				parent = "up"
				if err := r.pg.CreateTask(t.Context(), kernel.Task{ID: parent, Kind: "agent", Track: policy.TrackPlan, Status: "running", Repository: repoFull,
					Objective: "the plan", Source: tc.parent, IssueNumber: 10}); err != nil {
					t.Fatal(err)
				}
			}
			r.card(func(c *kernel.Task) { c.Source, c.Parent = tc.source, parent })
			g, err := g1Policy(r)
			if err != nil {
				t.Fatal(err)
			}
			if g.Class != "normal" || !slices.Equal(g.Paths, []string{"main.go"}) {
				t.Fatalf("class %q paths %q, want the default class normal on main.go", g.Class, g.Paths)
			}
			if !slices.Equal(g.Cheats, tc.want) {
				t.Fatalf("findings %q, want %q", g.Cheats, tc.want)
			}
		})
	}
}

// The pin files of factory/update.yaml are the factory's move on an update
// card, which its sessions cannot push to: the gate passes them, and no
// other file of the rule program, before a session and after one.
func TestAnUpdateCardMovesTheRuleProgramsPins(t *testing.T) {
	const pin, program = ".forgejo/layers/go.mod", ".forgejo/layers/main.go"
	for name, tc := range map[string]struct {
		source   string
		attempts int
		paths    []string
		want     []string
	}{
		"the move alone":             {kernel.SourceBump, 0, []string{pin}, nil},
		"the move after a session":   {kernel.SourceBump, 1, []string{pin}, nil},
		"a session's own change":     {kernel.SourceBump, 1, []string{pin, program}, []string{factoryd.ArchitectFinding([]string{program}, &layers)}},
		"another card's same change": {kernel.SourceAPI, 0, []string{pin}, []string{factoryd.ArchitectFinding([]string{pin}, &layers)}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, func(tr *policy.Tree) {
				architectTree(tr)
				d := &tr.Document.Risk
				d.Rules = slices.Insert(d.Rules, 0, policy.RiskRule{Class: "architecture", Paths: []string{".forgejo/layers/**"}})
			})
			r.fj.Commit(repoFull, "main", "the update file", map[string]string{policy.UpdatePath: "list: [l]\napply: [a]\npins: [" + pin + "]\n"})
			files := map[string]string{"main.go": "package main\n"}
			for _, p := range tc.paths {
				files[p] = "changed\n"
			}
			g1Pull(r, files)
			r.card(func(c *kernel.Task) { c.Source = tc.source })
			if _, err := r.pg.DB().ExecContext(t.Context(), `UPDATE tasks SET attempts = $1`, tc.attempts); err != nil {
				t.Fatal(err)
			}
			g, err := g1Policy(r)
			if err != nil || !slices.Equal(g.Cheats, tc.want) {
				t.Fatalf("findings %q (%v), want %q", g.Cheats, err, tc.want)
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

// offOnMain is main's rule file, where another plan holds a rule off.
const offOnMain = "{\n  \"engine\": \"internal/factoryd\",\n  \"off\": {\"structure/pg-name\": [\"t-other\"], \"structure/client-imports\": [\"t-root\", \"t-other\"]}\n}\n"

// The gate compares what a switch or the audit does to off with main: a
// switch adds its plan's root under the plan's rules or removes that root
// alone, and the audit
// removes its plan's root from every list, and a key whose list is then
// empty, alone. Each other change is a finding that names the entry.
func TestTheGateComparesWhatACardDoesToOff(t *testing.T) {
	const others = "\"structure/pg-name\": [\"t-other\"]"
	for name, tc := range map[string]struct {
		audit bool
		off   string
		want  []string
	}{
		"the switch adds the plan's rule": {false, "{" + others + ", \"structure/client-imports\": [\"t-root\", \"t-other\"], \"structure/engine-importers\": [\"t-root\"]}", nil},
		"the switch adds another rule": {false, "{" + others + ", \"structure/client-imports\": [\"t-root\", \"t-other\"], \"structure/kernel-imports\": [\"t-root\"]}",
			[]string{"off: this card adds t-root under structure/kernel-imports, and a switch adds only its plan's root t-root under the plan's rules (structure/engine-importers). Undo that change."}},
		"the switch removes another plan's hold": {false, "{\"structure/client-imports\": [\"t-root\", \"t-other\"], \"structure/engine-importers\": [\"t-root\"]}",
			[]string{"off: this card removes t-other from structure/pg-name, and a switch removes only its plan's root t-root. Undo that change."}},
		"the switch removes its plan's root": {false, "{" + others + ", \"structure/client-imports\": [\"t-other\"]}", nil},
		"the switch changes another key": {false, "{" + others + ", \"structure/client-imports\": [\"t-root\", \"t-other\"], \"structure/engine-importers\": [\"t-root\"]}, \"words\": \"internal/words\"",
			[]string{"the switch changes the key words of architecture/layers.json, and a switch changes off alone. Undo that change."}},
		"the audit removes its root": {true, "{" + others + ", \"structure/client-imports\": [\"t-other\"]}", nil},
		"the audit leaves its root": {true, "{" + others + ", \"structure/client-imports\": [\"t-root\", \"t-other\"]}",
			[]string{"off: structure/client-imports still holds t-root: remove it from the list, and remove the key if its list is then empty."}},
		"the audit removes another plan's hold": {true, "{\"structure/client-imports\": [\"t-other\"]}",
			[]string{"off: this card removes t-other from structure/pg-name, and the audit's card removes only its plan's root t-root. Undo that change."}},
		"the audit adds a hold": {true, "{" + others + ", \"structure/client-imports\": [\"t-other\"], \"all\": [\"t-root\"]}",
			[]string{"off: this card adds t-root under all, and the audit's card adds nothing. Undo that change.",
				"off: all still holds t-root: remove it from the list, and remove the key if its list is then empty."}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, architectTree)
			r.base = r.fj.Commit(repoFull, "main", "the rules", map[string]string{ruleFile: offOnMain})
			engine := "internal/factoryd"
			if tc.audit {
				// an audit fits the rest of the file too
				engine = "internal/engine"
			}
			g1Pull(r, map[string]string{ruleFile: "{\n  \"engine\": \"" + engine + "\",\n  \"off\": " + tc.off + "\n}\n"})
			if err := r.pg.CreateTask(t.Context(), kernel.Task{ID: "t-root", Kind: "agent", Track: policy.TrackPlan, Status: "running", Repository: repoFull, Objective: "Board reader\n\nMove it.", IssueNumber: 9}); err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(plans.Plan{Spec: &plans.Spec{Outcome: "o", RulesOff: []string{engineRule}, RulesOffReason: "r"}})
			if _, err := r.pg.AddPlanRevision(t.Context(), "t-root", raw, "sum"); err != nil {
				t.Fatal(err)
			}
			source := kernel.SourceRulesSwitch
			if tc.audit {
				source = kernel.SourceArchitect
			}
			r.card(func(c *kernel.Task) { c.Source, c.Parent = source, "t-root" })
			g, err := g1Policy(r)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(g.Cheats, tc.want) {
				t.Fatalf("findings\n%q\nwant\n%q", g.Cheats, tc.want)
			}
		})
	}
}
