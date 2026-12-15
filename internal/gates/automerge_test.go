package gates_test

import (
	"cmp"
	"slices"
	"strings"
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

func g2HighClass(g *factoryd.GateResults, _ *factoryd.Review) {
	g.Policy.Class, g.Policy.Outcome = policy.ClassHigh, policy.OutcomeRequiresApproval
}

func TestAutoMergeAtFullAuto(t *testing.T) {
	clear := &factoryd.AuditResult{Verdict: factoryd.AuditClear}
	findings := &factoryd.AuditResult{Verdict: factoryd.AuditFindings}
	highAudit := "risk class high: the audit must pass for a merge without a human"
	pin, head := "82ab246"+strings.Repeat("0", 33), "fee3ff16"+strings.Repeat("1", 32)
	const infra = "sf/ai-software-factory-infra"
	for _, tc := range []struct {
		name, source string
		mutate       func(*factoryd.GateResults, *factoryd.Review)
		unmet        []string
	}{
		{"a clean card", "api", func(*factoryd.GateResults, *factoryd.Review) {}, nil},
		{"a roll", kernel.SourceRoll, func(g *factoryd.GateResults, rv *factoryd.Review) { g2HighClass(g, rv); *rv = factoryd.Review{} }, nil},
		{"a roll outside k8s/", kernel.SourceRoll, func(g *factoryd.GateResults, rv *factoryd.Review) {
			g.Policy.OutsideK8s, *rv = []string{"internal/x.go"}, factoryd.Review{}
		}, []string{"the roll changes paths outside k8s/: internal/x.go"}},
		{"a revert", kernel.SourceRevert, func(g *factoryd.GateResults, rv *factoryd.Review) { g2HighClass(g, rv); *rv = factoryd.Review{} }, nil},
		{"a red revert under the human rule", kernel.SourceRevert, func(g *factoryd.GateResults, rv *factoryd.Review) {
			g.ChecksPassed, g.Policy.MergeRule, *rv = false, policy.MergeHuman, factoryd.Review{}
		}, []string{"the project's merge rule is human", "the checks did not run green"}},
		{"class high, the audit clear", "api", func(g *factoryd.GateResults, rv *factoryd.Review) { g2HighClass(g, rv); g.Audit = clear }, nil},
		{"class high, no audit", "api", g2HighClass, []string{highAudit}},
		{"class high, audit findings", "api", func(g *factoryd.GateResults, rv *factoryd.Review) { g2HighClass(g, rv); g.Audit = findings }, []string{highAudit}},
		{"class high below full auto", "api", func(g *factoryd.GateResults, rv *factoryd.Review) {
			g2HighClass(g, rv)
			g.Audit, g.Policy.MergeRule = clear, policy.MergeHuman
		}, []string{"the project's merge rule is human", highAudit}},
		{"class forbidden", "api", func(g *factoryd.GateResults, _ *factoryd.Review) {
			g.Policy.Class, g.Policy.Outcome, g.Audit = "forbidden", policy.OutcomeForbidden, clear
		}, []string{"risk class forbidden is forbidden to agents"}},
		{"class migration", "api", func(g *factoryd.GateResults, _ *factoryd.Review) {
			g.Policy.Class, g.Policy.Outcome, g.Audit = "migration", policy.OutcomeRequiresApproval, clear
		}, []string{"risk class migration needs a human's approval"}},
		{"a large change", "api", func(g *factoryd.GateResults, _ *factoryd.Review) {
			g.Policy.Class, g.Policy.Lines, g.Policy.LargeLines = policy.ClassLarge, 101, 100
		}, []string{"large change: 101 lines over 100; approve it, or deny it (requesting changes sends it back to the agent)"}},
		{"reproduction fails at the head", "api", func(g *factoryd.GateResults, _ *factoryd.Review) {
			g.Reproduction = factoryd.ReproResult{Ran: true, Exit: 1, BaseExit: 1}
		}, []string{"the reproduction exited 1 at the head"}},
		{"unreproduced at the base", "api", func(g *factoryd.GateResults, _ *factoryd.Review) {
			g.Reproduction = factoryd.ReproResult{Ran: true, Exit: 0, BaseExit: 0}
		}, []string{"not reproduced at base: the reproduction exited 0 before the fix, and the agent recorded no fault it fixed"}},
		{"the review has concerns", "api", func(_ *factoryd.GateResults, rv *factoryd.Review) { rv.Verdict = "concerns" },
			[]string{"the model review's verdict is concerns"}},
		{"the review finds no strict improvement", "api", func(_ *factoryd.GateResults, rv *factoryd.Review) { rv.StrictImprovement = nil },
			[]string{"the model review did not find the change a strict improvement with no drawback"}},
		{"a plan criterion stands open", kernel.SourcePlan, func(g *factoryd.GateResults, _ *factoryd.Review) {
			g.Criteria = &factoryd.CriteriaStand{IDs: []string{"size_bound", "pages_ok"}, Open: []string{"pages_ok"}}
		}, []string{"the plan's criterion pages_ok does not stand met or waived"}},
		{"the plan's criteria stand", kernel.SourcePlan, func(g *factoryd.GateResults, _ *factoryd.Review) {
			g.Reproduction, g.Criteria = factoryd.ReproResult{}, &factoryd.CriteriaStand{IDs: []string{"size_bound"}}
		}, nil},
		{"a companion at its pin", "api", func(g *factoryd.GateResults, _ *factoryd.Review) {
			g.Companions = []factoryd.CompanionGate{{Repository: infra, Pin: pin, Head: head, Met: true}}
		}, nil},
		{"a companion behind its pin", "api", func(g *factoryd.GateResults, _ *factoryd.Review) {
			g.Companions = []factoryd.CompanionGate{{Repository: infra, Pin: pin, Head: head}}
		}, []string{"the companion " + infra + " is still behind 82ab246, at fee3ff1"}},
		{"a roll behind its companion's pin", kernel.SourceRoll, func(g *factoryd.GateResults, rv *factoryd.Review) {
			g.Companions, *rv = []factoryd.CompanionGate{{Repository: infra, Pin: pin, Head: head}}, factoryd.Review{}
		}, []string{"the companion " + infra + " is still behind 82ab246, at fee3ff1"}},
		{"an unread companion", "api", func(g *factoryd.GateResults, _ *factoryd.Review) {
			g.Companions = []factoryd.CompanionGate{{Repository: infra, Pin: pin, Unread: "the companion " + infra + " cannot be read"}}
		}, []string{"the companion " + infra + " cannot be read"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, rv := g2AutoGates()
			tc.mutate(&g, &rv)
			ok, _, unmet := factoryd.AutoMerge(g, rv, cmp.Or(tc.source, "api"))
			if ok != (tc.unmet == nil) || !slices.Equal(unmet, tc.unmet) {
				t.Errorf("ok %v, unmet %q, want %q", ok, unmet, tc.unmet)
			}
		})
	}
}
