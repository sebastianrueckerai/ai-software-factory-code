package taskflow_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// The answer that names the successor continues the card as a new one: the
// successor files once with the card's findings and its pull request, and
// this card ends closed into it.
func TestTheSuccessorAnswerContinuesTheCard(t *testing.T) {
	h := newRig(t, func(h *rig) {
		// the check-in's stop carries the work state, which the successor
		// takes over
		h.sessionResults = []activityio.SessionResult{
			{Outcome: activityio.OutcomeCheckinHuman, SessionID: "s1", Reason: "the agent asked the human at its check-in",
				CheckIn: &gateresults.CheckInOutcome{ReasonKind: "gate", Reason: "the plan does not fit the repo",
					Findings: []sessionfacts.CheckFinding{{Text: "the plan misses the schema", Source: "agent"}}}},
		}
	})
	h.env.RegisterDelayedCallback(func() {
		h.env.SignalWorkflow(stepnames.SignalCaseResolved, activityio.TaskSignal{
			Author: "sebastian", At: h.env.Now(),
			Case: &activityio.CaseSignal{CaseID: 701, Rung: 3, By: "sebastian",
				Res: cases.Resolution{Action: cases.ActSuccessor, Note: "cut a successor"}},
		})
	}, 30*time.Minute)
	if final := h.run(); final != "closed" {
		t.Fatalf("final = %q; want closed into the successor", final)
	}
	if len(h.successors) != 1 {
		t.Fatalf("successors = %d, want one filed", len(h.successors))
	}
	if !strings.Contains(h.successors[0].Findings, "the plan misses the schema") {
		t.Fatalf("successor findings = %q, want the card's findings carried", h.successors[0].Findings)
	}
	if h.successors[0].PR != 0 {
		t.Fatalf("successor PR = %d, want none: the card had no open pull request", h.successors[0].PR)
	}
}
