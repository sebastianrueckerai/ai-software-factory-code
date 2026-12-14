package workflow_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// The session cap's card asks once and lists each finding once, and the
// answer buys one more session.
func TestTheSessionCapCardListsEachFindingOnceAndAsksOnce(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.cfg.MaxSessions = 2
		h.checksResults = []factoryd.ChecksResult{
			{State: factoryd.ChecksFailure, Findings: []string{"the login test fails"}},
			{State: factoryd.ChecksFailure, Findings: []string{"the login test fails"}},
			{State: factoryd.ChecksFailure, Findings: []string{"the login test fails"}},
			{State: factoryd.ChecksSuccess},
			{State: factoryd.ChecksSuccess},
		}
		h.sessionResults = []factoryd.SessionResult{
			pushed("s1", "c1"),
			pushed("s2", "c2"),
		}
	})
	h.signalAfter(4*time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	// the console's answer to a cap card extends the card: the raise is on
	// the row, which ReadUsage reads back. Each answer buys one session.
	h.answerCaseAfter(30*time.Minute, 701)
	h.env.RegisterDelayedCallback(func() { h.usageRow.RaisedSessions = 1 }, 30*time.Minute)
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.asks) != 1 {
		t.Fatalf("asks = %d, want the cap card once", len(h.asks))
	}
	ask := h.asks[0]
	// the card names the finding once per round line and adds no bare copy
	// of it: two red rounds, two lines, no repetition beside them
	if n := strings.Count(ask, "the login test fails"); n != 2 {
		t.Fatalf("the cap card names the finding %d times, want once per red round: %q", n, ask)
	}
	if strings.Count(ask, "- checks, round 1: the login test fails") != 1 ||
		strings.Count(ask, "- checks, round 2: the login test fails") != 1 ||
		strings.Contains(ask, "\n- the login test fails") {
		t.Fatalf("the cap card's lines are not one per round: %q", ask)
	}
	// the run's own grant buys one session past the cap, the answer's
	// raise the rest: with the raise the sessions run on
	if len(h.sessions) != 3 {
		t.Fatalf("sessions = %d, want the sessions the grant and the answer bought", len(h.sessions))
	}
}

// The wall-clock cap's card asks for the time alone, and the answer buys
// the time: the next session runs on it.
func TestTheWallClockCapCardBuysTheTimeAlone(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.cfg.WallClockCap = 2 * time.Minute
		h.state.Usage = kernel.TaskUsage{AgentTime: 90 * time.Second, Attempts: 1}
		h.sessionResults = []factoryd.SessionResult{pushed("s1", "c1")}
	})
	h.signalAfter(time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	h.answerCaseAfter(30*time.Minute, 701)
	h.env.RegisterDelayedCallback(func() { h.usageRow.RaisedTime = 2 * time.Minute }, 30*time.Minute)
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.asks) != 1 {
		t.Fatalf("asks = %v, want the time cap's card once", h.asks)
	}
	if len(h.sessions) != 1 {
		t.Fatalf("sessions = %d, want the answer to buy the session the time pays for", len(h.sessions))
	}
}
