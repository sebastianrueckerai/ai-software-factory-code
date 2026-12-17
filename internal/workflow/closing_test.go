package workflow_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

// A run restarted at closing runs no session: it finishes the card with the end its move to
// closing stored, and a card that stored none fails for the interrupted completion.
func TestARunRestartedAtClosingFinishesWithTheEndItStored(t *testing.T) {
	for name, tc := range map[string]struct {
		state activityio.RunState
		want  [2]string
	}{
		"a stored end": {activityio.RunState{Status: "closing", ClosingFinal: "done", ClosingReason: "pull request merged"},
			[2]string{"done", "pull request merged"}},
		"no stored end": {activityio.RunState{Status: "closing"},
			[2]string{"failed", "completion resumed after an interrupted run"}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newRig(t, func(h *rig) { h.state = tc.state })
			h.run()
			if len(h.sessions) != 0 || len(h.finals) != 1 || h.finals[0] != tc.want {
				t.Fatalf("sessions %d, finals %v; want no session and %v", len(h.sessions), h.finals, tc.want)
			}
		})
	}
}
