package workflow_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// A human's hold stops the running session: no gate runs on its push, the
// card parks at the loop's top, and the release wakes the next session from
// the held session's push.
func TestAHeldStopRunsNoGateAndTheReleaseStartsTheNextSession(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.sessionResults = []factoryd.SessionResult{
			{Outcome: factoryd.OutcomeHeld, SessionID: "s1", Commit: "c1", Reason: "sebastian held the card", Model: "factory/small"},
			pushed("s2", "c2"),
		}
	})
	h.signalAfter(30*time.Minute, factoryd.SignalSlotFree, factoryd.TaskSignal{})
	h.signalAfter(2*time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.sessions) != 2 || h.sessions[1].StartRef != "c1" {
		t.Fatalf("sessions = %+v, want the next session from the held session's push", h.sessions)
	}
	if len(h.checksRead) != 1 {
		t.Fatalf("checks reads = %d, want none for the held stop and one for the verify", len(h.checksRead))
	}
	if len(h.asks) != 0 {
		t.Fatalf("asks = %v, want none: a hold is no ask", h.asks)
	}
}
