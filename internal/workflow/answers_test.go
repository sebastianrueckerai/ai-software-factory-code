package workflow_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// The wait takes its own case's answer alone: another case's resolution
// does not end it, a reply older than the ask's comment is no answer, and
// the webhook's copy of the answer's comment is no second answer. The
// answer reaches the next session once, dated.
func TestTheWaitTakesItsOwnCasesAnswerAlone(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.sessionResults = []factoryd.SessionResult{
			{Outcome: factoryd.OutcomeEscalate, SessionID: "s1", Reason: "the agent is stuck on the failing login test",
				Choices: []string{"probe the gateway"}, Kind: factoryd.CaseOther,
				Findings: []string{"the login test fails"}},
			pushed("s2", "c1"),
		}
	})
	// the stop asks at case 701 with its comment 601 (the rig's stub)
	// another case's resolution: kept for its own case, this wait waits on
	h.env.RegisterDelayedCallback(func() {
		h.env.SignalWorkflow(factoryd.SignalCaseResolved, factoryd.TaskSignal{
			Author: "sebastian", At: h.env.Now(),
			Case: &factoryd.CaseSignal{CaseID: 999, Rung: 3, By: "sebastian", Res: factoryd.Resolution{Action: factoryd.ActContinue}},
		})
	}, 30*time.Minute)
	// a reply older than the ask's comment answers nothing
	h.signalAfter(35*time.Minute, factoryd.SignalHumanComment, factoryd.TaskSignal{Author: "sebastian", Comment: 5, Body: "an older reply", At: h.now()})
	// the ask's own answer, whose comment the webhook copies: one answer
	h.env.RegisterDelayedCallback(func() {
		h.env.SignalWorkflow(factoryd.SignalHumanComment, factoryd.TaskSignal{Author: "sebastian", Comment: 601, Body: "probe the gateway", At: h.now()})
	}, 60*time.Minute)
	h.env.RegisterDelayedCallback(func() {
		h.env.SignalWorkflow(factoryd.SignalCaseResolved, factoryd.TaskSignal{
			Author: "sebastian", At: h.env.Now(), Comment: 601,
			Case: &factoryd.CaseSignal{CaseID: 701, Rung: 3, By: "sebastian", Comment: 601,
				Res: factoryd.Resolution{Action: factoryd.ActContinue, Note: "probe the gateway"}},
		})
	}, 60*time.Minute)
	h.signalAfter(2*time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.sessions) != 2 {
		t.Fatalf("sessions = %d, want the stop's and one after the answer", len(h.sessions))
	}
	if wait := h.sessionAt[1].Sub(h.sessionAt[0]); wait != time.Hour {
		t.Fatalf("the next session started %v after the stop, want at the answer's arrival (1h), not the stray's (30m)", wait)
	}
	in := h.sessions[1]
	if len(in.Answers) != 1 || !strings.Contains(in.Answers[0], "probe the gateway") {
		t.Fatalf("answers = %v, want the human's words once", in.Answers)
	}
	if !slices.Contains(in.Findings, "the login test fails") {
		t.Fatalf("findings = %v, want the stop's findings carried", in.Findings)
	}
}
