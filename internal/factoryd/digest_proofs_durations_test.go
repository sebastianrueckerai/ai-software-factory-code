package factoryd_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
)

// A criteria gate's line that timed its proofs' run says how long its pod
// took to start and how long the proofs ran; one that ran no proofs says
// nothing of it.
func TestTheDigestLineOfTheCriteriaGateSaysHowLongItsPodAndProofsTook(t *testing.T) {
	const proofs = `"proofs":[{"id":"a","kind":"test","met":true}]`
	for _, tc := range []struct{ line, want string }{
		{`{"step":"gate_criteria","commit":"abcdef1234",` + proofs + `,"pod_start_s":90,"proofs_s":40}`, "at abcdef1: 1 met, 0 unmet (pod started in 1m30s, proofs ran 40s)"},
		{`{"step":"gate_criteria","commit":"abcdef1234",` + proofs + `}`, "at abcdef1: 1 met, 0 unmet"},
	} {
		steps, _ := factoryd.LineSteps(&redact.Scrubber{}, []byte(tc.line))
		if len(steps) != 1 || steps[0].Outcome != tc.want {
			t.Errorf("steps of %s = %+v; want the outcome %q", tc.line, steps, tc.want)
		}
	}
}
