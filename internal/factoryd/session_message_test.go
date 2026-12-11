package factoryd

import "testing"

// sessionMessage is the one composer of a writer's message into a running
// session: it names the speaker, and the project agent's names the project
// agent, never a writer.
func TestSessionMessage(t *testing.T) {
	if got := sessionMessage("Ann", "carry on"); got != "A message from Ann, a writer of this project: carry on" {
		t.Fatalf("a writer's message = %q, want it named as the writer's", got)
	}
	if got := sessionMessage(ChatUser, "rebase first"); got != "A message from the project agent: rebase first" {
		t.Fatalf("the project agent's message = %q, want it named as the project agent's", got)
	}
}
