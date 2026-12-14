package gates_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// g5Invariant is the invariant criterion of the whole suite.
var g5Invariant = factoryd.PlanCriterion{ID: "all_green", Kind: factoryd.CriterionInvariant, Suite: "./..."}

// g5invariantRow is card t1's gate row of the invariant criterion.
func (g *gateRig) g5invariantRow() (factoryd.CriterionVerdict, bool) {
	for _, v := range g.verdicts("t1") {
		if v.Criterion == "all_green" && v.Source == factoryd.CriteriaSourceGate {
			return v, true
		}
	}
	return factoryd.CriterionVerdict{}, false
}

func TestAnInvariantMakesNoPodRunAndFollowsTheGreenChecksOfTheHeadRead(t *testing.T) {
	for name, tc := range map[string]struct {
		checked bool
	}{"the head's own checks": {false}, "the checked head's checks": {true}} {
		t.Run(name, func(t *testing.T) {
			r := newGateRig(t, gateRigCriteria(g5Invariant, g5BlindPlan().Criteria[0]), g5BlindRows()[0])
			read := r.head
			checked := ""
			if tc.checked {
				read = r.fj.Commit(repoFull, "other", "another head", map[string]string{"y.go": "package y\n"})
				checked = read
			}
			r.fj.AddStatus(repoFull, read, "pr / check", "success")
			r.cluster.script(proofsRuns(proofLog(harness.ProofRun{ID: "size_bound", Started: true, Report: proofGzip(t, proofJunit(`<testcase name="TestSizeBound"></testcase>`))})))
			res, err := run[factoryd.CriteriaResult](t, r.rig, factoryd.ActivityGateCriteria, r.task, r.pr, r.head, checked)
			if err != nil {
				t.Fatal(err)
			}
			var list []harness.Proof
			if err := json.Unmarshal([]byte(r.worker.lists[0]), &list); err != nil || len(list) != 1 || list[0].ID != "size_bound" {
				t.Fatalf("list = %s (%v), want the test proof alone", r.worker.lists[0], err)
			}
			row, ok := r.g5invariantRow()
			want := "criterion all_green: the required checks passed on " + read[:8]
			if !ok || row.Verdict != "met" || row.Evidence != want || len(res.Findings) != 0 || len(res.Card) != 0 {
				t.Fatalf("row = %+v (%v), result = %+v; want met on %q", row, ok, res, want)
			}
		})
	}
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

func TestAnInvariantWithChecksStillRunningHoldsNoRowAndIsACardLine(t *testing.T) {
	r := newGateRig(t, gateRigCriteria(g5Invariant))
	if err := r.pg.PutCriteriaVerdicts(t.Context(), "t1", factoryd.CriteriaSourceGate, kernel.FactoryDecider,
		[]factoryd.CriterionVerdict{{Criterion: "all_green", Verdict: "met", Evidence: "the required checks passed on 0ldhead0", Kind: factoryd.CriterionInvariant}}); err != nil {
		t.Fatal(err)
	}
	r.fj.AddStatus(repoFull, r.head, "pr / check", "pending")
	res, err := r.gate()
	if err != nil {
		t.Fatal(err)
	}
	if row, ok := r.g5invariantRow(); ok {
		t.Fatalf("row = %+v, want none", row)
	}
	line := "criterion all_green: the required checks are still running on " + r.head[:8]
	if !slices.Equal(res.Card, []string{line}) || len(res.Findings) != 0 {
		t.Fatalf("result = %+v, want the card line %q alone", res, line)
	}
	if c := r.comments(); !res.Pending || len(c) != 1 || !strings.Contains(c[0], line) {
		t.Fatalf("pending %v, comments %q; want Pending and the line in the comment", res.Pending, c)
	}
}
