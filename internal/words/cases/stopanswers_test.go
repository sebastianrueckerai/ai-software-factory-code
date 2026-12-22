package cases_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// A budget floor whose review findings stand offers the overrule, a
// reverify, which a merge conflict refuses by naming what the conflict
// needs: that refusal lists the stop's answers again, and the list leaves
// the refused overrule out.
func TestAConflictAtTheBudgetFloorListsTheStopsAnswers(t *testing.T) {
	f := cases.CaseFacts{Kind: casekinds.CaseBudgetFloor, Attempts: 3, SessionCap: 3, AgentTimeCapS: 3600, SessionLeastS: 600,
		LeftEUR: 1, FloorEUR: 2, ReserveEUR: 0.5, MonthLeftEUR: 100, BudgetEUR: 20, CeilingEUR: 40, Autonomy: "auto", Model: "big",
		ReviewFindings: []string{"f1"}, Findings: []string{"f1"}, Checks: "green", PROpen: true, PR: 7, Head: "abcdef1234567", MergeConflict: "conflict in a.go"}
	const session = "the card needs a session that merges main into the branch"
	for _, c := range []struct {
		rung int
		want string
	}{
		{0, session + " (the card's answers at this stop: `extend`, `successor`, `close` and `note`)"},
		{1, session + " (the card's answers at this stop that the check-in may take: `extend` and `successor`)"},
	} {
		if got := cases.ConflictFit(f.ForRung(c.rung)); got != c.want {
			t.Errorf("rung %d: ConflictFit = %q, want %q", c.rung, got, c.want)
		}
	}
}

// A report card whose money no longer funds a session's opening, a prover
// that asks on its own case or on its escalation, takes no resume and no
// continue at any rung, so its budget bounds its runs; a close still ends
// it.
func TestAReportCardAtItsBudgetRunsNoMore(t *testing.T) {
	const money = "0.20 EUR is left for a session and an opening needs 0.60 EUR"
	resume, _ := cases.ActionByName(cases.ActResume)
	cont, _ := cases.ActionByName(cases.ActContinue)
	closing, _ := cases.ActionByName(cases.ActClose)
	for _, kind := range []casekinds.CaseKind{casekinds.CaseOther, casekinds.CaseAgentEscalate} {
		f := cases.CaseFacts{Kind: kind, Report: true, SessionCap: 3, AgentTimeCapS: 11400, SessionLeastS: 600,
			BudgetEUR: 5, SpentEUR: 4.8, LeftEUR: 0.2, FloorEUR: 0.6, MonthLeftEUR: 100, Model: "big"}
		for rung := 1; rung <= 3; rung++ {
			if got := resume.Refusal(f, rung, cases.Resolution{Action: cases.ActResume}); !strings.HasPrefix(got, money) {
				t.Errorf("%s, rung %d: resume refusal = %q, want it to open with %q", kind, rung, got, money)
			}
			if got := cont.Refusal(f, rung, cases.Resolution{Action: cases.ActContinue, Note: "file each test once it passes"}); !strings.HasPrefix(got, money) {
				t.Errorf("%s, rung %d: continue refusal = %q, want it to open with %q", kind, rung, got, money)
			}
			if got := closing.Refusal(f, rung, cases.Resolution{Action: cases.ActClose}); rung >= 2 && got != "" {
				t.Errorf("%s, rung %d: close refusal = %q, want none", kind, rung, got)
			}
		}
	}
}
