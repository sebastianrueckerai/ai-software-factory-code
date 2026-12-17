package taskflow_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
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

func queueConfig() *activityio.TaskConfig {
	return &activityio.TaskConfig{Process: "maintenance", Track: policy.TrackDirect, Class: policy.ClassCoder,
		Session: policy.SessionCode, Stages: queueStages(), Queue: policy.QueueProject}
}

// One card of a project holds the merge queue's turn: it enters the queue
// before its checks, leaves it when its approval waits for a human, and
// takes its turn again before the merge.
func TestAQueuedCardLeavesTheQueueForItsApprovalAndTakesItsTurnAgain(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.taskCfg = queueConfig()
	})
	h.signalAfter(2*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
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
