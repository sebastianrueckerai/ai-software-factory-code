package taskflow_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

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
