package planning_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

const (
	engineRule   = "structure/engine-importers"
	rulesReason  = "The links move out of the engine into a part of their own."
	ruleFilePath = "architecture/layers.json"
)

// withArchitect runs the world with the link shortener's architect block,
// which names file as its rule file, and main holds layersOnMain there.
func withArchitect(w *world, file string) {
	w.t.Helper()
	architectBlock(w, file)
	w.f.Commit("linkshort/linkshort", "main", "the rules", map[string]string{file: layersOnMain})
}

// architectBlock gives the link shortener the architect block that names
// file as its rule file, and leaves main as it is.
func architectBlock(w *world, file string) {
	w.t.Helper()
	w.edit(func(v *policy.Version) {
		p := v.Projects["linkshort"]
		p.Architect = &policy.Architect{Rules: []string{"structure/*"}, File: file}
		v.Projects["linkshort"] = p
	})
}

// The spec's put finds each fault of rules_off by name with the action
// that fits, and its hand-in refuses it and a spec that names no list,
// and stores a sound list. A rule it names is a rule of the rule file on
// main, and a file that cannot be read names none.
func TestTheSpecFilingRefusesEachFaultOfRulesOff(t *testing.T) {
	spec := func(off []string, reason string) specPart {
		return specPart{Spec: answers.SpecBody{Outcome: "A link shortener: links with slugs that redirect and count clicks.",
			RulesOff: off, RulesOffReason: reason}, Summary: "The foundation first, then links and redirects."}
	}
	const (
		missing   = "file_spec: the spec names no rules_off: put_spec rules_off with the structure rules this plan breaks on purpose, or all, or an empty list for a plan that changes no architecture"
		noReason  = "put_spec: rules_off_reason is missing: say in one sentence why the plan must break the rules"
		allBeside = "put_spec: rules_off holds all beside other rules: give all alone, or the rules alone"
		noBlock   = "put_spec: rules_off: this project's file has no architect block, so no plan switches structure rules off: give an empty list and plan the work within the rules"
		noFile    = "put_spec: rules_off: architecture/layers.json is not on main, so there is no rule to switch off: give an empty list and plan the work within the rules"
		broken    = "put_spec: rules_off: architecture/layers.json on main cannot be read (unexpected end of JSON input), so no rule can be named: give an empty list and plan the work within the rules"
		noRules   = "put_spec: rules_off: architecture/layers.json on main cannot be read (it holds no object rules), so no rule can be named: give an empty list and plan the work within the rules"
	)
	for name, c := range map[string]struct {
		architect string // the rule file; "-" for no architect block
		onMain    string // the rule file on main instead of layersOnMain; "-" for none
		part      specPart
		want      []string
	}{
		"no list":       {ruleFilePath, "", spec(nil, ""), []string{missing}},
		"an empty list": {"-", "", spec([]string{}, ""), nil},
		"a rule":        {ruleFilePath, "", spec([]string{engineRule}, rulesReason), nil},
		"all":           {ruleFilePath, "", spec([]string{"all"}, rulesReason), nil},
		"a name without its prefix": {ruleFilePath, "", spec([]string{"engine-importers"}, rulesReason),
			[]string{`put_spec: rules_off: "engine-importers" is no rule name: name a rule as structure/ and lower-case letters, digits and hyphens, as the check prints it, or give all`}},
		"a capital letter": {ruleFilePath, "", spec([]string{"structure/Engine"}, rulesReason),
			[]string{`put_spec: rules_off: "structure/Engine" is no rule name: name a rule as structure/ and lower-case letters, digits and hyphens, as the check prints it, or give all`}},
		"all beside a rule":  {ruleFilePath, "", spec([]string{"all", engineRule}, rulesReason), []string{allBeside}},
		"no reason":          {ruleFilePath, "", spec([]string{engineRule}, " "), []string{noReason}},
		"no architect block": {"-", "", spec([]string{engineRule}, rulesReason), []string{noBlock}},
		"a rule the file lacks": {ruleFilePath, "", spec([]string{"structure/pg-name"}, rulesReason),
			[]string{`put_spec: rules_off: "structure/pg-name" is no rule of architecture/layers.json on main: name one of structure/client-imports, structure/engine-importers, structure/kernel-imports, or all`}},
		"two rules the file lacks": {ruleFilePath, "", spec([]string{"structure/pg-name", engineRule, "structure/new-names"}, rulesReason), []string{
			`put_spec: rules_off: "structure/pg-name" is no rule of architecture/layers.json on main: name one of structure/client-imports, structure/engine-importers, structure/kernel-imports, or all`,
			`put_spec: rules_off: "structure/new-names" is no rule of architecture/layers.json on main: name one of structure/client-imports, structure/engine-importers, structure/kernel-imports, or all`}},
		"no rule file on main":             {ruleFilePath, "-", spec([]string{engineRule}, rulesReason), []string{noFile}},
		"all with no rule file":            {ruleFilePath, "-", spec([]string{"all"}, rulesReason), nil},
		"a broken rule file":               {ruleFilePath, "{", spec([]string{engineRule, "structure/client-imports"}, rulesReason), []string{broken}},
		"a rule file without rules":        {ruleFilePath, "{\n  \"off\": {}\n}\n", spec([]string{engineRule}, rulesReason), []string{noRules}},
		"an empty list with a broken file": {ruleFilePath, "{", spec([]string{}, ""), nil},
	} {
		t.Run(name, func(t *testing.T) {
			w := stagesStart(t, func(w *world) {
				switch {
				case c.architect == "-":
				case c.onMain == "-":
					architectBlock(w, c.architect)
				case c.onMain == "":
					withArchitect(w, c.architect)
				default:
					architectBlock(w, c.architect)
					w.f.Commit("linkshort/linkshort", "main", "other rules", map[string]string{c.architect: c.onMain})
				}
			})
			res, err := w.stagesFile(stagesStepSpec, c.part)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(res.Findings, c.want) {
				t.Fatalf("findings\n%q\nwant\n%q", res.Findings, c.want)
			}
		})
	}
}

