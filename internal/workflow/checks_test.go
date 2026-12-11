package workflow_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// A red head's checks are the findings for the agent: the failed check is
// named with its log tail, and no merge is tried.
func TestARedHeadChecksAreFindingsForTheAgent(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.checksResults = []factoryd.ChecksResult{
			{State: factoryd.ChecksFailure, Findings: []string{"unit fails: FAIL: TestLogin"}},
			{State: factoryd.ChecksSuccess},
		}
		h.sessionResults = []factoryd.SessionResult{pushed("s1", "c1"), pushed("s2", "c2")}
	})
	h.signalAfter(time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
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

// The same red head is re-run once on an empty commit, never twice: the
// empty commit's head is what the next checks read.
func TestTheSameRedHeadIsRerunOnce(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.checksResults = []factoryd.ChecksResult{
			{State: factoryd.ChecksFailure, Failed: []factoryd.FailedCheck{{Name: "unit", Tail: "FAIL: TestLogin"}}},
			{State: factoryd.ChecksFailure, Failed: []factoryd.FailedCheck{{Name: "unit", Tail: "FAIL: TestLogin again"}}},
			{State: factoryd.ChecksSuccess},
			{State: factoryd.ChecksSuccess},
		}
		// the second session pushes the same head its checks failed on
		h.sessionResults = []factoryd.SessionResult{pushed("s1", "c1"), pushed("s2", "c1")}
	})
	h.signalAfter(time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.reruns) != 1 {
		t.Fatalf("empty-commit reruns = %d, want one for the same red head", len(h.reruns))
	}
}
