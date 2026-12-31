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

// The digest of a card says which stage sent it back to a session and why;
// findings that went to the card, or came of a session, are no such line.
func TestTheDigestSaysWhatSentACardBack(t *testing.T) {
	for line, want := range map[string]string{
		`{"step":"stage_findings","stage":"policy","to":"agent","findings":["x_test.go:3 removes TestGone"]}`: "policy: x_test.go:3 removes TestGone",
		`{"step":"stage_findings","stage":"policy","to":"card","findings":["x_test.go:3 removes TestGone"]}`:  "",
		`{"step":"stage_findings","stage":"session","to":"agent","findings":["no push"]}`:                     "",
	} {
		steps, _ := factoryd.LineSteps(&redact.Scrubber{}, []byte(line))
		switch {
		case want == "" && len(steps) != 0:
			t.Errorf("%s: steps %+v, want none", line, steps)
		case want != "" && (len(steps) != 1 || steps[0].Kind != "sent_back" || steps[0].Outcome != want):
			t.Errorf("%s: steps %+v, want one sent_back %q", line, steps, want)
		}
	}
}