// rulesPlan is testPlan switching off rules with reason.
func rulesPlan(reason string, rules ...string) plans.Plan {
	p := testPlan()
	p.Spec.RulesOff, p.Spec.RulesOffReason = append([]string{}, rules...), reason
	return p
}

// confirmation is the text of revision n's confirmation question of
// t-plan, "" when it asks none.
func confirmation(w *world, n int) string {
	w.t.Helper()
	qs, err := w.pg.PlanQuestions(context.Background(), "t-plan", n)
	if err != nil {
		w.t.Fatal(err)
	}
	for _, q := range qs {
		if q.Kind == plans.QuestionConfirmation {
			return q.Text
		}
	}
	return ""
}

// The confirmation names the rules the plan switches off and why, after
// the outcome. Once confirmed, a revision that changes the list or the
// reason asks again, and one that keeps both asks nothing.
func TestTheConfirmationNamesTheRulesOffAndAsksAgainWhenTheyChange(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		next plans.Plan
		asks bool
	}{
		"another rule":   {rulesPlan(rulesReason, engineRule, "structure/client-imports"), true},
		"another reason": {rulesPlan("The links leave the engine for good.", engineRule), true},
		"the same rules": {rulesPlan(rulesReason, engineRule), false},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			withArchitect(w, ruleFilePath)
			questRequest(w, rulesPlan(rulesReason, engineRule))
			want := "\nOutcome: A link shortener: links with slugs that redirect and count clicks.\nThis plan switches off structure rules: structure/engine-importers. " +
				rulesReason + "\nGlossary: "
			if got := confirmation(w, 1); !strings.Contains(got, want) {
				t.Fatalf("confirmation\n%s\nwant it to hold\n%s", got, want)
			}
			idx, _, err := w.pg.ConfirmationIndex(ctx, "t-plan", 1)
			if err != nil {
				t.Fatal(err)
			}
			if err := w.pg.AnswerPlanQuestions(ctx, "t-plan", 1, []factoryd.PlanAnswer{{Idx: idx, Decision: plans.DecisionConfirm}}, "alice"); err != nil {
				t.Fatal(err)
			}
			next := c.next
			next.Cards[1].Brief = "Create, list and delete links, each with its owner."
			if res, err := questFile(w, next); err != nil || len(res.Findings) > 0 || res.Revision != 2 {
				t.Fatalf("revision 2: %+v (%v)", res, err)
			}
			if err := w.activity(plans.ActivityRequestPlan, nil, "t-plan", 2, int64(7)); err != nil {
				t.Fatal(err)
			}
			if got := confirmation(w, 2); (got != "") != c.asks {
				t.Fatalf("revision 2 asks %q, want a confirmation %v", got, c.asks)
			}
		})
	}
	all := rulesPlan(rulesReason, "all")
	if got := factoryd.ConfirmationQuestion(1, all, nil); !strings.Contains(got, "\nThis plan switches off structure rules: all. "+rulesReason+"\n") {
		t.Errorf("all: %s", got)
	}
}

