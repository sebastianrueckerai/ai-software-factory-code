package taskflow_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// A card back from a wait takes a slot at the work bound: while the bound
// is taken, the card parks at the loop's top and runs nothing until a slot
// frees.
func TestAResumedCardWaitsForASlotAtTheWorkBound(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.admitResults = []activityio.ResumeSlot{{Granted: false}, {Granted: true}}
	})
	h.signalAfter(30*time.Minute, stepnames.SignalSlotFree, activityio.TaskSignal{})
	h.signalAfter(2*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	// the bound refused the first ask and the freed slot granted the second
	if len(h.admitSince) != 2 {
		t.Fatalf("admissions = %d, want the refused ask and the granted one", len(h.admitSince))
	}
	if h.rooms == 0 {
		t.Fatal("no session started at all")
	}
}

// A card whose run waited on a case is back from a wait when the case
// ends: the answer that takes its head through the gates again passes the
// work bound first, as its next session would. The session's start takes
// the first admission; the answer's is refused, and the freed slot grants
// the third, so the card's head reaches review only then.
func TestAReverifyAnswerPassesTheWorkBoundBeforeTheGates(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.sessionResults = []activityio.SessionResult{{Outcome: activityio.OutcomeCheckinHuman, SessionID: "s1", Commit: "c1",
			Reason: "the agent asked at its check-in", CheckIn: &gateresults.CheckInOutcome{ReasonKind: "gate", Reason: "the checks look flaky"}}}
		h.admitResults = []activityio.ResumeSlot{{Granted: true}, {Granted: false}, {Granted: true}}
	})
	h.env.RegisterDelayedCallback(func() {
		h.env.SignalWorkflow(stepnames.SignalCaseResolved, activityio.TaskSignal{Author: kernel.FactoryDecider, At: h.env.Now(),
			Case: &activityio.CaseSignal{CaseID: 701, Rung: 2, By: kernel.FactoryDecider, Res: cases.Resolution{Action: cases.ActReverify}}})
	}, 30*time.Minute)
	h.signalAfter(time.Hour, stepnames.SignalSlotFree, activityio.TaskSignal{})
	h.signalAfter(2*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.admitSince) != 3 || len(h.sessions) != 1 {
		t.Fatalf("admissions = %d, sessions = %d; want the session's, the refused answer's and the granted one, and one session", len(h.admitSince), len(h.sessions))
	}
}
