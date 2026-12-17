package workflow_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// A coding card runs sessions until its work verifies: the first session
// runs from the base on the start rung, its push opens pull request 9 once,
// the human's approval merges it, and the card ends done.
func TestACardEndsDoneWhenItsWorkVerifiesAndMerges(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.sessionResults = []activityio.SessionResult{pushed("s1", "c1")}
	})
	h.signalAfter(time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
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
