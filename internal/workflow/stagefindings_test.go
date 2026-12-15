package workflow_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// A stage's concerns go back to the agent as the next session's findings.
func TestReviewConcernsGoBackToTheAgentAsFindings(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.reviewResults = []factoryd.Review{
			{Verdict: "concerns", Summary: "the error path is untested", Findings: []string{"the error path is untested"}},
			{Verdict: "approve"},
		}
		h.sessionResults = []factoryd.SessionResult{pushed("s1", "c1"), pushed("s2", "c2")}
	})
	h.signalAfter(time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.sessions) != 2 {
		t.Fatalf("sessions = %d, want the concerns to buy one session", len(h.sessions))
	}
	if !slices.Contains(h.sessions[1].Findings, "the error path is untested") {
		t.Fatalf("second session findings = %v, want the review's finding carried", h.sessions[1].Findings)
	}
}
