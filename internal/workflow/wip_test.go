package workflow_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// A healed card with no pull request starts its session from the branch's
// head, so the last session's unpushed work is not lost.
func TestAHealedCardWithNoPullRequestStartsFromTheBranchHead(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.state.Head = "h1"
		h.branchHead = "h1"
	})
	h.signalAfter(time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if h.sessions[0].StartRef != "h1" {
		t.Fatalf("start ref = %q, want the branch's head", h.sessions[0].StartRef)
	}
}

// An interim head the pull request holds is continued from, never judged:
// a gate refusal of an interim head continues the session from it.
func TestAnInterimHeadContinuesTheSession(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.state.PR = factoryd.PullRequest{Number: 9}
		h.state.Head = "c9"
		h.state.Unfinished = true
	})
	h.signalAfter(time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if h.sessions[0].StartRef != "c9" {
		t.Fatalf("start ref = %q, want the interim head the session continues from", h.sessions[0].StartRef)
	}
}
