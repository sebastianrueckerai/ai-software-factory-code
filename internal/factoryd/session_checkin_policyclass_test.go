package factoryd

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A hand_up whose reason kind is change_needs_human_approval is checked at the call. The change
// must touch a path of a risk class reserved for a human, or the kind is refused once.
func TestPolicyClassNeedsAPathThePolicyReserves(t *testing.T) {
	risk := policy.Risk{Default: "normal", Classes: []policy.RiskClass{{Name: "normal", Outcome: policy.OutcomeAuto},
		{Name: "high", Outcome: policy.OutcomeRequiresApproval, Human: true}, {Name: "migration", Outcome: policy.OutcomeRequiresApproval, Migration: true}},
		Rules: []policy.RiskRule{{Paths: []string{"internal/policy/**"}, Class: "high"}, {Paths: []string{"migrations/**"}, Class: "migration"}}}
	r := assemble(&runnerBase{cfg: RunnerConfig{Policy: func() policy.Version { return policy.Version{Tree: policy.Tree{Document: policy.Document{Risk: risk}}} }}})
	ask := &CheckInAsk{Moment: CheckInGate, Findings: []CheckFinding{{Text: "a", Source: "review"}}}
	kind := `{"findings":[{"id":"f1","verdict":"confirmed"}],"decision":"hand_up","reason_kind":"%s","reason":"Only a human may approve a change to the policy tree."}`
	other := "Name what else only a human can act on: goal_conflict, spend_above_policy and access_factory_lacks, or answer another decision."
	for _, c := range []struct {
		name, paths, refusal string
		readErr              error
	}{
		{"a change under the policy tree", "internal/console/x.go\ninternal/policy/tree.go", "", nil},
		{"a migration", "migrations/001_x.sql", "", nil},
		{"a change of class normal", "internal/console/x.go", "`reason_kind` change_needs_human_approval: the card's change touches no path of a class the policy reserves for a human. " + other, nil},
		{"a change code cannot read", "", "`reason_kind` change_needs_human_approval could not be checked: the clone holds no main. " + other, errors.New("the clone holds no main")},
	} {
		chat := &scriptedChat{answers: []CheckinResponse{{Text: fmt.Sprintf(kind, CheckPolicyClass)}, {Text: fmt.Sprintf(kind, CheckGoalConflict)}}}
		out := r.runCheckin(context.Background(), "t-1", "checkin", ask, nil, chat, pathTools{paths: c.paths, err: c.readErr}, 12, 1.5, 1, 2000, time.Hour)
		if c.refusal == "" {
			if chat.calls != 1 || out.ReasonKind != CheckPolicyClass {
				t.Errorf("%s: kind %q after %d calls, want the kind kept after one call", c.name, out.ReasonKind, chat.calls)
			}
			continue
		}
		if chat.calls != 2 || !strings.Contains(chat.gots[1].Input, c.refusal) {
			t.Errorf("%s: after %d calls the repair round holds %q, want the refusal %q", c.name, chat.calls, chat.gots[min(chat.calls, len(chat.gots))-1].Input, c.refusal)
		}
	}
}

// pathTools answers the read of the card's changed paths.
type pathTools struct {
	paths string
	err   error
}

func (p pathTools) Tool(context.Context, string, map[string]any) (string, bool, error) {
	return p.paths, false, p.err
}
