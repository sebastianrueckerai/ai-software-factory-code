package taskflow_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/taskflow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// updateCard is a queued update card whose move makes commit m1.
func updateCard(h *rig) {
	h.state = activityio.RunState{Status: "queued", Source: kernel.SourceBump, Bump: true}
	h.moved = taskflow.BumpMoved{Commit: "m1"}
}

func redChecks(onMain bool) activityio.ChecksResult {
	return activityio.ChecksResult{State: activityio.ChecksFailure, Findings: []string{"check \"test\": failure\n--- FAIL: TestX"},
		Failed: []activityio.FailedCheck{{Name: "test", Tail: "--- FAIL: TestX", OnMain: onMain}}}
}

// An update card whose checks are green makes its move, opens its pull
// request and merges with no session.
func TestAGreenUpdateCardMergesWithNoSession(t *testing.T) {
	h := newRig(t, updateCard)
	h.signalAfter(time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "operator", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final %q, finals %v", final, h.finals)
	}
	if !slices.Equal(h.states, []string{"running", "in-review"}) || !slices.Equal(h.prsOpened, []string{"m1"}) || len(h.sessions) != 0 ||
		!slices.Equal(h.merges, []string{"9 m1 operator"}) || len(h.bumpDrops) != 0 {
		t.Errorf("states %v, pull requests %v, %d sessions, merges %v, drops %v: want the move's pull request merged with no session and no drop",
			h.states, h.prsOpened, len(h.sessions), h.merges, h.bumpDrops)
	}
}

// Red checks run once more; red again they are recorded once and go to a
// session on the same card. The session's own red head goes back to the next
// session at once, as any card's does.
func TestARedUpdateCardStartsASessionWithTheLog(t *testing.T) {
	h := newRig(t, func(h *rig) {
		updateCard(h)
		h.checksResults = []activityio.ChecksResult{redChecks(false), redChecks(false), redChecks(false), {State: activityio.ChecksSuccess}}
	})
	h.signalAfter(3*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "operator", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final %q, finals %v", final, h.finals)
	}
	if h.reruns != 1 || len(h.bumpReds) != 1 || !slices.Equal(h.bumpReds[0], redChecks(false).Failed) {
		t.Errorf("%d re-runs, bump_red %v: want one of each, with the failed check", h.reruns, h.bumpReds)
	}
	if len(h.sessions) != 2 {
		t.Fatalf("%d sessions, want the red move's and the red head's of that session", len(h.sessions))
	}
	if in := h.sessions[0]; in.Attempt != 1 || len(in.Findings) != 1 || !strings.Contains(in.Findings[0], "--- FAIL: TestX") {
		t.Errorf("the first session's input %+v, want attempt 1 with the check's log", in)
	}
}

// Red checks that all fail on main too are not the move's: the card ends
// failed before any session, and records no red.
func TestAnUpdateCardOnARedMainFailsWithNoSession(t *testing.T) {
	h := newRig(t, func(h *rig) {
		updateCard(h)
		h.checksResults = []activityio.ChecksResult{redChecks(true)}
	})
	if final := h.run(); final != "failed" || len(h.sessions) != 0 || h.reruns != 1 || len(h.bumpReds) != 0 || !slices.Equal(h.bumpDrops, []string{"failed"}) {
		t.Errorf("final %q (%v), %d sessions, %d re-runs, reds %v, drops asked %v: want failed after one re-run with no session",
			final, h.finals, len(h.sessions), h.reruns, h.bumpReds, h.bumpDrops)
	}
}

// A move main holds already ends the card done, and one that cannot be made
// ends it failed; neither opens a pull request.
func TestAnUpdateCardWithNothingToVerifyEndsAtItsStart(t *testing.T) {
	h := newRig(t, func(h *rig) {
		updateCard(h)
		h.moved = taskflow.BumpMoved{Current: "main abc has nothing left to move for go"}
	})
	if final := h.run(); final != "done" || h.finals[0][1] != "main abc has nothing left to move for go" || len(h.prsOpened) != 0 || len(h.bumpDrops) != 0 {
		t.Errorf("final %q, finals %v, pull requests %v, drops %v", final, h.finals, h.prsOpened, h.bumpDrops)
	}
	h = newRig(t, func(h *rig) { updateCard(h); h.moveErr = activityio.TerminalError("the store lacks go1.26.11") })
	if final := h.run(); final != "failed" || h.finals[0][1] != "the update could not make the move: the store lacks go1.26.11" || len(h.prsOpened) != 0 {
		t.Errorf("final %q, finals %v, pull requests %v", final, h.finals, h.prsOpened)
	}
}
