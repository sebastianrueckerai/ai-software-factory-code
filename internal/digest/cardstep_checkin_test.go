package digest_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// A check-in whose record holds no decision was cut: its line in the digest and its step's header
// say so with the line's decision, the detail states the line's decision, and the cut stays flagged.
func TestACardStepKeepsTheLinesDecisionOverAnEmptyRecord(t *testing.T) {
	g := newDigest(t, 20, nil)
	g.line(10, "checkin", map[string]any{"round": 1, "decision": factoryd.CheckHandover, "moment": factoryd.CheckInGate,
		"record": factoryd.CheckInRecord{Moment: factoryd.CheckInGate, ToolCalls: 2}})
	want := "\n   2 +0:10   checkin gate           → cut, handover\nmoment gate, decision handover, 2 tool calls, 0.00 EUR\n"
	stepContains(t, "CardStep", g.stepStep(cardID, 2), want)
	stepContains(t, "Render", g.digest().Render(), "flags: checkin_cut(+0:10)")
}
