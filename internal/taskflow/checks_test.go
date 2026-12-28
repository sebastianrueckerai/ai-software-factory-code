package taskflow_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// Checks that the pause of a part's move held back are waited for again, as
// often as it takes, and the card does not end.
func TestChecksHeldByAPauseAreWaitedForAgain(t *testing.T) {
	held := activityio.ChecksResult{State: activityio.ChecksHeld}
	h := newRig(t, func(h *rig) {
		h.checksResults = []activityio.ChecksResult{held, held, held, {State: activityio.ChecksSuccess}}
	})
	h.signalAfter(time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" || len(h.checksRead) != 4 || len(h.sessions) != 1 {
		t.Fatalf("final %q after %d waits and %d sessions; want done after 4 waits and one session", final, len(h.checksRead), len(h.sessions))
	}
}

// A red head's checks are the findings for the agent: the failed check is
// named with its log tail, and no merge is tried.
func TestARedHeadChecksAreFindingsForTheAgent(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.checksResults = []activityio.ChecksResult{
			{State: activityio.ChecksFailure, Findings: []string{"unit fails: FAIL: TestLogin"}},
			{State: activityio.ChecksSuccess},
		}
		h.sessionResults = []activityio.SessionResult{pushed("s1", "c1"), pushed("s2", "c2")}
	})
	h.signalAfter(time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	in := h.sessions[1]
	if !slices.Contains(in.Findings, "unit fails: FAIL: TestLogin") {
		t.Fatalf("second session findings = %v, want the red head's findings carried", in.Findings)
	}
	if len(h.merges) != 1 || h.merges[0] == "9 c1 sebastian" {
		t.Fatalf("merges = %v, want none at the red head and one at the fixed one", h.merges)
	}
}

// Red checks cancel the review beside them, whose stub runs on into the next
// head's review: under -race this fails if the rig's stubs share its state
// with no lock.
func TestACanceledReviewsStubSharesTheRigSafely(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.checksResults = []activityio.ChecksResult{{State: activityio.ChecksFailure, Findings: []string{"unit fails"}}, {State: activityio.ChecksSuccess}}
		h.sessionResults = []activityio.SessionResult{pushed("s1", "c1"), pushed("s2", "c2")}
		h.duringReview = func(head string) {
			if head == "c1" {
				time.Sleep(50 * time.Millisecond)
			}
		}
	})
	h.signalAfter(time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
}
