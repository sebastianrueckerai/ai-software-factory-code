package workflow_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// The wait for a node's room is a step of its own before every session, and
// no clock of the card runs in it: a card at its agent-time cap still gets
// its room wait, and the sessions run after it.
func TestTheRoomWaitIsAStepBeforeEverySession(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.cfg.WallClockCap = 2 * time.Minute
		h.state.Usage = kernel.TaskUsage{AgentTime: 90 * time.Second, Attempts: 1}
		h.sessionResults = []factoryd.SessionResult{pushed("s1", "c1")}
	})
	h.signalAfter(time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	h.answerCaseAfter(40*time.Minute, 701)
	h.env.RegisterDelayedCallback(func() { h.usageRow.RaisedTime = 2 * time.Minute }, 40*time.Minute)
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if h.rooms != len(h.sessions) {
		t.Fatalf("room waits = %d for %d sessions, want one step before each session", h.rooms, len(h.sessions))
	}
	if h.rooms == 0 {
		t.Fatal("no room wait ran")
	}
}
