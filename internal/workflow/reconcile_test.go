package workflow_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// A healed run rebuilds where the card stands from stored rows: the open
// pull request is adopted with its head, the branch head of a card with
// none, and the human answers with their dates.
func TestReconcileRebuildsWhereTheCardStands(t *testing.T) {
	g := newCardWorld(t, func(task *kernel.Task) { task.Status = "in-review" })
	// the card's open pull request on the forge, with the fork's head
	fork := g.fj.AddRepo("factory-agent/app", map[string]string{"README.md": "# the fork\n"})
	fork.Collaborators[g.fj.BotUser] = "write"
	sha := g.fj.Commit("factory-agent/app", "factory/t1900", "the card's work", map[string]string{"app/app.go": "package app\n"})
	pr := g.fj.AddPull("sf/app", "factory-agent/app", "factory/t1900", "main", "factory-agent", "the card's pull request")

	var st activityio.RunState
	env := g.actEnv()
	actOut(t, env, stepnames.ActivityReconcile, &st, cardID)
	if st.PR.Number != pr.Number {
		t.Fatalf("reconciled pull request = %d, want the open one %d", st.PR.Number, pr.Number)
	}
	if st.Head != sha {
		t.Fatalf("reconciled head = %q, want the fork's head %s", st.Head, sha)
	}
}
