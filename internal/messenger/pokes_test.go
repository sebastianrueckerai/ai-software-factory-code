package messenger_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
)

// A filing whose row carries the inbox's words, as the architect's plan
// does, tells the human those words; one with none and no agent's decision
// tells nothing.
func TestAFilingWithItsOwnWordsPokesWithThem(t *testing.T) {
	line := "The architect started a change of the architecture: The console reads through the board part."
	card := kernel.Task{ID: "t-plan", Repository: "sf/code", IssueNumber: 7, Objective: "Architecture: The console reads through the board part"}
	m, ok := messenger.PokeOf(kernel.Event{Kind: kernel.EventCardFiled, TaskID: card.ID, Detail: map[string]any{"poke": line}}, card, kernel.Task{})
	if !ok || m.Content != line || m.Kind != messenger.MessagePoke {
		t.Errorf("poke %+v, %v, want %q", m, ok, line)
	}
	if m, ok := messenger.PokeOf(kernel.Event{Kind: kernel.EventCardFiled, TaskID: card.ID, Detail: map[string]any{}}, card, kernel.Task{}); ok {
		t.Errorf("a filing with no words and no agent pokes %+v", m)
	}
}
