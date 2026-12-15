package workflow_test

import (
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
