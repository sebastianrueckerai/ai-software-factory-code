package workflow_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A human's comment at a card stopped on its session cap, its agent-time cap
// or its budget floor starts no session: the run asks the stop again. Only
// an answer through the case buys room, so a comment never spends past a cap.
func TestAReplyAtACapStartsNoSession(t *testing.T) {
	for name, tc := range map[string]struct {
		usage   kernel.TaskUsage
		funding string
		asked   string
	}{
		"session cap":    {kernel.TaskUsage{Attempts: 3, AgentTime: time.Minute}, "", factoryd.CapReachedLadder},
		"agent-time cap": {kernel.TaskUsage{Attempts: 1, AgentTime: 20 * time.Minute}, "", factoryd.TimeCapReachedLadder},
		"budget floor":   {kernel.TaskUsage{Attempts: 1, AgentTime: time.Minute}, factoryd.BudgetRefused + ": raise the budget", factoryd.BudgetRefused},
	} {
		t.Run(name, func(t *testing.T) {
			h := newRig(t, func(h *rig) {
				h.state.Usage = tc.usage
				if tc.funding != "" {
					h.funding = []factoryd.Funding{{Why: tc.funding}}
				}
			})
			h.signalAfter(6*time.Hour, factoryd.SignalHumanComment, factoryd.TaskSignal{Author: "sebastian", Body: "go on with this", Comment: 700})
			h.signalAfter(48*time.Hour, factoryd.SignalIssueClosed, factoryd.TaskSignal{Author: "sebastian"})
			h.run()
			asks := 0
			for _, s := range h.asks {
				if strings.HasPrefix(s, tc.asked) {
					asks++
				}
			}
			if len(h.sessions) != 0 || asks != 2 {
				t.Fatalf("sessions %d, asks %q: want no session and the stop asked before and after the comment", len(h.sessions), h.asks)
			}
		})
	}
}

// With room left, a human's comment at the stop of an agent's own question
// starts the next session with the comment among its answers.
func TestAReplyAtAnAgentsStopStartsTheNextSessionWithTheComment(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.sessionResults = []factoryd.SessionResult{
			{Outcome: factoryd.OutcomeEscalate, SessionID: "s1", Summary: "stopped", Reason: factoryd.AgentAsks + "which file?\nWhy: two match", Kind: factoryd.CaseAgentEscalate},
			pushed("s2", "c1"),
		}
	})
	h.signalAfter(6*time.Hour, factoryd.SignalHumanComment, factoryd.TaskSignal{Author: "sebastian", Body: "go on with this", Comment: 700})
	h.signalAfter(8*time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" || len(h.sessions) != 2 || len(h.asks) != 1 ||
		!strings.Contains(strings.Join(h.sessions[1].Answers, "\n"), "go on with this") {
		t.Fatalf("sessions %+v, asks %q: want the stop asked once and the comment in the next session's answers", h.sessions, h.asks)
	}
}
