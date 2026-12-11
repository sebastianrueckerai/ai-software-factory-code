package workflow_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// A roll runs no session and no queue turn: its commit comes from the roll
// task, the stages verify it, and the merge's rollout confirms it.
func TestARollRunsNoSessionAndNoQueueTurn(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.state.Roll = true
		h.rollouts = 0
	})
	h.signalAfter(2*time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done at the confirmed rollout", final)
	}
	if len(h.sessions) != 0 {
		t.Fatalf("sessions = %d, want none for a roll", len(h.sessions))
	}
	if h.enterQueue != 0 {
		t.Fatalf("queue entries = %d, want none for a roll", h.enterQueue)
	}
	if h.rollouts != 1 {
		t.Fatalf("rollout waits = %d, want the merge's rollout confirmed", h.rollouts)
	}
}

// A rollout the bound leaves unconfirmed is reverted by the factory's own
// pull request, and the roll ends failed naming it.
func TestARolloutLeftUnconfirmedIsReverted(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.state.Roll = true
		h.rolloutResults = []factoryd.RolloutResult{{Confirmed: false}}
	})
	h.signalAfter(2*time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "failed" {
		t.Fatalf("final = %q; want failed", final)
	}
	if len(h.reverts) != 1 {
		t.Fatalf("reverts = %v, want the factory's revert pull request", h.reverts)
	}
	if h.finals[0][1] == "" {
		t.Fatalf("reason = %q, want the end to name what was reverted", h.finals[0][1])
	}
}

// Images folded in before a merge re-cut the roll: the next commit is cut
// from the folded task and the merge happens on it.
func TestImagesFoldedInReCutTheRollBeforeItsMerge(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.state.Roll = true
		h.rollCommits = []string{"r1", "r2"}
	})
	h.signalAfter(30*time.Minute, factoryd.SignalRollFolded, factoryd.TaskSignal{Author: "the roll task"})
	h.signalAfter(2*time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.sessions) != 0 {
		t.Fatalf("sessions = %d, want none for a roll", len(h.sessions))
	}
	if len(h.merges) != 1 || !containsCommit(h.merges[0], "r2") {
		t.Fatalf("merges = %v, want the merge on the re-cut commit r2", h.merges)
	}
}

func containsCommit(merge, commit string) bool {
	for i := 0; i+len(commit) <= len(merge); i++ {
		if merge[i:i+len(commit)] == commit {
			return true
		}
	}
	return false
}
