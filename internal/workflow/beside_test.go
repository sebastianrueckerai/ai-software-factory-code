package workflow_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// Red checks cancel the review that runs beside them: its concerns are
// never used, the agent gets the checks' findings.
func TestRedChecksCancelTheReviewBesideThem(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.checksResults = []factoryd.ChecksResult{
			{State: factoryd.ChecksFailure, Findings: []string{"the unit check fails"}},
			{State: factoryd.ChecksSuccess},
		}
		h.reviewResults = []factoryd.Review{
			{Verdict: "concerns", Findings: []string{"the error path is untested"}},
			{Verdict: "approve"},
		}
		h.sessionResults = []factoryd.SessionResult{pushed("s1", "c1"), pushed("s2", "c2")}
	})
	h.signalAfter(2*time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if !slices.Contains(h.sessions[1].Findings, "the unit check fails") {
		t.Fatalf("second session findings = %v, want the checks' findings", h.sessions[1].Findings)
	}
	if slices.Contains(h.sessions[1].Findings, "the error path is untested") {
		t.Fatalf("second session findings = %v, want the cancelled review's concerns unused", h.sessions[1].Findings)
	}
}
