package workflow_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// The repair card of a red main never waits for a tool: the card that would add
// it merges only on the green main the repair has to make. The ask is refused
// with the reason, no tool card is filed, and the card goes on.
func TestTheRepairCardOfARedMainWaitsForNoTool(t *testing.T) {
	g := newCardWorld(t, func(card *kernel.Task) { card.Source = kernel.SourceMainFix })
	var p activityio.ToolPark
	actOut(t, g.actEnv(), stepnames.ActivityParkForTool, &p, cardID, "ffmpeg", "cut a clip")
	var filed int
	if err := g.pg.DB().QueryRowContext(t.Context(), `SELECT count(*) FROM tasks WHERE id <> $1`, cardID).Scan(&filed); err != nil {
		t.Fatal(err)
	}
	want := "this card repairs a red main, and the card that adds a tool merges only once main is green"
	if !strings.Contains(p.Note, want) || filed != 0 || cardStatus(t, g) != "running" {
		t.Fatalf("park %+v, %d cards filed, card %s; want the refusal %q and the card at work", p, filed, cardStatus(t, g), want)
	}
}
