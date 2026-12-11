package gates_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
)

// A judgement or human criterion's proof writes an artifact, which the gate stores for the console: one model call
// judges a judgement criterion's, the human settles a human one. A proof that wrote none has no verdict and opens.

// One model call judges a judgement criterion's artifact: the artifact is stored on the integration card, the verdict is
// its row, and an unmet one is a finding for the builder.
func TestAJudgementProofsArtifactIsStoredAndJudgedByOneModelCall(t *testing.T) {
	for name, tc := range map[string]struct {
		answer  string
		verdict string
		finding bool
	}{
		"met":   {`{"verdict":"met","reason":"the page names every size"}`, "met", false},
		"unmet": {`{"verdict":"unmet","reason":"the page hides the sizes"}`, "unmet", true},
	} {
		t.Run(name, func(t *testing.T) {
			pp := storedCriterion(1, "reads_calm")
			pp.Artifact = "calm.txt"
			r := newGateRig(t, gateRigCriteria(factoryd.PlanCriterion{ID: "reads_calm", Kind: factoryd.CriterionJudgement, Claim: "The sizes page reads calm", Inputs: "the sizes page", Prompt: "Calm?"}), pp)
			r.gateway.answer(tc.answer)
			r.cluster.script(proofsRuns(proofLog(harness.ProofRun{ID: "reads_calm", Started: true, Artifacts: map[string][]byte{"calm.txt": []byte("sizes: S M L")}})))
			res, err := r.gate()
			if err != nil {
				t.Fatal(err)
			}
			if calls := r.gateway.asked(); len(calls) != 1 || !strings.Contains(calls[0].user, "sizes: S M L") {
				t.Fatalf("model calls = %+v, want one over the artifact", calls)
			}
			var judgement []factoryd.CriterionVerdict
			for _, v := range r.verdicts("t1") {
				if v.Source == factoryd.CriteriaSourceJudgement {
					judgement = append(judgement, v)
				}
			}
			if len(judgement) != 1 || judgement[0].Verdict != tc.verdict || !strings.HasPrefix(judgement[0].Evidence, "the page ") {
				t.Fatalf("judgement rows = %+v, want one %s", judgement, tc.verdict)
			}
			if got := len(res.Findings) == 1 && strings.Contains(res.Findings[0], "the judgement over calm.txt at "+r.head[:7]+" is unmet"); got != tc.finding {
				t.Fatalf("findings = %q, want an unmet finding %v", res.Findings, tc.finding)
			}
			b, err := r.objects.Get(t.Context(), factoryd.ArtifactKey("t1", "reads_calm"))
			if err != nil || !strings.Contains(string(b), "sizes: S M L") {
				t.Fatalf("stored artifact = %q, %v", b, err)
			}
		})
	}
}