// The plan the architect started outside any plan switches off the rule
// its spec names: a filing without it is refused, one with it or with all
// is stored.
func TestAnArchitectsPlanSwitchesOffItsRule(t *testing.T) {
	for name, c := range map[string]struct {
		off  []string
		want []string
	}{
		"none":     {[]string{}, []string{"put_spec: rules_off lacks structure/engine-importers, which the architect switched off for this plan: add it"}},
		"another":  {[]string{"structure/client-imports"}, []string{"put_spec: rules_off lacks structure/engine-importers, which the architect switched off for this plan: add it"}},
		"the rule": {[]string{engineRule}, nil},
		"all":      {[]string{"all"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			w := stagesStart(t, func(w *world) {
				withArchitect(w, ruleFilePath)
				w.exec(`UPDATE tasks SET source = 'architect', objective = $1 WHERE id = 't-plan'`,
					"Architecture: The links leave the engine\n\nStructure rule this plan switches off: "+engineRule+".\n\nMove the links out of the engine.\n\nDecision record.")
			})
			res, err := w.stagesFile(stagesStepSpec, specPart{Spec: answers.SpecBody{Outcome: "The links leave the engine.", RulesOff: c.off, RulesOffReason: rulesReason},
				Summary: "One card moves the links."})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(res.Findings, c.want) {
				t.Fatalf("findings\n%q\nwant\n%q", res.Findings, c.want)
			}
		})
	}
}

const layersOnMain = "{\n  \"rules\": {\"structure/kernel-imports\": {}, \"structure/engine-importers\": {}, \"structure/client-imports\": {}},\n  \"off\": {}\n}\n"

// switchOf is the one switch card of t-plan.
func switchOf(w *world) kernel.Task {
	w.t.Helper()
	children, err := w.pg.TasksByParent(context.Background(), "t-plan")
	if err != nil {
		w.t.Fatal(err)
	}
	var out []kernel.Task
	for _, k := range children {
		if k.Source == kernel.SourceRulesSwitch {
			out = append(out, k)
		}
	}
	if len(out) != 1 {
		w.t.Fatalf("%d switch cards, want 1: %+v", len(out), out)
	}
	return out[0]
}

