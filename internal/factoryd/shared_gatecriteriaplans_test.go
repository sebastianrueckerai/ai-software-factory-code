package factoryd

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// Criteria plan helpers of other parts tests, moved unchanged from the deleted gates_criteria_test.go.
// blindPlan is the blind proof tests' plan: four test criteria, an
// invariant and a judgement.
func blindPlan() Plan {
	return Plan{Criteria: []PlanCriterion{
		{ID: "size_bound", Kind: CriterionTest, Claim: "A size over the bound is refused", Inputs: "POST /api/sizes with 3.75 against a bound of 3.5",
			Expected: "400 and no row in the store"},
		{ID: "group_open", Kind: CriterionTest, Claim: "A group opens at its hours", Inputs: "GET /groups/7 at 09:00", Expected: "200 and open true"},
		{ID: "door", Kind: CriterionTest, Claim: "A door opens for its key", Inputs: "POST /doors/1/open with key 7", Expected: "200"},
		{ID: "no_proof", Kind: CriterionTest, Claim: "c", Inputs: "i", Expected: "e"},
		{ID: "all_green", Kind: CriterionInvariant, Suite: "./..."},
		{ID: "judged", Kind: CriterionJudgement, Claim: "j", Inputs: "i", Prompt: "p"},
	}}
}

// junitGz is a JUnit report as the worker returns it: gzipped.
func junitGz(t *testing.T, xml string) []byte {
	t.Helper()
	return gzipped(t, []byte(xml))
}

// openedGuards is a plan of test criteria by id, each with an opened proof
// in ./internal/<id>'s directory whose file the head holds as stored, and
// those proofs' rows.
func openedGuards(hub *forgejoHub, ids ...string) (Plan, []PlanProof) {
	names := map[string]string{"green_login": "TestLogin", "state_guard": "TestState", "db_guard": "TestDB"}
	suites := map[string]string{"green_login": "internal/auth", "state_guard": "internal/state", "db_guard": "internal/store"}
	var plan Plan
	var rows []PlanProof
	hub.files = map[string]string{}
	for i, id := range ids {
		path := suites[id] + "/" + id + "_test.go"
		plan.Criteria = append(plan.Criteria, PlanCriterion{ID: id, Kind: CriterionTest, Claim: "c", Inputs: "i", Expected: "e"})
		rows = append(rows, PlanProof{Idx: i + 1, Origin: ProofOriginCriterion, Criterion: id, ID: id, Suite: suites[id], Name: names[id],
			Path: path, Code: "package " + id, State: ProofOpened})
		hub.files["c1:"+path] = "package " + id
	}
	return plan, rows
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
	return strings.Join(append(lines, string(b)), "\n")
}

// proofsUnread is a store whose read of the plan proofs fails.
type proofsUnread struct{ *fakeStore }

// proofsWorker is a worker endpoint that takes the proofs pod's list.
func proofsWorker(t *testing.T, r *Runner) *fakeWorkerEndpoint {
	t.Helper()
	w := &fakeWorkerEndpoint{status: http.StatusNoContent}
	w.start(t, r)
	return w
}

// runCriteria executes the GateCriteria activity in a test environment.
func runCriteria(t *testing.T, r *Runner) (CriteriaResult, error) {
	t.Helper()
	return runCriteriaChecked(t, r, "")
}

// seedBlindPlan files p for the integration card t1 under the plan task
// plan1, which holds the plan's events, its rows beside it.
func seedBlindPlan(t *testing.T, store *fakeStore, p Plan, rows []PlanProof) {
	t.Helper()
	b, err := json.Marshal(p.Criteria)
	if err != nil {
		t.Fatal(err)
	}
	seedPlan(t, store, map[string]string{"integ": RoleIntegration}, strings.TrimSuffix(strings.TrimPrefix(string(b), "["), "]"))
	store.tasks["plan1"] = Task{ID: "plan1", Status: "running", Repository: "sf/repo", Kind: "agent", Track: policy.TrackPlan}
	if _, err := store.PutPlanProofs(context.Background(), "plan1", 1, rows); err != nil {
		t.Fatal(err)
	}
}

// The plan the gate reads: one integration card, criteria of every kind.
func seedCriteriaPlan(t *testing.T) Task {
	t.Helper()
	task := gateTask
	task.Source, task.Parent, task.PlanKey = SourcePlan, "plan1", "integ"
	return task
}

// seedPlan files parent's accepted plan revision: cards with the given
// roles, and criteria verbatim.
func seedPlan(t *testing.T, store *fakeStore, roles map[string]string, criteria string) {
	t.Helper()
	cards := ""
	for key, role := range roles {
		if cards != "" {
			cards += ","
		}
		cards += `{"key":"` + key + `","role":"` + role + `","title":"t","brief":"b"}`
	}
	plan := `{"summary":"s","criteria":[` + criteria + `],"cards":[` + cards + `]}`
	if _, err := store.AddPlanRevision(context.Background(), "plan1", json.RawMessage(plan), "sha1"); err != nil {
		t.Fatal(err)
	}
}

// sizeBoundCode is size_bound's stored test; sizeBoundFail its red report,
// whose message reads sizeBoundMsg.
const sizeBoundCode = "package size_bound\n\nfunc TestSizeBound(t *testing.T) {}\n"

const sizeBoundMsg = "Failed\n=== RUN   TestSizeBound\n    size_bound_test.go:12: want 3.75, got 3.5\n--- FAIL: TestSizeBound (0.00s)"

// runCriteriaChecked executes the activity on head c1, its checks those of checked.
func runCriteriaChecked(t *testing.T, r *Runner, checked string) (CriteriaResult, error) {
	t.Helper()
	val, err := execActivity(t, r, ActivityGateCriteria, "t1", int64(9), "c1", checked)
	if err != nil {
		return CriteriaResult{}, err
	}
	return getInto[CriteriaResult](t, val, nil), nil
}

func (proofsUnread) PlanProofs(context.Context, string) ([]PlanProof, error) {
	return nil, errors.New("plan_proofs: connection reset")
}
