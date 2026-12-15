package planning_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

func TestReplanChildRefusalOfAFailedCardSaysRetryOrClose(t *testing.T) {
	x := replanWorld(t, "done", 2)
	x.closePlan("p")
	x.exec(`UPDATE tasks SET status = 'failed', finished_at = now() WHERE id = 'c'`)
	want := "Plan #1 is closed, so this card's work cannot go back to its planner: retry the card on the board, or close it."
	if got := x.child("c", "w"); got != (factoryd.ReplanChildResult{Refused: want}) {
		t.Fatalf("answer %+v, want the refusal %q", got, want)
	}
}