// A confirmed plan that switches rules off opens, before any card starts,
// the factory's pull request that adds the plan's root under each rule in
// the rule file's off, files its card with the source rules-switch, tells
// the human's inbox, and has every card of the round depend on it, in the
// store and on the issues. A second filing of the same revision opens no
// second one. A plan that switches no rule off opens none.
func TestAPlanThatSwitchesRulesOffOpensTheSwitchBeforeItsCards(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	withArchitect(w, ruleFilePath)
	questRequest(w, rulesPlan(rulesReason, engineRule))
	idx, _, err := w.pg.ConfirmationIndex(ctx, "t-plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.pg.AnswerPlanQuestions(ctx, "t-plan", 1, []factoryd.PlanAnswer{{Idx: idx, Decision: plans.DecisionConfirm}}, "alice"); err != nil {
		t.Fatal(err)
	}
	questRun(w)
	for range 2 {
		if ref := w.mustRequest("t-plan", 1); len(ref.Refused) > 0 || len(ref.Filed) == 0 {
			t.Fatalf("ref %+v, want the cards filed", ref)
		}
	}
	sw := switchOf(w)
	if sw.Parent != "t-plan" || sw.PRNumber == 0 || sw.Track != "direct" || !slices.Contains(w.wf.startedIDs(), sw.ID) {
		t.Fatalf("switch card %+v, want the plan's child with its pull request, started", sw)
	}
	pr := w.f.Issue("linkshort/linkshort", sw.PRNumber)
	head, ok := w.f.File(pr.Pull.HeadRepo, pr.Pull.Head, ruleFilePath)
	want := "{\n  \"rules\": {\"structure/kernel-imports\": {}, \"structure/engine-importers\": {}, \"structure/client-imports\": {}},\n  \"off\": {\n    \"structure/engine-importers\": [\n      \"t-plan\"\n    ]\n  }\n}\n"
	if !ok || head != want || pr.Pull.Base != "main" {
		t.Fatalf("the switch's %s on %s:\n%s\nwant\n%s", ruleFilePath, pr.Pull.Head, head, want)
	}
	if title := pr.Title; title != "Switch off structure rules for the plan Link shortener" {
		t.Errorf("pull request title %q", title)
	}
	var pokes []string
	rows, err := w.pg.DB().QueryContext(ctx, `SELECT detail->>'poke' FROM events WHERE task_id = $1 AND kind = $2 ORDER BY id`, sw.ID, kernel.EventCardFiled)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			t.Fatal(err)
		}
		pokes = append(pokes, p)
	}
	rows.Close()
	if !slices.Equal(pokes, []string{`The plan "Link shortener" switches off structure rules: structure/engine-importers.`}) {
		t.Errorf("inbox lines %q", pokes)
	}
	cards, err := w.pg.PlanCards(ctx, "t-plan")
	if err != nil || len(cards) != 4 {
		t.Fatalf("%d cards (%v), want 4", len(cards), err)
	}
	for _, c := range cards {
		deps, err := w.pg.Dependencies(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(deps, func(d plans.Dependency) bool { return d.TaskID == sw.ID }) {
			t.Errorf("card %s waits on %+v, not on the switch", c.PlanKey, deps)
		}
		if !slices.ContainsFunc(w.f.Issue("linkshort/linkshort", c.IssueNumber).DependsOn, func(d forgetest.IssueRef) bool { return d.Number == sw.IssueNumber }) {
			t.Errorf("issue #%d of card %s does not depend on the switch's #%d", c.IssueNumber, c.PlanKey, sw.IssueNumber)
		}
	}

	plain := newWorld(t)
	withArchitect(plain, ruleFilePath)
	questRequest(plain, rulesPlan("", []string{}...))
	if children, _ := plain.pg.TasksByParent(ctx, "t-plan"); slices.ContainsFunc(children, func(k kernel.Task) bool { return k.Source == kernel.SourceRulesSwitch }) {
		t.Error("a plan with no rules off opened a switch")
	}
}

// confirm has alice confirm revision n of t-plan, as she does in the
// console.
func confirm(w *world, n int) {
	w.t.Helper()
	ctx := context.Background()
	idx, ok, err := w.pg.ConfirmationIndex(ctx, "t-plan", n)
	if err != nil || !ok {
		w.t.Fatalf("revision %d asks no confirmation (%v)", n, err)
	}
	if err := w.pg.AnswerPlanQuestions(ctx, "t-plan", n, []factoryd.PlanAnswer{{Idx: idx, Decision: plans.DecisionConfirm}}, "alice"); err != nil {
		w.t.Fatal(err)
	}
	questRun(w)
}

