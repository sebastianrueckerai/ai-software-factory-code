package ladder_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// A check-in's answer passes only within its bounds: an extend draws a whole 1 to MaxRoomSessions
// sessions and names its money, a handover names a model of the list, and no answer decides an action
// the rung is not offered, such as a merge on a gate stop.
func TestARungAnswerHoldsItsDrawModelAndOfferedActions(t *testing.T) {
	answer := func(decision, rest string) string {
		return `{"decision":"` + decision + `","verdicts":{"a1":{"verdict":"confirmed","evidence":"the log shows it"}},"note":"the review stopped on a1",` +
			`"recommendation":{"action":"` + decision + `","grounds":"a1 holds in the diff"}` + rest + `}`
	}
	for _, tc := range []struct {
		name, text string
		ok         bool
	}{
		{"an extend of one session with money", answer("extend", `,"draw":{"sessions":1,"money":true}`), true},
		{"an extend of five sessions without money", answer("extend", `,"draw":{"sessions":5,"money":false}`), true},
		{"a handover to a stronger model", answer("handover", `,"model":"stronger"`), true},
		{"an extend of no session", answer("extend", `,"draw":{"sessions":0,"money":true}`), false},
		{"an extend of six sessions", answer("extend", `,"draw":{"sessions":6,"money":true}`), false},
		{"an extend of a session and a half", answer("extend", `,"draw":{"sessions":1.5,"money":true}`), false},
		{"an extend that leaves its money out", answer("extend", `,"draw":{"sessions":1}`), false},
		{"an extend with no draw", answer("extend", ``), false},
		{"a handover to a model off the list", answer("handover", `,"model":"premium"`), false},
		{"a handover with no model", answer("handover", ``), false},
		{"a merge approval on a gate stop", answer("approve_merge", ``), false},
		{"a merge route on a gate stop", answer("route_approval", ``), false},
	} {
		_, err := factoryd.ParseRungAnswer(doorFacts(), 1, tc.text)
		if (err == nil) != tc.ok {
			t.Errorf("%s: ParseRungAnswer error %v, want ok %v", tc.name, err, tc.ok)
		}
	}
}
