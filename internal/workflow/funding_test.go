package workflow_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// A session whose opening the card's budget cannot pay is not started: the
// floor refuses it before any session, the ask names the refusal, and the
// answer to the raise funds the next one.
func TestAnUnfundedSessionIsNotStartedAndARaiseFundsIt(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.funding = []activityio.Funding{
			{Why: factoryd.BudgetRefused + " the card's 5 EUR cannot fund a call of factory/small"},
			{},
		}
		h.sessionResults = []activityio.SessionResult{pushed("s1", "c1")}
	})
	h.signalAfter(time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	h.answerCaseAfter(30*time.Minute, 701)
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.asks) != 1 || !strings.Contains(h.asks[0], factoryd.BudgetRefused) {
		t.Fatalf("asks = %v, want the budget refusal asked once", h.asks)
	}
	if len(h.sessions) != 1 {
		t.Fatalf("sessions = %d, want none before the raise and one after it", len(h.sessions))
	}
	if h.fundingCalls != 2 {
		t.Fatalf("funding reads = %d, want the refusal and the funded read", h.fundingCalls)
	}
}