// A revision that drops the rules the plan holds off on main ends them as
// the plan's end does: the switch still open closes. When a card of the
// plan merged, the architect's audit card files below the plan's root.
// When none did, no audit files, and factoryd's own pull request switches
// the rules on again.
func TestARevisionThatDropsTheRulesEndsThem(t *testing.T) {
	for name, merged := range map[string]bool{"a card merged": true, "no card merged": false} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			w := newWorld(t)
			withArchitect(w, ruleFilePath)
			questRequest(w, rulesPlan(rulesReason, engineRule))
			confirm(w, 1)
			w.mustRequest("t-plan", 1)
			sw := switchOf(w)
			w.f.Commit("linkshort/linkshort", "main", "an earlier switch merged", map[string]string{ruleFilePath: "{\n  \"off\": {\"structure/kernel-imports\": [\"t-plan\"]}\n}\n"})
			if merged {
				cards, err := w.pg.PlanCards(ctx, "t-plan")
				if err != nil || len(cards) == 0 {
					t.Fatalf("cards %v (%v)", cards, err)
				}
				if _, err := w.pg.Record(ctx, kernel.Event{TaskID: cards[0].ID, Repository: "linkshort/linkshort", Kind: kernel.EventPullRequestMerged, At: time.Now(),
					Detail: map[string]any{"by": "factory"}}); err != nil {
					t.Fatal(err)
				}
			}
			dropped := testPlan()
			dropped.Cards[1].Brief = "Create, list and delete links, each with its owner."
			if res, err := questFile(w, dropped); err != nil || len(res.Findings) > 0 || res.Revision != 2 {
				t.Fatalf("revision 2: %+v (%v)", res, err)
			}
			if err := w.activity(plans.ActivityRequestPlan, nil, "t-plan", 2, int64(7)); err != nil {
				t.Fatal(err)
			}
			confirm(w, 2)
			w.mustRequest("t-plan", 2)
			children, err := w.pg.TasksByParent(ctx, "t-plan")
			if err != nil {
				t.Fatal(err)
			}
			var audits, on []string
			for _, k := range children {
				title, _, _ := strings.Cut(k.Objective, "\n\n")
				switch {
				case factoryd.IsAuditCard(k):
					audits = append(audits, title)
				case k.Source == kernel.SourceRulesSwitch && k.ID != sw.ID:
					on = append(on, title)
				}
			}
			wantAudits, wantOn := []string{"Architecture audit: Link shortener"}, []string(nil)
			if !merged {
				wantAudits, wantOn = nil, []string{"Switch on structure rules for the plan Link shortener"}
			}
			if !slices.Equal(audits, wantAudits) || !slices.Equal(on, wantOn) {
				t.Errorf("audit cards %q, switches on %q, want %q and %q", audits, on, wantAudits, wantOn)
			}
			if is := w.f.Issue("linkshort/linkshort", sw.IssueNumber); is.State != "closed" {
				t.Errorf("the open switch's issue is %s, want it closed", is.State)
			}
		})
	}
}

// The filing bounds rules_off at 20 rules and its reason at 60 words.
func TestTheSpecFilingBoundsRulesOff(t *testing.T) {
	var many []string
	rules := map[string]any{engineRule: map[string]any{}}
	for i := range 21 {
		many = append(many, fmt.Sprintf("structure/rule-%d", i))
		rules[many[i]] = map[string]any{}
	}
	file, err := json.Marshal(map[string]any{"rules": rules})
	if err != nil {
		t.Fatal(err)
	}
	words := strings.TrimSpace(strings.Repeat("word ", 61))
	for name, c := range map[string]struct {
		off    []string
		reason string
		want   []string
	}{
		"20 rules": {many[:20], rulesReason, nil},
		"21 rules": {many, rulesReason, []string{"put_spec: rules_off: 21 rules, at most 20: give all"}},
		"60 words": {[]string{engineRule}, strings.TrimSpace(strings.Repeat("word ", 60)), nil},
		"61 words": {[]string{engineRule}, words, []string{"put_spec: rules_off_reason: 61 words, at most 60"}},
	} {
		t.Run(name, func(t *testing.T) {
			w := stagesStart(t, func(w *world) {
				architectBlock(w, ruleFilePath)
				w.f.Commit("linkshort/linkshort", "main", "many rules", map[string]string{ruleFilePath: string(file)})
			})
			res, err := w.stagesFile(stagesStepSpec, specPart{Spec: answers.SpecBody{Outcome: "A link shortener.", RulesOff: c.off, RulesOffReason: c.reason},
				Summary: "One card."})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(res.Findings, c.want) {
				t.Fatalf("findings\n%q\nwant\n%q", res.Findings, c.want)
			}
		})
	}
}

