package workflow_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

func needsInfo(session string) factoryd.SessionResult {
	return factoryd.SessionResult{Outcome: factoryd.OutcomeNeedsInfo, SessionID: session, Summary: "supervisor: escalate after agent_info_request",
		Reason: "The agent asks the issue's author: Which browser?\nTried: the steps\nNeeds: the version", Kind: factoryd.CaseAgentRequestInfo}
}

// A card that needs the issue's author asks once, ignores a comment older
// than the request, and resumes with the author's answer as information for
// the next session's brief; the card ends at its merge.
func TestACardResumesWithTheIssueAuthorsAnswer(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.sessionResults = []factoryd.SessionResult{needsInfo("s1"), pushed("s2", "c2")}
	})
	h.signalAfter(time.Hour, factoryd.SignalPosterComment, factoryd.TaskSignal{Author: "visitor", Body: "old", Comment: 10})
	h.signalAfter(2*time.Hour, factoryd.SignalPosterComment, factoryd.TaskSignal{Author: "visitor", Body: "Firefox 131", Comment: 700})
	h.signalAfter(3*time.Hour, factoryd.SignalPRMerged, factoryd.TaskSignal{PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if !slices.Equal(h.infoAsked, []string{needsInfo("s1").Reason}) {
		t.Fatalf("info requests %q, want the one question", h.infoAsked)
	}
	if len(h.sessions) != 2 || !slices.Equal(h.sessions[1].PosterInfo, []string{"visitor: Firefox 131"}) {
		t.Fatalf("sessions %+v, want the second with the author's answer as information", h.sessions)
	}
}

// An author who never answers: the issue closes as not reproducible after
// 14 days and the card ends closed, with no second session.
func TestACardWaitingForItsAuthorClosesAfter14Days(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.sessionResults = []factoryd.SessionResult{needsInfo("s1")}
	})
	start := h.now()
	h.signalAfter(24*time.Hour, factoryd.SignalPosterComment, factoryd.TaskSignal{Author: "visitor", Body: "old", Comment: 5})
	if final := h.run(); final != "closed" {
		t.Fatalf("final = %q; want closed", final)
	}
	if h.closed != 1 || len(h.sessions) != 1 {
		t.Fatalf("closes %d, sessions %d; want one close and no second session", h.closed, len(h.sessions))
	}
	if waited := h.finishedAt.Sub(start); waited < 14*24*time.Hour || waited > 14*24*time.Hour+time.Hour {
		t.Fatalf("closed after %s, want 14 days", waited)
	}
}
