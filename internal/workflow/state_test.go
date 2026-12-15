package workflow_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func cardStatus(t *testing.T, g *workflowWorld) string {
	t.Helper()
	return mustQuery[string](t, g.pg, `SELECT status FROM tasks WHERE id = $1`, func(err any) error {
		if err == nil {
			return nil
		}
		return err.(error)
	}, cardID)
}

// A card whose end is stored refuses any further move: the move fails the
// activity terminally and the row keeps its end.
func TestSetStateRefusesAFinishingCard(t *testing.T) {
	g := newCardWorld(t, func(task *kernel.Task) { task.Status = "done" })
	env := g.actEnv()
	if _, err := env.ExecuteActivity(factoryd.ActivitySetState, cardID, "in-review"); err == nil {
		t.Fatal("SetState on a finished card answered nil, want a terminal refusal")
	}
	if status := cardStatus(t, g); status != "done" {
		t.Fatalf("status = %q, want the end kept", status)
	}
}
