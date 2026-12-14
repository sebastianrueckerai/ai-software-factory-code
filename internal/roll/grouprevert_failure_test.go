package roll_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A group revert's agent card has a session cap of its own; any other card has the policy's.
func TestAGroupRevertCardHasASessionCapOfItsOwn(t *testing.T) {
	if got := factoryd.SessionCap(kernel.Task{Source: kernel.SourceGroupRevert}, 5); got != 2 {
		t.Errorf("cap of a group revert's card = %d, want 2", got)
	}
	if got := factoryd.SessionCap(kernel.Task{Source: "webhook"}, 5); got != 5 {
		t.Errorf("cap of another card = %d, want the policy's 5", got)
	}
}
