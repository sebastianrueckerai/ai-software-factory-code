package workflow_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func queueStages() []policy.Stage {
	return []policy.Stage{
		{Name: "screening", OnFindings: "human", Enabled: true, When: "outsider"},
		{Name: "policy", OnFindings: "fail", Enabled: true},
		{Name: "migration", OnFindings: "human", Enabled: true},
		{Name: "reproduction", OnFindings: "agent", Enabled: true},
		{Name: "checks", OnFindings: "agent", Enabled: true},
		{Name: "review", OnFindings: "agent", Enabled: true},
		{Name: "approval", OnFindings: "human", Enabled: true},
		{Name: "merge", OnFindings: "human", Enabled: true},
	}
}

func queueConfig() *factoryd.TaskConfig {
	return &factoryd.TaskConfig{Process: "maintenance", Track: policy.TrackDirect, Class: policy.ClassCoder,
		Session: policy.SessionCode, Stages: queueStages(), Queue: policy.QueueProject}
}

// One card of a project holds the merge queue's turn: it enters the queue
// before its checks, leaves it when its approval waits for a human, and
// takes its turn again before the merge.
func TestAQueuedCardLeavesTheQueueForItsApprovalAndTakesItsTurnAgain(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.taskCfg = queueConfig()
	})
	h.signalAfter(2*time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if h.enterQueue != 2 {
		t.Fatalf("queue entries = %d, want the first and the turn before the merge", h.enterQueue)
	}
	// the card leaves for the approval wait and its turn ends at the merge
	if len(h.leaves) != 2 || h.leaves[0] != "the approval waits for a human" ||
		h.leaves[1] != "pull request merged by factory-merge after sebastian's approval" {
		t.Fatalf("queue leaves = %v, want the approval's leave and the turn's end at the merge", h.leaves)
	}
	if len(h.merges) != 1 {
		t.Fatalf("merges = %v, want the merge at the turn the card holds", h.merges)
	}
}

// A head the merge refuses red is re-staged at most three turns, then the
// card leaves the queue with its ask.
func TestARedHeadLeavesTheQueueAfterItsRestages(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.taskCfg = queueConfig()
		h.checksResults = []factoryd.ChecksResult{
			{State: factoryd.ChecksSuccess},
			{State: factoryd.ChecksFailure, Findings: []string{"the unit check fails on the rerun"}},
			{State: factoryd.ChecksFailure, Findings: []string{"the unit check fails on the rerun"}},
			{State: factoryd.ChecksFailure, Findings: []string{"the unit check fails on the rerun"}},
			{State: factoryd.ChecksSuccess},
			{State: factoryd.ChecksSuccess},
		}
		h.mergeResults = []factoryd.MergeResult{
			{RedHead: true, Refusal: "the checks are red on the head"},
			{Merged: true},
		}
	})
	// the answer to the queue's ask is the human's comment on the card
	// the approval stands after the red refusal: another press merges
	h.signalAfter(3*time.Hour, factoryd.SignalHumanComment, factoryd.TaskSignal{Author: "sebastian", Body: "the runner is back", Comment: 700, At: h.now()})
	h.signalAfter(4*time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	h.signalAfter(6*time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done after the re-stage", final)
	}
	if len(h.reruns) != 1 {
		t.Fatalf("empty-commit reruns = %v, want the red head re-staged once", h.reruns)
	}
	// the rerun's red checks went back to the agent
	if len(h.sessions) != 3 {
		t.Fatalf("sessions = %d, want the first session and the ones the rerun's findings bought", len(h.sessions))
	}
	if len(h.leaves) < 2 {
		t.Fatalf("queue leaves = %v, want the approval's leave and the turn's end", h.leaves)
	}
	if len(h.merges) != 2 {
		t.Fatalf("merges = %v, want the red one and the one that landed", h.merges)
	}
}