// A plan that switches rules off asks its confirmation also when it holds
// no criteria; one with neither asks none.
func TestAPlanWithRulesOffAndNoCriteriaAsksItsConfirmation(t *testing.T) {
	for name, c := range map[string]struct {
		rules []string
		asks  bool
	}{
		"rules off": {[]string{engineRule}, true},
		"none":      {[]string{}, false},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			withArchitect(w, ruleFilePath)
			p := w.newPlanTask("alice")
			plan := rulesPlan(rulesReason, c.rules...)
			plan.Criteria = nil
			for i := range plan.Cards {
				plan.Cards[i].Acceptance = []plans.PlanItem{{Text: "go test ./... passes"}}
			}
			n := p.store(plan)
			w.mustRequest(p.id, n)
			got := confirmation(w, n)
			if (got != "") != c.asks {
				t.Fatalf("confirmation %q, want one %v", got, c.asks)
			}
			if c.asks && !strings.HasSuffix(got, "\nThis plan switches off structure rules: structure/engine-importers. "+rulesReason+
				"\nGlossary: slug: the short key a link gets; click: one redirect served\nThe plan's comment on this issue lists its cards and criteria. "+
				"A card with no issue is a draft whose brief is written. The factory files a draft as an issue only after this revision is confirmed.") {
				t.Errorf("confirmation\n%s", got)
			}
		})
	}
}

// A revision that drops rules names them in its confirmation.
func TestTheConfirmationNamesTheDroppedRules(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	withArchitect(w, ruleFilePath)
	questRequest(w, rulesPlan(rulesReason, engineRule, "structure/client-imports"))
	idx, _, err := w.pg.ConfirmationIndex(ctx, "t-plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.pg.AnswerPlanQuestions(ctx, "t-plan", 1, []factoryd.PlanAnswer{{Idx: idx, Decision: plans.DecisionConfirm}}, "alice"); err != nil {
		t.Fatal(err)
	}
	if res, err := questFile(w, rulesPlan(rulesReason, engineRule)); err != nil || len(res.Findings) > 0 || res.Revision != 2 {
		t.Fatalf("revision 2: %+v (%v)", res, err)
	}
	if err := w.activity(plans.ActivityRequestPlan, nil, "t-plan", 2, int64(7)); err != nil {
		t.Fatal(err)
	}
	want := "\nThis plan switches off structure rules: structure/engine-importers. " + rulesReason + "\nThis plan no longer switches off: structure/client-imports.\n"
	if got := confirmation(w, 2); !strings.Contains(got, want) {
		t.Fatalf("confirmation\n%s\nwant it to hold\n%s", got, want)
	}
}

// A replan's put_spec names only rules of the rule file on main, as the
// spec step's does, and its hand-in refuses another.
func TestTheReplanNamesOnlyRulesOfTheRuleFile(t *testing.T) {
	w := newWorld(t)
	withArchitect(w, ruleFilePath)
	questRequest(w, rulesPlan(rulesReason, engineRule))
	res, err := questFile(w, rulesPlan(rulesReason, engineRule, "structure/pg-name"))
	want := []string{`put_spec: rules_off: "structure/pg-name" is no rule of architecture/layers.json on main: name one of structure/client-imports, structure/engine-importers, structure/kernel-imports, or all`}
	if err != nil || !slices.Equal(res.Findings, want) {
		t.Fatalf("revision 2: %+v (%v), want the findings\n%q", res, err, want)
	}
}

