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

func TestTheFactsLineOfAReportNamesNoSession(t *testing.T) {
	f := factoryd.SessionFacts{BudgetEUR: 2, SpentEUR: 2.5, ReserveEUR: 0.4, TimeLeft: 90 * time.Second}
	// 2.00 - 2.50 is overspent: nothing is left, and none of it is held for the gates
	want := "factoryd's facts for this session: 0.00 of the 2.00 EUR budget left for its calls (the model review and the audit hold 0.00 EUR of it); 1 minutes of agent time left."
	if got := f.Line(); got != want {
		t.Fatalf("Line = %q, want %q", got, want)
	}
	// 2.00 - 1.80 = 0.20 is left, less than the 0.40 reserve: all 0.20 is held, 0.00 for the calls
	f.SpentEUR = 1.8
	want = "factoryd's facts for this session: 0.00 of the 2.00 EUR budget left for its calls (the model review and the audit hold 0.20 EUR of it); 1 minutes of agent time left."
	if got := f.Line(); got != want {
		t.Fatalf("Line = %q, want %q", got, want)
	}
}

func TestTheFactsLineOfNoBudgetShowsZero(t *testing.T) {
	// no budget, nothing spent: 0.00 of 0.00 left; 5m is 5 minutes
	f := factoryd.SessionFacts{TimeLeft: 5 * time.Minute}
	want := "factoryd's facts for this session: 0.00 of the 0.00 EUR budget left for its calls (the model review and the audit hold 0.00 EUR of it); 5 minutes of agent time left."
	if got := f.Line(); got != want {
		t.Fatalf("Line = %q, want %q", got, want)
	}
}

func TestTheFactsLineOfACarryCardNamesThePullRequestBranch(t *testing.T) {
	f := factoryd.SessionFacts{BudgetEUR: 2, TimeLeft: 5 * time.Minute, Carries: 41}
	want := "factoryd's facts for this session: 2.00 of the 2.00 EUR budget left for its calls (the model review and the audit hold 0.00 EUR of it); 5 minutes of agent time left. This card carries pull request #41: its head is in your clone as branch pull/41. The sandbox has no git credential to fetch it, so work from that branch."
	if got := f.Line(); got != want {
		t.Fatalf("Line = %q, want %q", got, want)
	}
}
