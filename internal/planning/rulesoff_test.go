package planning_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

const (
	engineRule   = "structure/engine-importers"
	rulesReason  = "The links move out of the engine into a part of their own."
	ruleFilePath = "architecture/layers.json"
)

// withArchitect runs the world with the link shortener's architect block,
// which names file as its rule file ("" for none).
func withArchitect(w *world, file string) {
	w.t.Helper()
	w.edit(func(v *policy.Version) {
		p := v.Projects["linkshort"]
		p.Architect = &policy.Architect{Rules: []string{"structure/*"}, File: file}
		v.Projects["linkshort"] = p
	})
}

// The spec's filing refuses each fault of rules_off by name with the
// action that fits, and stores a sound list.
func TestTheSpecFilingRefusesEachFaultOfRulesOff(t *testing.T) {
	spec := func(off []string, reason string) answers.SpecAnswer {
		return answers.SpecAnswer{Spec: answers.SpecBody{Outcome: "A link shortener: links with slugs that redirect and count clicks.",
			RulesOff: off, RulesOffReason: reason}, Summary: "The foundation first, then links and redirects."}
	}
	const (
		missing   = "file_spec: spec.rules_off is missing: give the structure rules this plan breaks on purpose, or all, or an empty list for a plan that changes no architecture"
		noReason  = "file_spec: spec.rules_off_reason is missing: say in one sentence why the plan must break the rules"
		allBeside = "file_spec: spec.rules_off holds all beside other rules: give all alone, or the rules alone"
		noBlock   = "file_spec: spec.rules_off: this project's file has no architect block, so no plan switches structure rules off: give an empty list and plan the work within the rules"
		noFile    = "file_spec: spec.rules_off: this project's architect block names no rule file, so no plan switches structure rules off: give an empty list and plan the work within the rules"
	)
	for name, c := range map[string]struct {
		architect string // the rule file; "-" for no architect block
		part      answers.SpecAnswer
		want      []string
	}{
		"no list":       {ruleFilePath, spec(nil, ""), []string{missing}},
		"an empty list": {"-", spec([]string{}, ""), nil},
		"a rule":        {ruleFilePath, spec([]string{engineRule}, rulesReason), nil},
		"all":           {ruleFilePath, spec([]string{"all"}, rulesReason), nil},
		"a name without its prefix": {ruleFilePath, spec([]string{"engine-importers"}, rulesReason),
			[]string{`file_spec: spec.rules_off: "engine-importers" is no rule name: name a rule as structure/ and lower-case letters, digits and hyphens, as the check prints it, or give all`}},
		"a capital letter": {ruleFilePath, spec([]string{"structure/Engine"}, rulesReason),
			[]string{`file_spec: spec.rules_off: "structure/Engine" is no rule name: name a rule as structure/ and lower-case letters, digits and hyphens, as the check prints it, or give all`}},
		"all beside a rule":  {ruleFilePath, spec([]string{"all", engineRule}, rulesReason), []string{allBeside}},
		"no reason":          {ruleFilePath, spec([]string{engineRule}, " "), []string{noReason}},
		"no architect block": {"-", spec([]string{engineRule}, rulesReason), []string{noBlock}},
		"no rule file":       {"", spec([]string{engineRule}, rulesReason), []string{noFile}},
	} {
		t.Run(name, func(t *testing.T) {
			w := roundsStart(t, func(w *world) {
				if c.architect != "-" {
					withArchitect(w, c.architect)
				}
			})
			res, err := w.roundsFile(roundsStepSpec, c.part)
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
	p.Spec.RulesOff, p.Spec.RulesOffReason = rules, reason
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
			if err := w.pg.AnswerPlanQuestion(ctx, "t-plan", 1, idx, plans.DecisionConfirm, "", "alice"); err != nil {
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
	if got := factoryd.ConfirmationQuestion(1, all); !strings.Contains(got, "\nThis plan switches off structure rules: all. "+rulesReason+"\n") {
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
		"none":     {[]string{}, []string{"file_spec: spec.rules_off lacks structure/engine-importers, which the architect switched off for this plan: add it"}},
		"another":  {[]string{"structure/client-imports"}, []string{"file_spec: spec.rules_off lacks structure/engine-importers, which the architect switched off for this plan: add it"}},
		"the rule": {[]string{engineRule}, nil},
		"all":      {[]string{"all"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			w := roundsStart(t, func(w *world) {
				withArchitect(w, ruleFilePath)
				w.exec(`UPDATE tasks SET source = 'architect', objective = $1 WHERE id = 't-plan'`,
					"Architecture: The links leave the engine\n\nMove the links out of the engine.\n\nStructure rule this plan switches off: "+engineRule+".\n\nDecision record.")
			})
			res, err := w.roundsFile(roundsStepSpec, answers.SpecAnswer{Spec: answers.SpecBody{Outcome: "The links leave the engine.", RulesOff: c.off, RulesOffReason: rulesReason},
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