// A rule the architect switched off inside the plan belongs to the plan:
// the next revision keeps it though its spec names none, its confirmation
// shows it, and the plan's rules do not end.
func TestARuleTheArchitectSwitchedOffStaysWithThePlan(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	withArchitect(w, ruleFilePath)
	questRequest(w, rulesPlan(""))
	confirm(w, 1)
	w.mustRequest("t-plan", 1)
	w.f.Commit("linkshort/linkshort", "main", "the architect's switch merged", map[string]string{ruleFilePath: "{\n  \"off\": {\"structure/kernel-imports\": [\"t-plan\"]}\n}\n"})
	tl, err := w.objects.Get(ctx, "sessions/t-plan/timeline.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	line := `{"step":"` + factoryd.StepRulesSwitchedOff + `","rule":"structure/kernel-imports","reason":"The links leave the kernel.","case":9}` + "\n"
	if err := w.objects.Put(ctx, "sessions/t-plan/timeline.jsonl", append(tl, line...)); err != nil {
		t.Fatal(err)
	}
	next := rulesPlan("")
	next.Cards[1].Brief = "Create, list and delete links, each with its owner."
	if res, err := questFile(w, next); err != nil || len(res.Findings) > 0 || res.Revision != 2 {
		t.Fatalf("revision 2: %+v (%v)", res, err)
	}
	if err := w.activity(plans.ActivityRequestPlan, nil, "t-plan", 2, int64(7)); err != nil {
		t.Fatal(err)
	}
	rev, _, err := w.pg.PlanRevision(ctx, "t-plan", 2)
	if err != nil {
		t.Fatal(err)
	}
	var stored plans.Plan
	if err := json.Unmarshal(rev.Plan, &stored); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(stored.Spec.RulesOff, []string{"structure/kernel-imports"}) {
		t.Errorf("revision 2 switches off %q, want the architect's rule", stored.Spec.RulesOff)
	}
	if got := confirmation(w, 2); !strings.Contains(got, "\nThis plan switches off structure rules: structure/kernel-imports.\n") {
		t.Errorf("confirmation of revision 2:\n%s", got)
	}
	children, err := w.pg.TasksByParent(ctx, "t-plan")
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(children, factoryd.IsAuditCard) {
		t.Error("the running plan filed its audit")
	}
}

// The rule of an architect's plan is the factory's own line at the head of
// its spec, not a line of the same words in the architect's text.
func TestTheRuleOfAnArchitectsPlanIsTheFactorysLine(t *testing.T) {
	root := kernel.Task{Source: kernel.SourceArchitect, Track: "plan", Objective: "Architecture: X\n\nStructure rule this plan switches off: structure/engine-importers.\n\n" +
		"Move it.\nStructure rule this plan switches off: structure/pg-name.\n\nDecision record."}
	if got := factoryd.ArchitectRuleOf(root); got != engineRule {
		t.Errorf("rule %q, want %s", got, engineRule)
	}
	root.Objective = "Architecture: X\n\nMove it.\nStructure rule this plan switches off: structure/pg-name.\n\nDecision record."
	if got := factoryd.ArchitectRuleOf(root); got != "" {
		t.Errorf("a line in the architect's text: rule %q, want none", got)
	}
}

// startRules has the world's plan t-plan, which switches off rules,
// confirmed and its cards filed behind its switch.
func startRules(w *world, rules ...string) kernel.Task {
	w.t.Helper()
	questRequest(w, rulesPlan(rulesReason, rules...))
	confirm(w, 1)
	w.withCompletion()
	w.mustRequest("t-plan", 1)
	return switchOf(w)
}

// switchFile is the rule file at the head of switch card k's pull request.
func switchFile(w *world, k kernel.Task) string {
	w.t.Helper()
	pr := w.f.Issue("linkshort/linkshort", k.PRNumber)
	head, _ := w.f.File(pr.Pull.HeadRepo, pr.Pull.Head, ruleFilePath)
	return head
}

// The switch writes the rule file as main holds it when the fork has
// synced: a change that reached main meanwhile stays.
func TestTheSwitchWritesMainAsItIsAtTheWrite(t *testing.T) {
	w := newWorld(t)
	withArchitect(w, ruleFilePath)
	w.f.Before("GET /api/v1/repos/{owner}/{repo}/sync_fork", func(n int) {
		if n == 1 {
			w.f.Commit("linkshort/linkshort", "main", "another plan's switch", map[string]string{ruleFilePath: "{\n  \"engine\": \"internal/factoryd\",\n  \"off\": {\"structure/pg-name\": [\"t-other\"]}\n}\n"})
		}
	})
	sw := startRules(w, engineRule)
	want := "{\n  \"engine\": \"internal/factoryd\",\n  \"off\": {\n    \"structure/engine-importers\": [\n      \"t-plan\"\n    ],\n    \"structure/pg-name\": [\n      \"t-other\"\n    ]\n  }\n}\n"
	if got := switchFile(w, sw); got != want {
		t.Fatalf("the switch's rule file\n%s\nwant\n%s", got, want)
	}
}

// A switch that ends without its merge is written again from main as it
// is then, and the plan's cards wait on the new one: twice. The third end
// files one card for a human that names the plan and the reason, and the
// cards wait on it.
func TestAFailedSwitchIsWrittenAgainAndThenAsksAHuman(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	withArchitect(w, ruleFilePath)
	sw := startRules(w, engineRule)
	cards, err := w.pg.PlanCards(ctx, "t-plan")
	if err != nil {
		t.Fatal(err)
	}
	waitsOn := func(id string) {
		t.Helper()
		for _, c := range cards {
			deps, err := w.pg.Dependencies(ctx, c.ID)
			if err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, d := range deps {
				ids = append(ids, d.TaskID)
			}
			if !slices.Contains(ids, id) || slices.Contains(ids, sw.ID) && sw.ID != id {
				t.Errorf("card %s waits on %q, want %s", c.PlanKey, ids, id)
			}
		}
	}
	for try := 2; try <= 3; try++ {
		w.f.Commit("linkshort/linkshort", "main", fmt.Sprintf("main moves %d", try), map[string]string{fmt.Sprintf("moved%d.txt", try): "x\n"})
		if err := w.activity(stepnames.ActivityFinish, nil, sw.ID, "failed", "factory pull request: the pull request no longer merges into main"); err != nil {
			t.Fatal(err)
		}
		next := w.task(plans.RetryID(sw.ID))
		if next.Source != kernel.SourceRulesSwitch || next.PRNumber == 0 || next.PRNumber == sw.PRNumber {
			t.Fatalf("try %d: %+v, want a new switch with its own pull request", try, next)
		}
		pr := w.f.Issue("linkshort/linkshort", next.PRNumber)
		if base := w.f.Parents(pr.Pull.HeadRepo, w.f.Branch(pr.Pull.HeadRepo, pr.Pull.Head)); !slices.Contains(base, w.f.Branch("linkshort/linkshort", "main")) {
			t.Errorf("try %d: the switch is cut from %q, not from main's head", try, base)
		}
		sw = next
		waitsOn(sw.ID)
	}
	if err := w.activity(stepnames.ActivityFinish, nil, sw.ID, "failed", "factory pull request: the pull request no longer merges into main"); err != nil {
		t.Fatal(err)
	}
	human := w.task(plans.RetryID(sw.ID))
	if human.Kind != "human" || human.Source != kernel.SourceRulesStuck || human.Parent != "t-plan" {
		t.Fatalf("the third end filed %+v, want the human card of the plan", human)
	}
	for _, want := range []string{"Link shortener", engineRule, "the pull request no longer merges into main"} {
		if !strings.Contains(human.Objective, want) {
			t.Errorf("the human card lacks %q:\n%s", want, human.Objective)
		}
	}
	sw = human
	waitsOn(human.ID)
	var stuck int
	if err := w.pg.DB().QueryRowContext(ctx, `SELECT count(*) FROM tasks WHERE source = $1`, kernel.SourceRulesStuck).Scan(&stuck); err != nil || stuck != 1 {
		t.Errorf("%d human cards (%v), want 1", stuck, err)
	}
}

// An audit card stays on the direct track, and so does the successor that
// carries its work on: each refuses the switch to the plan track by name.
func TestTheAuditCardStaysOnTheDirectTrack(t *testing.T) {
	w := newWorld(t)
	withArchitect(w, ruleFilePath)
	w.create(kernel.Task{ID: "t-root", Kind: "agent", Status: "done", Track: policy.TrackPlan, Repository: repo, Objective: "Link shortener\n\nBuild it."})
	w.create(kernel.Task{ID: "t-audit", Kind: "agent", Status: "running", Track: policy.TrackDirect, Repository: repo, Source: kernel.SourceArchitect, Parent: "t-root",
		IssueNumber: 31, Objective: "Architecture audit: Link shortener\n\nSwitch the rules on again."})
	w.create(kernel.Task{ID: activityio.SuccessorID("t-audit"), Kind: "agent", Status: "running", Track: policy.TrackDirect, Repository: repo, Source: kernel.SourceSuccessor,
		Parent: "t-root", IssueNumber: 32, Objective: "Architecture audit: Link shortener\n\nSwitch the rules on again."})
	for id, n := range map[string]int{"t-audit": 31, activityio.SuccessorID("t-audit"): 32} {
		var res plans.PlanSwitchResult
		if err := w.activity(stepnames.ActivityBecomePlan, &res, id, plans.PlanSwitch{Reason: "too big"}); err != nil {
			t.Fatal(err)
		}
		want := fmt.Sprintf("Card #%d switches the structure rules of the plan \"Link shortener\" on again as the architect's audit says, so its work stays on the direct track: finish it, or close it.", n)
		if res.Switched || res.Refused != want {
			t.Errorf("%s: %+v, want the refusal\n%s", id, res, want)
		}
	}
}
