package workflow_test

import (
	"slices"
	"testing"
	"time"

	"go.temporal.io/sdk/temporal"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// A head a gate finds the pull request on after the stages ran restarts
// every stage on it: the gate runs again from the first, and the checks
// read the new head.
func TestAMovedHeadRestartsEveryStage(t *testing.T) {
	h := newRig(t, func(h *rig) {
		moved := true
		h.policyErr = func() error {
			if moved {
				moved = false
				return temporal.NewNonRetryableApplicationError("the head moved past its gates", "head-moved", nil)
			}
			return nil
		}
		h.branchHead = "c2"
	})
	h.signalAfter(2*time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.policies) != 2 {
		t.Fatalf("policy gate runs = %d, want every stage run again on the moved head", len(h.policies))
	}
	if !slices.Contains(h.checksRead, "c2") {
		t.Fatalf("checks read = %v, want the moved head's checks", h.checksRead)
	}
	if len(h.sessions) != 1 {
		t.Fatalf("sessions = %d, want none for the restart", len(h.sessions))
	}
}
