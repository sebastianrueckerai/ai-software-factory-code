package gates_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// g5Invariant is the invariant criterion of the whole suite.
var g5Invariant = plans.PlanCriterion{ID: "all_green", Kind: plans.CriterionInvariant, Suite: "./..."}

// g5invariantRow is card t1's gate row of the invariant criterion.
func (g *gateRig) g5invariantRow() (gateresults.CriterionVerdict, bool) {
	for _, v := range g.verdicts("t1") {
		if v.Criterion == "all_green" && v.Source == factoryd.CriteriaSourceGate {
			return v, true
		}
	}
	return gateresults.CriterionVerdict{}, false
}

func TestAnInvariantIsUnmetOnRedChecksAndTheirFindingsAreTheBuilders(t *testing.T) {
	r := newGateRig(t, gateRigCriteria(g5Invariant))
	r.fj.AddStatus(repoFull, r.head, "pr / check", "failure")
	res, err := r.gate()
	if err != nil {
		t.Fatal(err)
	}
	row, ok := r.g5invariantRow()
	if !ok || row.Verdict != "unmet" || !strings.Contains(row.Evidence, "pr / check") {
		t.Fatalf("row = %+v (%v), want unmet naming the failing check", row, ok)
	}
	if len(res.Findings) != 1 || !strings.HasPrefix(res.Findings[0], "criterion all_green: the required checks are not green on "+r.head[:8]+":\n") || !strings.Contains(res.Findings[0], "pr / check") {
		t.Fatalf("findings = %q, want one naming the criterion and the check", res.Findings)
	}
}
