package console

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// Every birth kind the factory writes has its inbox rule, every rule
// names a birth kind, and every note that wakes the agent is not for the
// human.
func TestEveryBirthKindHasAnInboxRule(t *testing.T) {
	for _, birth := range factoryd.BirthKinds() {
		k, ok := inboxKinds[birth]
		if !ok || k.Render == nil {
			t.Errorf("the inbox has no rule for the birth kind %q", birth)
		}
	}
	for birth := range inboxKinds {
		if !slices.Contains(factoryd.BirthKinds(), birth) {
			t.Errorf("the inbox has a rule for %q, which BirthKinds lacks", birth)
		}
	}
	for _, wake := range []string{factoryd.WakeAsk, kernel.EventCaseClimbed, factoryd.WakeCard, factoryd.WakeTimer, factoryd.WakeRefill} {
		if inboxKinds[wake].ForHuman {
			t.Errorf("the note %q shows to the human in full", wake)
		}
	}
}
