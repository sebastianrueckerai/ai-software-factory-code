package workflow_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A card a human's hold keeps back waits with no dependency open, asking
// again every 10 minutes, and starts its first session at the first check
// after the hold ended.
func TestAHeldCardStartsItsFirstSessionAfterTheHoldEnds(t *testing.T) {
	var start time.Time
	h := newRig(t, func(h *rig) {
		h.sessionResults = []factoryd.SessionResult{pushed("s1", "c1")}
		h.taskCfg = &factoryd.TaskConfig{Process: "maintenance", Track: policy.TrackDirect, Class: policy.ClassCoder, Session: policy.SessionCode,
			Stages: rigStages(), Queue: policy.QueueNone, Dependencies: &policy.Dependencies{WaitUntil: "done", OnFailed: "human"}}
		h.deps = func(now time.Time) factoryd.DepState {
			if start.IsZero() {
				start = now
			}
			if now.Sub(start) < 15*time.Minute {
				return factoryd.DepState{Hold: "on hold: after the split"}
			}
			return factoryd.DepState{}
		}
	})
	h.signalAfter(3*time.Hour, factoryd.SignalPRMerged, factoryd.TaskSignal{PR: 9})
	h.run()
	if len(h.sessionAt) != 1 || h.sessionAt[0].Sub(start) != 20*time.Minute {
		t.Fatalf("sessions began at %v after %v, want one at 20m, the first check after the hold ended", h.sessionAt, start)
	}
}
