package workflow_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// A rollout the bound leaves unconfirmed is reverted by the factory's own
// pull request, and the roll ends failed naming it.
func TestARolloutLeftUnconfirmedIsReverted(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.state.Roll = true
		h.rolloutResults = []cases.RolloutResult{{Confirmed: false}}
	})
	h.signalAfter(2*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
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
