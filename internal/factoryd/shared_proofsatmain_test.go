package factoryd

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// proofsAtMainPlan is the plan the proofs at main read: the feature card
// sizes cites all_green, size_bound and group_open (size_bound twice),
// the card doors cites door, the foundation card base nothing and the
// integration card size_bound.
func proofsAtMainPlan() Plan {
	test := func(id string) PlanCriterion {
		return PlanCriterion{ID: id, Kind: CriterionTest, Claim: "claim of " + id, Inputs: "inputs of " + id, Expected: "expected of " + id}
	}
	item := func(id string) PlanItem { return PlanItem{Criterion: id, Text: "the item of " + id} }
	return Plan{Summary: "s",
		Criteria: []PlanCriterion{test("size_bound"), test("group_open"), test("door"), {ID: "all_green", Kind: CriterionInvariant, Suite: "./..."}},
		Cards: []PlanCard{
			{Key: "base", Role: RoleFoundation, Acceptance: []PlanItem{{Text: "the contracts compile"}}},
			{Key: "sizes", Role: RoleFeature, Acceptance: []PlanItem{item("all_green"), item("size_bound"), item("group_open"), item("size_bound")}},
			{Key: "doors", Role: RoleFeature, Acceptance: []PlanItem{item("door")}},
			{Key: "integ", Role: RoleIntegration, Acceptance: []PlanItem{item("size_bound")}},
		}}
}

// proofsAtMainRows are its rows: size_bound stored, door stored, no row
// for group_open, and the hold-out key_log stored.
func proofsAtMainRows() []PlanProof {
	return []PlanProof{
		{Idx: 1, Origin: ProofOriginCriterion, Criterion: "size_bound", ID: "size_bound", State: ProofStored, Suite: "proofs/size_bound", Name: "TestSizeBound",
			Path: "proofs/size_bound/size_bound_test.go", Code: sizeBoundCode},
		{Idx: 2, Origin: ProofOriginCriterion, Criterion: "door", ID: "door", State: ProofStored, Suite: "proofs/door", Name: "TestDoor",
			Path: "proofs/door/door_test.go", Code: "package door"},
		{Idx: 3, Origin: ProofOriginHoldout, ID: "key_log", Claim: "Every key turn lands in the log", Inputs: "three turns of key 7", Expected: "three log rows",
			State: ProofStored, Suite: "proofs/key_log", Name: "TestKeyLog", Path: "proofs/key_log/key_log_test.go", Code: "package key_log"},
	}
}

// proofsAtMainRig is card t1 of key under plan1, whose plan is p and
// whose rows are rows, with main at 29b0d33aa.
type proofsAtMainRig struct {
	r       *Runner
	hub     *forgejoHub
	store   *fakeStore
	kube    *fakeKube
	objects *fakeObjectStore
	worker  *fakeWorkerEndpoint
}

func newProofsAtMainRig(t *testing.T, key string, p Plan, rows []PlanProof) *proofsAtMainRig {
	t.Helper()
	task := gateTask
	task.Status, task.PRNumber = "running", 0
	task.Source, task.Parent, task.PlanKey = SourcePlan, "plan1", key
	g := &proofsAtMainRig{kube: newFakeKube(), objects: &fakeObjectStore{}}
	g.r, g.hub, g.store = newTestRunner(t, task, g.kube, g.objects)
	g.hub.mainHead = "29b0d33aa"
	g.worker = proofsWorker(t, g.r)
	g.store.tasks["plan1"] = Task{ID: "plan1", Status: "running", Repository: "sf/repo", Kind: "agent", Track: policy.TrackPlan}
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.store.AddPlanRevision(context.Background(), "plan1", b, "sha1"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.store.PutPlanProofs(context.Background(), "plan1", 1, rows); err != nil {
		t.Fatal(err)
	}
	return g
}

// run runs ProofsAtMain on t1 while its proofs pod prints body, if one
// starts.
func (g *proofsAtMainRig) run(t *testing.T, body ...string) (ProofsAtMain, error) {
	t.Helper()
	done := make(chan struct{})
	var res ProofsAtMain
	var err error
	go func() {
		defer close(done)
		val, e := execActivity(t, g.r, ActivityProofsAtMain, "t1")
		if err = e; err == nil {
			err = val.Get(&res)
		}
	}()
	scriptReproPods(g.kube, body...)
	<-done
	return res, err
}

// list is the one list the proofs pod was handed.
func (g *proofsAtMainRig) list(t *testing.T) []harness.Proof {
	t.Helper()
	var list []harness.Proof
	if len(g.worker.lists) != 1 || json.Unmarshal([]byte(g.worker.lists[0]), &list) != nil {
		t.Fatalf("posted lists = %q, want one", g.worker.lists)
	}
	return list
}

func passedRun(t *testing.T, id, name string) harness.ProofRun {
	return harness.ProofRun{ID: id, Started: true, Report: junitGz(t, wrap(`<testcase name="`+name+`"></testcase>`))}
}
