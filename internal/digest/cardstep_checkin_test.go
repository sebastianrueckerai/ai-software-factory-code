package digest_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A check-in line with no record states no calls and no cost: the line does not hold them.
func TestACardStepStatesNoCallsForACheckinWithoutARecord(t *testing.T) {
	g := newDigest(t, 20, nil)
	g.line(10, "checkin", map[string]any{"round": 1, "decision": factoryd.CheckHandover, "moment": factoryd.CheckInGate,
		"verdicts": map[string]factoryd.CheckVerdict{findingA: {State: factoryd.CheckConfirmed}}})
	want := "\nmoment gate, decision handover\n- " + idA + " confirmed: " + findingA + "\n"
	if got := g.stepStep(cardID, 2); !strings.HasSuffix(got, want) {
		t.Fatalf("CardStep =\n%s\nwant it to end\n%s", got, want)
	}
}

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

// A filing's entry the timeline logs by its id alone, a criterion beside a hold-out's path, reads
// so in the detail with its result at main; an entry that names no criterion reads as one, with no
// result.
func TestACardStepShowsAProofsEntryByItsIDAlone(t *testing.T) {
	g := bareDigest(t, 60)
	g.card(func(c *kernel.Task) { c.Track, c.Status, c.PlanName = policy.TrackPlan, "done", "size-doors" })
	if _, err := g.pg.AddPlanRevision(t.Context(), cardID, mustJSON(factoryd.Plan{}), "r1"); err != nil {
		t.Fatal(err)
	}
	g.event(40, factoryd.EventProofsFiled, factoryd.FactoryDecider, map[string]any{"prover": "t-prove", "filing": 1,
		"proofs":   []map[string]any{{"criterion": "door", "outcome": "failed"}, {}, {"criterion": "holdout-4", "outcome": "missing"}},
		"refusals": []string{"file_proofs: an entry names no criterion or hold-out of this plan"}})
	d := g.digest()
	if len(d.Steps) != 2 {
		t.Fatalf("Steps = %+v, want filed and the filing", d.Steps)
	}
	if got, want := d.Steps[1].Outcome, "filing 1: 1 failed at main, 1 missing at main, 1 refused"; got != want {
		t.Fatalf("step 2 outcome = %q, want %q", got, want)
	}
	want := "prover t-prove, filing 1\ndoor failed at main\n(no criterion)\nholdout-4 missing at main\n" +
		"refused: file_proofs: an entry names no criterion or hold-out of this plan\n"
	if got := g.stepStep(cardID, 2); !strings.HasSuffix(got, "→ filing 1: 1 failed at main, 1 missing at main, 1 refused\n"+want) {
		t.Fatalf("CardStep =\n%s\nwant it to end\n%s", got, want)
	}
}
