package gates_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// g5DoorOpen is a carried test criterion: it names its suite and its test.
func g5DoorOpen() factoryd.PlanCriterion {
	return factoryd.PlanCriterion{ID: "door_open", Kind: factoryd.CriterionTest, Claim: "a door opens for its key", Inputs: "POST /doors/1/open with key 7", Expected: "200",
		Suite: "internal/doors", Name: "TestDoorOpen"}
}

// The gate runs a carried test criterion's named test from the head's tree with no proof row. Present and green it is
// met. Absent it is a builder finding. It is never held and never waits for the prover.

// The gate on main's head fetches the head it was given and writes its rows on the integration card. It comments on no pull request.
func TestTheCriteriaGateOnMainFetchesMainAndCommentsOnNoPullRequest(t *testing.T) {
	r := newGateRig(t, gateRigCriteria(g5DoorOpen()))
	r.cluster.script(proofsRuns(proofLog(harness.ProofRun{ID: "door_open", Started: true, Report: proofGzip(t, proofJunit(`<testcase name="TestDoorOpen"></testcase>`))})))
	res, err := run[factoryd.CriteriaResult](t, r.rig, factoryd.ActivityGateCriteria, r.task, int64(0), r.base, "")
	if err != nil || res.Skipped != "" || res.Escalate != "" || len(res.Findings) != 0 || len(r.cluster.created()) != 1 {
		t.Fatalf("result = %+v, %v, pods %v; want one pod and no finding", res, err, r.cluster.created())
	}
	fetch := r.g5initEnv(r.cluster.created()[0], "fetch")
	if fetch["PR_REF"] != r.base || fetch["REPO_SHA"] != r.base {
		t.Fatalf("fetch env = %v, want main's head %s fetched by itself", fetch, r.base)
	}
	want := []factoryd.CriterionVerdict{{Criterion: "door_open", Verdict: "met", Evidence: "criterion door_open: TestDoorOpen in ./internal/doors passed",
		Kind: factoryd.CriterionTest, Source: factoryd.CriteriaSourceGate, DecidedBy: kernel.FactoryDecider}}
	if rows := r.verdicts("t1"); !slices.Equal(rows, want) {
		t.Fatalf("rows = %+v, want %+v", rows, want)
	}
	if c := r.comments(); len(c) != 0 {
		t.Fatalf("comments = %q, want none", c)
	}
}
