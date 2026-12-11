package workflow_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// A coding card runs sessions until its work verifies: the first session
// runs from the base on the start rung, its push opens pull request 9 once,
// the human's approval merges it, and the card ends done.
func TestACardEndsDoneWhenItsWorkVerifiesAndMerges(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.sessionResults = []factoryd.SessionResult{pushed("s1", "c1")}
	})
	h.signalAfter(time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.sessions) != 1 || h.sessions[0].Model != "factory/small" || h.sessions[0].StartRef != "" || h.sessions[0].Attempt != 1 {
		t.Fatalf("sessions = %+v, want one attempt from the base on the start rung", h.sessions)
	}
	if !slices.Equal(h.prsOpened, []string{"c1"}) {
		t.Fatalf("OpenPullRequest shas = %v, want the pushed head once", h.prsOpened)
	}
	if !slices.Equal(h.states, []string{"running", "in-review"}) {
		t.Fatalf("states = %v, want [running in-review]", h.states)
	}
	if len(h.merges) != 1 || h.merges[0] != "9 c1 sebastian" {
		t.Fatalf("merges = %v, want pull request 9 at the gated head c1", h.merges)
	}
}

// A session that stopped without a push hands its findings, its summary and
// its branch to the next session, which is attempt two on the same rung.
func TestTheNextSessionStartsWhereTheLastStopped(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.sessionResults = []factoryd.SessionResult{
			{Outcome: factoryd.OutcomeNoPush, SessionID: "s1", Summary: "stopped at the failing test",
				Findings: []string{"the login test fails"}, Commit: "c9"},
			pushed("s2", "c2"),
		}
	})
	h.signalAfter(time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.sessions) != 2 {
		t.Fatalf("sessions = %d, want two", len(h.sessions))
	}
	first, second := h.sessions[0], h.sessions[1]
	if second.Attempt != 2 || second.Model != first.Model {
		t.Fatalf("second session = attempt %d on %s, want attempt 2 on the same rung", second.Attempt, second.Model)
	}
	if second.ParentStop == "" || second.ParentOutcome != factoryd.OutcomeNoPush {
		t.Fatalf("second session names how the first stopped: %+v", second)
	}
	if !slices.Contains(second.Findings, "the login test fails") {
		t.Fatalf("second session findings = %v, want the first's finding carried", second.Findings)
	}
	if second.StartRef != "c9" {
		t.Fatalf("second session StartRef = %q, want the first's pushed head c9", second.StartRef)
	}
}

// A change request on the card's own pull request starts a new attempt with
// the request as a finding; two arriving together are coalesced into one.
func TestAChangeRequestStartsOneNewAttempt(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.sessionResults = []factoryd.SessionResult{pushed("s1", "c1"), pushed("s2", "c2")}
	})
	h.signalAfter(20*time.Minute, factoryd.SignalChangesRequested, factoryd.TaskSignal{Author: "sebastian", PR: 9, At: h.now()})
	h.signalAfter(20*time.Minute, factoryd.SignalChangesRequested, factoryd.TaskSignal{Author: "rev1", PR: 9, At: h.now().Add(time.Minute)})
	h.signalAfter(time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.sessions) != 2 {
		t.Fatalf("sessions = %d, want the change requests answered by one new attempt", len(h.sessions))
	}
	if n := len(h.sessions[1].Findings); n != 2 {
		t.Fatalf("second session findings = %d, want both change requests carried once", n)
	}
}
