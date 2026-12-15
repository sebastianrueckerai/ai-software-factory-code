package workflow_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// Three sessions in a row with no model answer take no number of the
// session cap and ask a human, naming the last stop; an answered session
// starts the row again.
func TestThreeSessionsWithNoModelAnswerAskAHuman(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.sessionUnanswered = true
		h.sessionResults = []factoryd.SessionResult{
			{Outcome: factoryd.OutcomeNoPush, SessionID: "s1", Summary: "the gateway refused"},
			{Outcome: factoryd.OutcomeNoPush, SessionID: "s2", Summary: "the gateway refused"},
			{Outcome: factoryd.OutcomeNoPush, SessionID: "s3", Summary: "the gateway refused"},
			pushed("s4", "c1"),
		}
	})
	h.signalAfter(time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	h.answerCaseAfter(30*time.Minute, 701)
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.sessions) != 4 {
		t.Fatalf("sessions = %d, want the three unanswered and one after the ask", len(h.sessions))
	}
	// the unanswered sessions took no number of the session cap
	if h.sessions[3].Attempt != 1 {
		t.Fatalf("attempt after the ask = %d, want 1: the unanswered ran to no number", h.sessions[3].Attempt)
	}
	if len(h.asks) != 1 || !strings.Contains(h.asks[0], "No session got a model answer") {
		t.Fatalf("asks = %v, want the no-answer ask once", h.asks)
	}
	if k := h.tripInputs[0].Kind; k != factoryd.CaseNoAnswer {
		t.Fatalf("ask kind = %q, want no_answer", k)
	}
}
