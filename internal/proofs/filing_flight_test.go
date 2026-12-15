package proofs_test

import (
	"strings"
	"testing"
)

// The prover's session gets its guide: the spec, one line per criterion
// and hold-out, and the foundation's contracts, and no judgement prompt.
func TestTheProversSessionIsHandedTheCriteriaAndTheFoundation(t *testing.T) {
	r := newRig(t, false)
	r.filingSeed()
	s := r.filingSession()
	defer s.end()
	guide := r.podEnv(r.cluster.created()[0])["REPORT_GUIDE"]
	if !strings.HasPrefix(guide, "Spec: ") || strings.HasSuffix(guide, "\n") {
		t.Fatalf("guide = %q", guide)
	}
	for _, want := range []string{
		"Spec: Sizes over the bound are refused, and every key turn is logged.\nGlossary:\n- bound: the largest size a request may name\n",
		"- size_bound (test): claim of size_bound. Inputs: inputs of size_bound. Expected: expected of size_bound.\n",
		"- reads_calm (judgement): reads calm. The artifact shows: the page. Write it to $CHECK_ARTIFACTS/reads_calm.<ext>.\n",
		"- pages_ok (human): pages look right. The artifact shows: a screenshot of each page. Write it to $CHECK_ARTIFACTS/pages_ok.<ext>.\n",
		"- key_log (hold-out, kind test): Every key turn lands in the log. Inputs: three turns of key 7. Expected: three log rows.\n",
		"The foundation card base is on main. Its brief named the contracts every card builds on; read them there:\nLay out internal/server.New, ",
	} {
		if !strings.Contains(guide, want) {
			t.Errorf("guide lacks %q:\n%s", want, guide)
		}
	}
	for _, leak := range []string{"all_green", "Does the page read calm", "file_proofs"} {
		if strings.Contains(guide, leak) {
			t.Errorf("guide holds %q", leak)
		}
	}
}
