package workflow_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// Three sessions in a row with no model answer take no number of the
// session cap and ask a human, naming the last stop; an answered session
// starts the row again.
func TestThreeSessionsWithNoModelAnswerAskAHuman(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.sessionUnanswered = true
		h.sessionResults = []factoryd.SessionResult{
			{Outcome: factoryd.OutcomeNoPush, SessionID: "s1", Summary: "the gateway refused"},
			{Outcome: factoryd.OutcomeNoPush, SessionID: "s2", Summary: "the gateway refused"},
			{Outcome: factoryd.OutcomeNoPush, SessionID: "s3", Summary: "the gateway refused"},
			pushed("s4", "c1"),
		}
	})
	h.signalAfter(time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	h.answerCaseAfter(30*time.Minute, 701)
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.sessions) != 4 {
		t.Fatalf("sessions = %d, want the three unanswered and one after the ask", len(h.sessions))
	}
	// the unanswered sessions took no number of the session cap
	if h.sessions[3].Attempt != 1 {
		t.Fatalf("attempt after the ask = %d, want 1: the unanswered ran to no number", h.sessions[3].Attempt)
	}
	if len(h.asks) != 1 || !strings.Contains(h.asks[0], "No session got a model answer") {
		t.Fatalf("asks = %v, want the no-answer ask once", h.asks)
	}
	if k := h.tripInputs[0].Kind; k != factoryd.CaseNoAnswer {
		t.Fatalf("ask kind = %q, want no_answer", k)
	}
}

// The platform ending a session is no attempt and no climb: three in a row
// open one case that names each death, and a session that ran breaks the row.
func TestPlatformDeathsAreNoAttemptAndAskAtThree(t *testing.T) {
	death := func(s string) kube.DeathRecord {
		return kube.DeathRecord{Class: "evicted", Rule: kube.RuleDisruption, At: time.Date(2026, 10, 14, 9, 30, 0, 0, time.UTC), Node: "n1", Reason: s}
	}
	h := newRig(t, func(h *rig) {
		h.sessionResults = []factoryd.SessionResult{
			{Outcome: factoryd.OutcomePlatformKilled, SessionID: "s1", Model: "factory/small", Death: ptr(death("evicted"))},
			{Outcome: factoryd.OutcomePlatformKilled, SessionID: "s2", Model: "factory/small", Death: ptr(death("evicted again"))},
			{Outcome: factoryd.OutcomePlatformKilled, SessionID: "s3", Model: "factory/small", Death: ptr(death("third"))},
			pushed("s4", "c1"),
		}
	})
	h.signalAfter(time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	h.answerCaseAfter(30*time.Minute, 701)
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.asks) != 1 {
		t.Fatalf("asks = %v, want one case at the third death", h.asks)
	}
	if k := h.tripInputs[0].Kind; k != factoryd.CasePlatformFault {
		t.Fatalf("ask kind = %q, want platform_fault", k)
	}
	for _, want := range []string{"Kubernetes stopped the pod", "on n1", "9:30"} {
		if !strings.Contains(h.asks[0], want) {
			t.Fatalf("ask %q names none of %q", h.asks[0], want)
		}
	}
	if h.sessions[3].Attempt != 1 {
		t.Fatalf("attempt after the deaths = %d, want 1: the deaths are no attempts", h.sessions[3].Attempt)
	}
	if h.sessions[1].Model != "factory/small" {
		t.Fatalf("second session model = %q, want no climb on a platform death", h.sessions[1].Model)
	}
}

func ptr[T any](v T) *T { return &v }
