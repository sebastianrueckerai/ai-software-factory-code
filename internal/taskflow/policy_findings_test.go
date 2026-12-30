package taskflow_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/stretchr/testify/mock"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// What the policy gate finds in a change goes back to the agent and is
// recorded as the policy stage's: the next green checks row, which comes
// before the policy gate runs again, does not settle it.
func TestTheRecordNamesThePolicyStageForWhatItsGateFound(t *testing.T) {
	const skipped = "a_test.go: the change skips TestA"
	h := newRig(t, func(h *rig) {
		h.policyGate.Cheats = []string{skipped}
		h.sessionResults = []activityio.SessionResult{pushed("s1", "c1"), pushed("s2", "c2")}
		h.duringSession = map[int]func(){2: func() { h.policyGate = gateresults.PolicyGate{} }}
	})
	var got []map[string]any
	h.env.OnActivity(stepnames.ActivityRecordStep, mock.Anything, "t1", mock.Anything, mock.Anything).Return(
		func(_ context.Context, _, step string, detail map[string]any) error {
			if step == "stage_findings" {
				got = append(got, detail)
			}
			return nil
		})
	h.runLoose()
	if len(h.sessions) < 2 || !reflect.DeepEqual(h.sessions[1].Findings, []string{skipped}) {
		t.Fatalf("sessions = %+v, want the second to get %q", h.sessions, skipped)
	}
	if len(got) != 1 || got[0]["stage"] != "policy" || got[0]["to"] != "agent" || !reflect.DeepEqual(got[0]["findings"], []any{skipped}) {
		t.Fatalf("stage_findings = %v, want one of the stage policy to the agent", got)
	}
}
