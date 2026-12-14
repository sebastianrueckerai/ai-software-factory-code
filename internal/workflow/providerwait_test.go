package workflow_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// A session the provider refused with a named reset holds a provider-limit
// wait to the reset instead of walking the ladder: the wait is recorded,
// the retry wake ends it, and the next session is the probe.
func TestAProviderRefusalWithAResetHoldsTheCardToIt(t *testing.T) {
	reset := time.Date(2026, 10, 14, 11, 0, 0, 0, time.UTC)
	h := newRig(t, func(h *rig) {
		h.sessionResults = []factoryd.SessionResult{
			{Outcome: factoryd.OutcomeProviderRefused, SessionID: "s1", Status: 429, Reason: "rate limited",
				Until: reset, Words: "try after the hour"},
			pushed("s2", "c1"),
		}
	})
	h.signalAfter(3*time.Hour, factoryd.SignalProviderRetry, factoryd.TaskSignal{})
	h.signalAfter(4*time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.providerHolds) != 1 || !h.providerHolds[0].Until.Equal(reset) {
		t.Fatalf("provider waits = %v, want one hold to the reset", h.providerHolds)
	}
	if len(h.asks) != 0 {
		t.Fatalf("asks = %v, want none: the hold waits, it does not ask", h.asks)
	}
	if len(h.sessions) != 2 || h.sessions[1].Attempt != 1 {
		t.Fatalf("sessions = %d, want the probe as attempt 1: the refusal is no attempt", len(h.sessions))
	}
}

// A refusal with no reset walks the ladder: six refused sessions in a row
// ask a human, none of them an attempt, and one that made calls ends the row.
func TestSixProviderRefusalsAskAHuman(t *testing.T) {
	h := newRig(t, func(h *rig) {
		refused := factoryd.SessionResult{Outcome: factoryd.OutcomeProviderRefused, SessionID: "s", Status: 503, Reason: "provider down"}
		h.sessionResults = []factoryd.SessionResult{refused, refused, refused, refused, refused, refused,
			{Outcome: factoryd.OutcomeNoPush, SessionID: "s7", Summary: "answered at last"},
			pushed("s8", "c1")}
	})
	h.signalAfter(24*time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	h.answerCaseAfter(23*time.Hour, 701)
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.asks) != 1 || !strings.Contains(h.asks[0], "6 sessions in a row") || h.tripInputs[0].Kind != factoryd.CaseProviderRefused {
		t.Fatalf("asks = %v kinds %v, want one provider refusal ask", h.asks, h.tripInputs)
	}
	if h.sessions[7].Attempt != 2 {
		t.Fatalf("attempt after the ask = %d, want 2: the refusals took no number", h.sessions[7].Attempt)
	}
}
