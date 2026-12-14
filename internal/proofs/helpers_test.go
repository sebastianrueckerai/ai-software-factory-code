package proofs_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func gz(t *testing.T, s string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write([]byte(s)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// junit is a JUnit report of the test cases.
func junit(cases string) string {
	return `<testsuites><testsuite name="p">` + cases + `</testsuite></testsuites>`
}

func passedRun(t *testing.T, id, name string) harness.ProofRun {
	return harness.ProofRun{ID: id, Started: true, Report: gz(t, junit(`<testcase name="`+name+`"></testcase>`))}
}

func failedRun(t *testing.T, id, name, message string) harness.ProofRun {
	return harness.ProofRun{ID: id, Started: true, Exit: 1, Report: gz(t, junit(`<testcase name="`+name+`"><failure message="Failed">`+message+`</failure></testcase>`))}
}

// proofLines is what a proofs pod prints: one line per run, then the
// closing line.
func proofLines(runs ...harness.ProofRun) string {
	var lines []string
	for _, run := range runs {
		b, _ := json.Marshal(harness.WorkerEnvelope{Type: "proof", Proof: &run})
		lines = append(lines, string(b))
	}
	b, _ := json.Marshal(harness.WorkerEnvelope{Type: "proofs", Proofs: &harness.Proofs{}})
	return strings.Join(append(lines, string(b)), "\n") + "\n"
}

// plan1 holds the plan the cards of a rig belong to.
const plan1 = "plan1"

// seedPlan files plan p with its rows under the plan task plan1.
func (r *rig) seedPlan(p factoryd.Plan, rows ...factoryd.PlanProof) {
	r.t.Helper()
	ctx := context.Background()
	if err := r.pg.CreateTask(ctx, kernel.Task{ID: plan1, Kind: "agent", Track: policy.TrackPlan, Status: "running", Repository: r.repo}); err != nil {
		r.t.Fatal(err)
	}
	b, err := json.Marshal(p)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.pg.AddPlanRevision(ctx, plan1, b, "sha1"); err != nil {
		r.t.Fatal(err)
	}
	if len(rows) > 0 {
		if _, err := r.pg.PutPlanProofs(ctx, plan1, 1, rows); err != nil {
			r.t.Fatal(err)
		}
	}
}

// card creates the card of plan1 with key, the rig's task.
func (r *rig) card(key string) {
	r.t.Helper()
	ctx := context.Background()
	if err := r.pg.CreateTask(ctx, kernel.Task{ID: "c-" + r.task, Kind: "agent", Track: "direct", Status: "running", Repository: r.repo,
		Source: factoryd.SourcePlan, Parent: plan1, PlanKey: key, Objective: "card", BudgetEUR: 5}); err != nil {
		r.t.Fatal(err)
	}
}
