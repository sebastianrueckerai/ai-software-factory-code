package gates_test

import (
	"cmp"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// g2AutoGates is a clean api card's gate results: class normal on auto, checks green, a
// reproduction that failed at the base and passes at the head, and an approving review.
func g2AutoGates() (factoryd.GateResults, factoryd.Review) {
	yes := true
	return factoryd.GateResults{
		Policy:       factoryd.PolicyGate{Class: policy.ClassNormal, Outcome: policy.OutcomeAuto, MergeRule: policy.MergeAuto},
		Reproduction: factoryd.ReproResult{Ran: true, Exit: 0, BaseExit: 1},
		ChecksPassed: true,
	}, factoryd.Review{Verdict: "approve", Summary: "ok", StrictImprovement: &yes}
}

func g2HighClass(g *factoryd.GateResults) {
	g.Policy.Class, g.Policy.Outcome = policy.ClassHigh, policy.OutcomeRequiresApproval
}

func TestAutoMergeAtFullAuto(t *testing.T) {
	clear := &factoryd.AuditResult{Verdict: factoryd.AuditClear}
	findings := &factoryd.AuditResult{Verdict: factoryd.AuditFindings}
	highAudit := "risk class high: the audit must pass for a merge without a human"
	mechanical := func(g *factoryd.GateResults) { g2HighClass(g); g.Policy.OutsideK8s = []string{"a.go"} }
	mechanicalRed := func(g *factoryd.GateResults) {
		mechanical(g)
		g.ChecksPassed, g.Policy.MergeRule = false, policy.MergeHuman
	}
	ruleAndChecks := []string{"the project's merge rule is human", "the checks did not run green"}
	for _, tc := range []struct {
		name, source string
		mutate       func(*factoryd.GateResults)
		noReview     bool // AutoMerge reads an empty review
		unmet        []string
	}{
		{"a roll", kernel.SourceRoll, func(g *factoryd.GateResults) { g2HighClass(g); g.Policy.Changed = 2 }, true, nil},
		{"a roll outside k8s/", kernel.SourceRoll, func(g *factoryd.GateResults) { g.Policy.OutsideK8s = []string{"internal/x.go"} }, true,
			[]string{"the roll changes paths outside k8s/: internal/x.go"}},
		{"a revert", kernel.SourceRevert, mechanical, true, nil},
		{"a template update", kernel.SourceTemplateUpdate, mechanical, true, nil},
		{"a schema copy", kernel.SourceSchemaCopy, mechanical, true, nil},
		{"a red revert under the human rule", kernel.SourceRevert, mechanicalRed, true, ruleAndChecks},
		{"a red template update under the human rule", kernel.SourceTemplateUpdate, mechanicalRed, true, ruleAndChecks},
		{"a red schema copy under the human rule", kernel.SourceSchemaCopy, mechanicalRed, true, ruleAndChecks},
		{"class high, the audit clear", "api", func(g *factoryd.GateResults) { g2HighClass(g); g.Audit = clear }, false, nil},
		{"class high, no audit", "api", g2HighClass, false, []string{highAudit}},
		{"class high, audit findings", "api", func(g *factoryd.GateResults) { g2HighClass(g); g.Audit = findings }, false, []string{highAudit}},
		{"class high below full auto", "api", func(g *factoryd.GateResults) { g2HighClass(g); g.Audit, g.Policy.MergeRule = clear, policy.MergeHuman }, false,
			[]string{"the project's merge rule is human", highAudit}},
		{"class forbidden", "api", func(g *factoryd.GateResults) {
			g.Policy.Class, g.Policy.Outcome = "forbidden", policy.OutcomeForbidden
			g.Audit = clear
		}, false,
			[]string{"risk class forbidden is forbidden to agents"}},
		{"class migration", "api", func(g *factoryd.GateResults) {
			g.Policy.Class, g.Policy.Outcome = "migration", policy.OutcomeRequiresApproval
			g.Audit = clear
		}, false,
			[]string{"risk class migration needs a human's approval"}},
		{"class runner", "api", func(g *factoryd.GateResults) {
			g.Policy.Class, g.Policy.Outcome = "runner", policy.OutcomeRequiresApproval
			g.Audit = clear
		}, false,
			[]string{"risk class runner needs a human's approval"}},
		{"reproduction fails at the head", "api", func(g *factoryd.GateResults) { g.Reproduction = factoryd.ReproResult{Ran: true, Exit: 1, BaseExit: 1} }, false,
			[]string{"the reproduction exited 1 at the head"}},
		{"a large change", "api", func(g *factoryd.GateResults) {
			g.Policy.Class, g.Policy.Lines, g.Policy.LargeLines = policy.ClassLarge, 101, 100
		}, false,
			[]string{"large change: 101 lines over 100; approve it, or deny it (requesting changes sends it back to the agent)"}},
		{"unreproduced at the base", "api", func(g *factoryd.GateResults) { g.Reproduction = factoryd.ReproResult{Ran: true, Exit: 0, BaseExit: 0} }, false,
			[]string{"not reproduced at base: the reproduction exited 0 before the fix, and the agent recorded no fault it fixed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, rv := g2AutoGates()
			if tc.noReview {
				rv = factoryd.Review{}
			}
			tc.mutate(&g)
			ok, _, unmet := factoryd.AutoMerge(g, rv, cmp.Or(tc.source, "api"))
			if ok != (tc.unmet == nil) || !slices.Equal(unmet, tc.unmet) {
				t.Errorf("ok %v, unmet %q, want %q", ok, unmet, tc.unmet)
			}
		})
	}
}

func TestAutoMergeReadsTheGatesStand(t *testing.T) {
	yes := true
	rv := factoryd.Review{Verdict: "approve", Summary: "does what the brief asks", StrictImprovement: &yes}
	g := factoryd.GateResults{Policy: factoryd.PolicyGate{Class: policy.ClassNormal, Outcome: policy.OutcomeAuto, MergeRule: policy.MergeAuto, PolicyVersion: 7}, ChecksPassed: true}
	g.Criteria = &factoryd.CriteriaStand{IDs: []string{"size_bound", "pages_ok"}}
	if ok, met, _ := factoryd.AutoMerge(g, rv, kernel.SourcePlan); !ok || !slices.Contains(met, "the plan's criteria all stand met or waived: size_bound, pages_ok") {
		t.Fatalf("ok %v, met %q: want the stand met", ok, met)
	}
	const one = "the plan's criterion pages_ok does not stand met or waived"
	for name, rp := range map[string]factoryd.ReproResult{
		"no reproduction":  {},
		"not reproduced":   {Ran: true, Command: "make repro"},
		"a fault recorded": {NotReproduced: "the cache key ignored the locale"},
		"reproduced":       {Ran: true, Command: "make repro", BaseExit: 2},
	} {
		g.Criteria.Open, g.Reproduction = []string{"pages_ok"}, rp
		if ok, _, unmet := factoryd.AutoMerge(g, rv, kernel.SourcePlan); ok || !slices.Contains(unmet, one) {
			t.Fatalf("%s: ok %v, unmet %q: want %q", name, ok, unmet, one)
		}
	}
	g.Criteria.Open, g.Reproduction = []string{"size_bound", "pages_ok"}, factoryd.ReproResult{}
	if _, _, unmet := factoryd.AutoMerge(g, rv, kernel.SourcePlan); !slices.Contains(unmet, "the plan's criteria size_bound and pages_ok do not stand met or waived") {
		t.Fatalf("unmet %q, want both open criteria named", unmet)
	}
}
