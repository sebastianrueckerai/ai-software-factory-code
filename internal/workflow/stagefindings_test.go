package workflow_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A stage's concerns go back to the agent as the next session's findings.
func TestReviewConcernsGoBackToTheAgentAsFindings(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.reviewResults = []factoryd.Review{
			{Verdict: "concerns", Summary: "the error path is untested", Findings: []string{"the error path is untested"}},
			{Verdict: "approve"},
		}
		h.sessionResults = []factoryd.SessionResult{pushed("s1", "c1"), pushed("s2", "c2")}
	})
	h.signalAfter(time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.sessions) != 2 {
		t.Fatalf("sessions = %d, want the concerns to buy one session", len(h.sessions))
	}
	if !slices.Contains(h.sessions[1].Findings, "the error path is untested") {
		t.Fatalf("second session findings = %v, want the review's finding carried", h.sessions[1].Findings)
	}
}

// At the last round a stage's findings meant for the agent go onto the
// card: the session cap's case opens and names them, no session runs.
func TestFindingsAtTheLastRoundGoOntoTheCard(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.cfg.MaxSessions = 1
		h.reviewResults = []factoryd.Review{
			{Verdict: "concerns", Summary: "the error path is untested", Findings: []string{"the error path is untested"}},
			{Verdict: "approve"},
		}
		h.sessionResults = []factoryd.SessionResult{pushed("s1", "c1"), pushed("s2", "c2")}
	})
	h.answerCaseAfter(30*time.Minute, 701)
	h.env.RegisterDelayedCallback(func() { h.usageRow.RaisedSessions = 1 }, 30*time.Minute)
	h.signalAfter(time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.asks) != 1 {
		t.Fatalf("asks = %d, want the cap's card at the last round", len(h.asks))
	}
	if k := h.tripInputs[0].Kind; k != factoryd.CaseSessionCap {
		t.Fatalf("ask kind = %q, want session_cap", k)
	}
	if !strings.Contains(h.asks[0], "the error path is untested") {
		t.Fatalf("the card misses the finding: %q", h.asks[0])
	}
}

// A stage the process disables is recorded as skipped on the timeline, and
// the stage's gate never runs.
func TestADisabledStageIsRecordedSkipped(t *testing.T) {
	h := newRig(t, func(h *rig) {
		stages := rigStages()
		for i := range stages {
			if stages[i].Name == policy.StageMigration {
				stages[i].Enabled = false
			}
		}
		h.taskCfg = &factoryd.TaskConfig{Process: "maintenance", Track: policy.TrackDirect, Class: policy.ClassCoder,
			Session: policy.SessionCode, Stages: stages, Queue: policy.QueueNone}
	})
	h.signalAfter(time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if !slices.Contains(h.recorded, "stage_skipped") {
		t.Fatalf("recorded = %v, want the disabled stage recorded skipped", h.recorded)
	}
}
