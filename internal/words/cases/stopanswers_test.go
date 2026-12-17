package cases_test

import (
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
