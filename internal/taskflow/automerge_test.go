package taskflow_test

import (
	"cmp"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/taskflow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// g2AutoGates is a clean api card's gate results: class normal on auto, checks green, a
// reproduction that failed at the base and passes at the head, and an approving review.
func g2AutoGates() (gateresults.GateResults, gateresults.Review) {
	yes := true
	return gateresults.GateResults{
		Policy:       gateresults.PolicyGate{Class: policy.ClassNormal, Outcome: policy.OutcomeAuto, MergeRule: policy.MergeAuto},
		Reproduction: gateresults.ReproResult{Ran: true, Exit: 0, BaseExit: 1},
		ChecksPassed: true,
	}, gateresults.Review{Verdict: "approve", Summary: "ok", StrictImprovement: &yes}
}

func g2HighClass(g *gateresults.GateResults, _ *gateresults.Review) {
	g.Policy.Class, g.Policy.Outcome = policy.ClassHigh, policy.OutcomeRequiresApproval
}

func TestAutoMergeAtFullAuto(t *testing.T) {
	clear := &gateresults.AuditResult{Verdict: gateresults.AuditClear}
	findings := &gateresults.AuditResult{Verdict: gateresults.AuditFindings}
	highAudit := "risk class high: the audit must pass for a merge without a human"
	pin, head := "82ab246"+strings.Repeat("0", 33), "fee3ff16"+strings.Repeat("1", 32)
	const infra = "sf/ai-software-factory-infra"
	for _, tc := range []struct {
		name, source string
		mutate       func(*gateresults.GateResults, *gateresults.Review)
		unmet        []string
	}{
		{"a clean card", "api", func(*gateresults.GateResults, *gateresults.Review) {}, nil},
		{"an update's own move, with no review and no proof", kernel.SourceBump, func(g *gateresults.GateResults, rv *gateresults.Review) {
			g.Policy.OwnMove, g.Reproduction, *rv = true, gateresults.ReproResult{}, gateresults.Review{}
		}, nil},
		{"such a move on red checks", kernel.SourceBump, func(g *gateresults.GateResults, rv *gateresults.Review) {
			g.Policy.OwnMove, g.ChecksPassed, *rv = true, false, gateresults.Review{}
		}, []string{"the checks did not run green"}},
		{"such a move of class high", kernel.SourceBump, func(g *gateresults.GateResults, rv *gateresults.Review) {
			g2HighClass(g, rv)
			g.Policy.OwnMove = true
		}, []string{highAudit}},
		{"such a move of a class that keeps a human", kernel.SourceBump, func(g *gateresults.GateResults, _ *gateresults.Review) {
			g.Policy.OwnMove, g.Policy.Class, g.Policy.Outcome = true, "migration", policy.OutcomeRequiresApproval
		}, []string{"risk class migration needs a human's approval"}},
		{"such a move under the human rule", kernel.SourceBump, func(g *gateresults.GateResults, _ *gateresults.Review) {
			g.Policy.OwnMove, g.Policy.MergeRule = true, policy.MergeHuman
		}, []string{"the project's merge rule is human"}},
		{"an update card that a session changed", kernel.SourceBump, func(g *gateresults.GateResults, _ *gateresults.Review) {
			g.Reproduction = gateresults.ReproResult{}
		}, []string{"no reproduction command and no fault the agent recorded"}},
		{"a roll", kernel.SourceRoll, func(g *gateresults.GateResults, rv *gateresults.Review) {
			g2HighClass(g, rv)
			*rv = gateresults.Review{}
		}, nil},
		{"a roll outside k8s/", kernel.SourceRoll, func(g *gateresults.GateResults, rv *gateresults.Review) {
			g.Policy.OutsideK8s, *rv = []string{"internal/x.go"}, gateresults.Review{}
		}, []string{"the roll changes paths outside k8s/: internal/x.go"}},
		{"a revert", kernel.SourceRevert, func(g *gateresults.GateResults, rv *gateresults.Review) {
			g2HighClass(g, rv)
			*rv = gateresults.Review{}
		}, nil},
		{"a red revert under the human rule", kernel.SourceRevert, func(g *gateresults.GateResults, rv *gateresults.Review) {
			g.ChecksPassed, g.Policy.MergeRule, *rv = false, policy.MergeHuman, gateresults.Review{}
		}, []string{"the project's merge rule is human", "the checks did not run green"}},
		{"class high, the audit clear", "api", func(g *gateresults.GateResults, rv *gateresults.Review) { g2HighClass(g, rv); g.Audit = clear }, nil},
		{"class high, no audit", "api", g2HighClass, []string{highAudit}},
		{"class high, audit findings", "api", func(g *gateresults.GateResults, rv *gateresults.Review) { g2HighClass(g, rv); g.Audit = findings }, []string{highAudit}},
		{"class high below full auto", "api", func(g *gateresults.GateResults, rv *gateresults.Review) {
			g2HighClass(g, rv)
			g.Audit, g.Policy.MergeRule = clear, policy.MergeHuman
		}, []string{"the project's merge rule is human", highAudit}},
		{"class forbidden", "api", func(g *gateresults.GateResults, _ *gateresults.Review) {
			g.Policy.Class, g.Policy.Outcome, g.Audit = "forbidden", policy.OutcomeForbidden, clear
		}, []string{"risk class forbidden is forbidden to agents"}},
		{"class migration", "api", func(g *gateresults.GateResults, _ *gateresults.Review) {
			g.Policy.Class, g.Policy.Outcome, g.Audit = "migration", policy.OutcomeRequiresApproval, clear
		}, []string{"risk class migration needs a human's approval"}},
		{"a template update that removes", kernel.SourceTemplateUpdate, func(g *gateresults.GateResults, _ *gateresults.Review) {
			g.Policy.Kept = []string{"migration x is a removal"}
		}, []string{"migration x is a removal"}},
		{"a template update that adds", kernel.SourceTemplateUpdate, func(*gateresults.GateResults, *gateresults.Review) {}, nil},
		{"a migration that removes, in a change of class high", "api", func(g *gateresults.GateResults, rv *gateresults.Review) {
			g2HighClass(g, rv)
			g.Policy.Kept, g.Audit = []string{"migration x drops a table"}, clear
		}, []string{"migration x drops a table"}},
		{"a stage's card with a file that steers sessions", kernel.SourcePlan, func(g *gateresults.GateResults, _ *gateresults.Review) {
			g.Policy.Into, g.Policy.Outcome, g.Policy.Kept = "stage-p-r1", policy.OutcomeRequiresApproval, []string{"it changes AGENTS.md"}
		}, []string{"it changes AGENTS.md"}},
		{"a stage's card with a path of class high whose audit found something", kernel.SourcePlan, func(g *gateresults.GateResults, _ *gateresults.Review) {
			g.Policy.Into, g.Policy.Class, g.Policy.High, g.Audit = "stage-p-r1", "removal", true, findings
		}, []string{"it changes a path of risk class high, and the security audit did not pass"}},
		{"such a card whose audit passed", kernel.SourcePlan, func(g *gateresults.GateResults, _ *gateresults.Review) {
			g.Policy.Into, g.Policy.Class, g.Policy.High, g.Audit = "stage-p-r1", "removal", true, clear
		}, nil},
		{"such a card of a project with no audit, which the stage's merge asks about", kernel.SourcePlan, func(g *gateresults.GateResults, _ *gateresults.Review) {
			g.Policy.Into, g.Policy.High, g.Audit = "stage-p-r1", true, &gateresults.AuditResult{Skipped: gateresults.AuditNotSwitchedOn}
		}, nil},
		{"reproduction fails at the head", "api", func(g *gateresults.GateResults, _ *gateresults.Review) {
			g.Reproduction = gateresults.ReproResult{Ran: true, Exit: 1, BaseExit: 1}
		}, []string{"the reproduction exited 1 at the head"}},
		{"unreproduced at the base", "api", func(g *gateresults.GateResults, _ *gateresults.Review) {
			g.Reproduction = gateresults.ReproResult{Ran: true, Exit: 0, BaseExit: 0}
		}, []string{"not reproduced at base: the reproduction exited 0 before the fix, and the agent recorded no fault it fixed"}},
		{"the review has concerns", "api", func(_ *gateresults.GateResults, rv *gateresults.Review) { rv.Verdict = "concerns" },
			[]string{"the model review's verdict is concerns"}},
		{"the review finds no strict improvement", "api", func(_ *gateresults.GateResults, rv *gateresults.Review) { rv.StrictImprovement = nil },
			[]string{"the model review did not find the change a strict improvement with no drawback"}},
		{"a plan criterion stands open", kernel.SourcePlan, func(g *gateresults.GateResults, _ *gateresults.Review) {
			g.Criteria = &gateresults.CriteriaStand{IDs: []string{"size_bound", "pages_ok"}, Open: []string{"pages_ok"}}
		}, []string{"the plan's criterion pages_ok does not stand met or waived"}},
		{"the plan's criteria stand", kernel.SourcePlan, func(g *gateresults.GateResults, _ *gateresults.Review) {
			g.Reproduction, g.Criteria = gateresults.ReproResult{}, &gateresults.CriteriaStand{IDs: []string{"size_bound"}}
		}, nil},
		{"a companion at its pin", "api", func(g *gateresults.GateResults, _ *gateresults.Review) {
			g.Companions = []gateresults.CompanionGate{{Repository: infra, Pin: pin, Head: head, Met: true}}
		}, nil},
		{"a companion behind its pin", "api", func(g *gateresults.GateResults, _ *gateresults.Review) {
			g.Companions = []gateresults.CompanionGate{{Repository: infra, Pin: pin, Head: head}}
		}, []string{"the companion " + infra + " is still behind 82ab246, at fee3ff1"}},
		{"a roll behind its companion's pin", kernel.SourceRoll, func(g *gateresults.GateResults, rv *gateresults.Review) {
			g.Companions, *rv = []gateresults.CompanionGate{{Repository: infra, Pin: pin, Head: head}}, gateresults.Review{}
		}, []string{"the companion " + infra + " is still behind 82ab246, at fee3ff1"}},
		{"an unread companion", "api", func(g *gateresults.GateResults, _ *gateresults.Review) {
			g.Companions = []gateresults.CompanionGate{{Repository: infra, Pin: pin, Unread: "the companion " + infra + " cannot be read"}}
		}, []string{"the companion " + infra + " cannot be read"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, rv := g2AutoGates()
			tc.mutate(&g, &rv)
			ok, _, unmet := taskflow.AutoMerge(g, rv, cmp.Or(tc.source, "api"))
			if ok != (tc.unmet == nil) || !slices.Equal(unmet, tc.unmet) {
				t.Errorf("ok %v, unmet %q, want %q", ok, unmet, tc.unmet)
			}
		})
	}
}
