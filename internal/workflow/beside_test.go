package workflow_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// The model review runs beside the checks wait: it starts while the checks
// are still running, and its verdict is at hand when they end.
func TestTheReviewRunsBesideTheChecksWait(t *testing.T) {
	h := newRig(t, nil)
	h.signalAfter(2*time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.reviews) != 1 {
		t.Fatalf("reviews = %d, want one beside the checks", len(h.reviews))
	}
	if h.reviewAt[0].Sub(h.sessionAt[0]) != 0 {
		t.Fatalf("the review started at %v, want during the checks wait (at the session's push)", h.reviewAt[0])
	}
}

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

// The issue's close decides over an awaited gate: the card ends closed
// while the checks wait still runs.
func TestTheIssuesCloseDecidesOverAnAwaitedReview(t *testing.T) {
	h := newRig(t, nil)
	h.signalAfter(30*time.Minute, factoryd.SignalIssueClosed, factoryd.TaskSignal{Author: "sebastian"})
	if final := h.run(); final != "closed" {
		t.Fatalf("final = %q; want closed", final)
	}
}
