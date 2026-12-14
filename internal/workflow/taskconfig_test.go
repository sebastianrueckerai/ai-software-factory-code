package workflow_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The card's process in its pinned policy version decides its session mode
// and its agent time; an unreadable process fails the card terminally.
func TestTaskConfigReadsThePinnedProcess(t *testing.T) {
	g := newCardWorld(t, func(task *kernel.Task) { task.Process = "maintenance" })
	var tc factoryd.TaskConfig
	env := g.actEnv()
	actOut(t, env, factoryd.ActivityTaskConfig, &tc, cardID, g.v.ID)
	if tc.Session != policy.SessionCode {
		t.Fatalf("session mode = %q, want the process's code session", tc.Session)
	}
	if tc.AgentTime == 0 || tc.AgentTime > time.Hour {
		t.Fatalf("agent time = %v, want the pinned document's limit", tc.AgentTime)
	}
	if len(tc.Stages) == 0 {
		t.Fatal("stages = none, want the process's stage list")
	}
}

// A process the pinned version cannot read fails the read terminally.
func TestTaskConfigFailsOnAnUnreadableProcess(t *testing.T) {
	g := newCardWorld(t, nil)
	// the card names a process the tree has no file for
	mustExec(t, g.pg, `UPDATE tasks SET process = 'no-such-process' WHERE id = $1`, cardID)
	var tc factoryd.TaskConfig
	env := g.actEnv()
	v, err := env.ExecuteActivity(factoryd.ActivityTaskConfig, cardID, g.v.ID)
	if err == nil {
		if err := v.Get(&tc); err == nil {
			t.Fatalf("TaskConfig answered %+v, want a terminal failure", tc)
		}
	}
}
