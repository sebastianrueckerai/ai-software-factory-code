package workflow_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A day cap that binds before a session holds the card to the cap's turn:
// no human is asked, the policy load's wake ends the wait, and the session
// runs once the floor reads funded.
func TestADayCapHoldsTheCardToItsTurnAndWakesOnTheLoad(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.funding = []factoryd.Funding{
			{Why: "the day's headroom is spent: the cap waits for the UTC day's turn", Decision: policy.RefusedDayCap},
			{},
		}
		h.capResume = &factoryd.CapResumed{Resume: true, Why: "the day turned"}
	})
	h.signalAfter(30*time.Minute, factoryd.SignalPolicyLoaded, factoryd.TaskSignal{})
	h.signalAfter(2*time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	// the cap's case stands (the rungs may act on it), but the card waits
	// for the cap, not for a human: it resumed on the load, with no answer
	if len(h.asks) != 1 {
		t.Fatalf("asks = %d, want the cap's own case once", len(h.asks))
	}
	if len(h.sessions) != 1 {
		t.Fatalf("sessions = %d, want the session the lifted cap let run", len(h.sessions))
	}
}

// A session the gateway stopped at a cap before its first call is no
// attempt: the card waits the cap out the same way.
func TestACappedSessionIsNoAttemptAndWaitsTheCapOut(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.sessionResults = []factoryd.SessionResult{
			{Outcome: factoryd.OutcomeNoPush, SessionID: "s1", Capped: &factoryd.CapRefusal{
				Refusal: policy.Refusal{Decision: policy.RefusedMonthCap, Reason: "the month's cap is spent"},
			}},
			pushed("s2", "c1"),
		}
		h.capResume = &factoryd.CapResumed{Resume: true, Why: "the month turned"}
	})
	h.signalAfter(30*time.Minute, factoryd.SignalPolicyLoaded, factoryd.TaskSignal{})
	h.signalAfter(2*time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.sessions) != 2 || h.sessions[1].Attempt != 1 {
		t.Fatalf("sessions = %d, want the capped session to take no attempt", len(h.sessions))
	}
	if len(h.asks) != 0 {
		t.Fatalf("asks = %v, want none", h.asks)
	}
}
