package gates_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// g5proofsOf is the line's proofs of the gate_criteria step as maps.
func (g *gateRig) g5proofsOf() []map[string]any {
	g.t.Helper()
	var out []map[string]any
	for _, p := range g.timelineStep("gate_criteria")["proofs"].([]any) {
		out = append(out, p.(map[string]any))
	}
	return out
}

func TestAnOpenProofRunsFromTheTreeAtTheHead(t *testing.T) {
	const absent = "criterion group_open: its open proof is not at acceptance/group_open_test.go in "
	plan := gateRigCriteria(g5BlindPlan().Criteria[1])
	rows := g5BlindRows()[1:2]

	t.Run("a path with no file there makes no run and the finding names the path", func(t *testing.T) {
		r := newGateRig(t, plan, rows...)
		res, err := r.gate()
		line := absent + r.head[:7]
		want := line + ": commit the test below there.\nTestGroupOpen in ./acceptance:\n```\npackage acceptance // group_open v1\n```"
		if err != nil || !slices.Equal(res.Findings, []string{want}) || len(r.cluster.created()) != 0 {
			t.Fatalf("result = %+v, %v, pods %v; want no pod and the finding\n%s", res, err, r.cluster.created(), want)
		}
		if c := r.comments(); len(c) != 1 || !strings.Contains(c[0], "0 of 1 criteria met") || !strings.Contains(c[0], line+"\n") || strings.Contains(c[0], "package acceptance") {
			t.Fatalf("comments = %q, want the line alone", c)
		}
		wantRow := gateresults.CriterionVerdict{Criterion: "group_open", Verdict: "unmet", Evidence: "open: " + line, Kind: plans.CriterionTest,
			Source: factoryd.CriteriaSourceGate, DecidedBy: kernel.FactoryDecider}
		if got := r.verdicts("t1"); !slices.Equal(got, []gateresults.CriterionVerdict{wantRow}) {
			t.Fatalf("rows = %+v, want %+v", got, wantRow)
		}
		if p := r.g5proofsOf(); len(p) != 1 || p[0]["state"] != "open" || p[0]["outcome"] != "" || p[0]["path"] != "acceptance/group_open_test.go" {
			t.Fatalf("the line's proofs = %v; want group_open open with no outcome", p)
		}
	})

	t.Run("a file there runs and a red run is a finding without an opening", func(t *testing.T) {
		r := newGateRig(t, plan, rows...)
		r.g5commit(map[string]string{"acceptance/group_open_test.go": "package acceptance // group_open v1"})
		r.cluster.script(podRuns(proofLog(harness.ProofRun{ID: "group_open", Started: true, Exit: 1,
			Report: proofGzip(t, proofJunit(`<testcase name="TestGroupOpen"><failure message="Failed">--- FAIL: TestGroupOpen (0.00s)</failure></testcase>`))})))
		res, err := r.gate()
		if want := []string{"criterion group_open: TestGroupOpen in ./acceptance failed: Failed --- FAIL: TestGroupOpen (0.00s)"}; err != nil || !slices.Equal(res.Findings, want) {
			t.Fatalf("result = %+v, %v; want the findings %q", res, err, want)
		}
		if p := r.g5proofsOf(); len(p) != 1 || p[0]["changed"] != nil || p[0]["outcome"] != "failed" {
			t.Fatalf("the line's proofs = %v; want group_open failed, not changed", p)
		}
		if n := len(r.g5ProofOpened("t1")) + len(r.g5ProofOpened(gateRigPlan)); n != 0 {
			t.Fatalf("%d proof_opened events, want none", n)
		}
	})

	t.Run("a file past Forgejo's answer bound runs as changed", func(t *testing.T) {
		r := newGateRig(t, plan, rows...)
		r.g5commit(map[string]string{"acceptance/group_open_test.go": strings.Repeat("a", 1<<20+1)})
		r.cluster.script(podRuns(proofLog(passCriterion(t, "group_open", "TestGroupOpen"))))
		res, err := r.gate()
		if err != nil || len(res.Findings) != 0 || len(r.worker.lists) != 1 {
			t.Fatalf("result = %+v, %v, posts %d; want it run and met", res, err, len(r.worker.lists))
		}
		if p := r.g5proofsOf(); len(p) != 1 || p[0]["changed"] != true || p[0]["met"] != true {
			t.Fatalf("the line's proofs = %v; want group_open met and changed", p)
		}
	})

	t.Run("a changed file records its stored code's content and the head's", func(t *testing.T) {
		r := newGateRig(t, plan, rows...)
		r.g5commit(map[string]string{"acceptance/group_open_test.go": "package acceptance // group_open v2"})
		r.cluster.script(podRuns(proofLog(passCriterion(t, "group_open", "TestGroupOpen"))))
		if _, err := r.gate(); err != nil {
			t.Fatal(err)
		}
		// the first 12 hex of the sha256 of v1, the stored code, and of v2, the head's file
		if p := r.g5proofsOf(); len(p) != 1 || p[0]["changed"] != true || p[0]["contents"] != "ebb2d07f6dd8..ce47b90eaa71" {
			t.Fatalf("the line's proofs = %v; want group_open changed with contents ebb2d07f6dd8..ce47b90eaa71", p)
		}
	})
}
