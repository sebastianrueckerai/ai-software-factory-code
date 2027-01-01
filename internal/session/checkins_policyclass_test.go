package session_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// A check-in that hands a card up for a change that needs a human's approval
// is held to the policy: the change must touch a path of a class the policy
// reserves for a human, else the kind is refused once and the model names
// another.
func TestAHandUpForAHumansApprovalNeedsAPathThePolicyReserves(t *testing.T) {
	const kind = `{"decision":"hand_up","reason_kind":"%s","reason":"Only a human may act on this."}`
	for _, tc := range []struct {
		name, paths, tool string
		refusal           string
	}{
		{"a workflow file", ".forgejo/workflows/ci.yml", "", ""},
		{"a path of this repository's own rule", "reserved/a.go", "", ""},
		{"a path of a rule for the other repositories", "elsewhere/a.go", "", "touches no path of a class the policy reserves for a human"},
		{"a migration", "internal/x/migrations/001_a.sql", "", "touches no path of a class the policy reserves for a human"},
		{"a change of an ordinary class", "internal/console/x.go", "", "touches no path of a class the policy reserves for a human"},
		{"a change code cannot read", "", "the clone holds no main", "could not be checked: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			checkinTask(t, w)
			w.worker.OnTool(func(name string, _ map[string]any) (int, string) {
				if tc.tool != "" {
					return http.StatusBadRequest, tc.tool
				}
				return http.StatusOK, `{"output":"` + strings.ReplaceAll(tc.paths, "\n", `\n`) + `","cut":false}`
			})
			script := &checkScript{answers: []checkinAnswer{
				answerText(fmt.Sprintf(kind, sessionfacts.CheckPolicyClass)), answerText(fmt.Sprintf(kind, sessionfacts.CheckGoalConflict))}}
			script.start(w)
			res, err := w.run(activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
				CheckInAsk: &gateresults.CheckInAsk{Moment: sessionfacts.CheckInDead, Stop: "wall clock"}})
			if err != nil {
				t.Fatalf("RunSession: %v", err)
			}
			ck := res.CheckIn
			if tc.refusal == "" {
				if script.taken() != 1 || ck.ReasonKind != sessionfacts.CheckPolicyClass {
					t.Fatalf("kind %q after %d calls, want the kind kept after one", ck.ReasonKind, script.taken())
				}
				return
			}
			if script.taken() != 2 || ck.ReasonKind != sessionfacts.CheckGoalConflict || !strings.Contains(script.text(1), tc.refusal) {
				t.Fatalf("kind %q after %d calls, repair input %q; want one repair round naming %q", ck.ReasonKind, script.taken(), script.text(1), tc.refusal)
			}
		})
	}
}
