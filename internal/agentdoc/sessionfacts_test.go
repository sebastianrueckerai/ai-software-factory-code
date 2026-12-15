package agentdoc_test

import (
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"testing"
	"time"
)

func TestTheFactsLineStatesBudgetTimeAndSession(t *testing.T) {
	// 5.00 budget, 1.80 spent, 0.40 reserve: 2.80 left for the calls; 71m30s is 71 whole minutes
	f := factoryd.SessionFacts{BudgetEUR: 5, SpentEUR: 1.8, TimeLeft: 71*time.Minute + 30*time.Second, ReserveEUR: 0.4, Attempt: 2, Sessions: 3, LineBound: 600}
	want := "factoryd's facts for this session: 2.80 of the 5.00 EUR budget left for its calls (the model review and the audit hold 0.40 EUR of it); 71 minutes of agent time left; session 2 of the 3 the policy allows before a human is asked. This card plans at most 600 changed lines, the direct track's line bound."
	if got := f.Line(); got != want {
		t.Fatalf("Line = %q, want %q", got, want)
	}
	f.Attempt = 3
	last := "factoryd's facts for this session: 2.80 of the 5.00 EUR budget left for its calls (the model review and the audit hold 0.40 EUR of it); 71 minutes of agent time left; session 3 of the 3 the policy allows before a human is asked. This card plans at most 600 changed lines, the direct track's line bound. It is the last one: push your work before it ends."
	if got := f.Line(); got != last {
		t.Fatalf("last session: %q, want %q", got, last)
	}
}

func TestTheFactsLineOfACarryCardNamesThePullRequestBranch(t *testing.T) {
	f := factoryd.SessionFacts{BudgetEUR: 2, TimeLeft: 5 * time.Minute, Carries: 41}
	want := "factoryd's facts for this session: 2.00 of the 2.00 EUR budget left for its calls (the model review and the audit hold 0.00 EUR of it); 5 minutes of agent time left. This card carries pull request #41: its head is in your clone as branch pull/41. The sandbox has no git credential to fetch it, so work from that branch."
	if got := f.Line(); got != want {
		t.Fatalf("Line = %q, want %q", got, want)
	}
}
