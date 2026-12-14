package proofs_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"
)

// proverFiledRow is the row of entry e as the filing leaves it: filed, red.
func proverFiledRow(idx int, e factoryd.FiledProof) factoryd.PlanProof {
	return factoryd.PlanProof{Idx: idx, Round: 1, ID: e.Criterion, Origin: factoryd.ProofOriginCriterion, Criterion: e.Criterion, State: factoryd.ProofFiled,
		Path: e.Path, Suite: e.Suite, Name: e.Name, Code: e.Code, Artifact: e.Artifact, Result: "failed", Output: redOutput}
}

// rowsOf are plan1's rows as "id state result flag", sorted.
func (r *rig) rowsOf() []string {
	r.t.Helper()
	rows, err := r.pg.PlanProofs(context.Background(), plan1)
	if err != nil {
		r.t.Fatal(err)
	}
	var got []string
	for _, pp := range rows {
		got = append(got, pp.ID+" "+pp.State+" "+pp.Result+" "+pp.Flag)
	}
	slices.Sort(got)
	return got
}

func TestAFiledProversRowsAreStoredOnceWithTheirRunAtMain(t *testing.T) {
	r, _ := newProverRig(t)
	f := validFiling()
	r.seedProver(proverPlan(), "running", policy.ClassCoder, keyLog())
	held, err := r.pg.PlanProofs(context.Background(), plan1)
	if err != nil || len(held) != 1 {
		t.Fatalf("hold-out rows = %+v, %v", held, err)
	}
	hold := held[0]
	hold.State, hold.Path, hold.Suite, hold.Name, hold.Code = factoryd.ProofFiled, f[3].Path, f[3].Suite, f[3].Name, f[3].Code
	hold.Result, hold.Output, hold.Flag = "missing", "undefined: keys.Log", factoryd.ProofFlagUnrunnable
	if err := r.pg.FilePlanProofs(context.Background(), plan1, []factoryd.PlanProof{proverFiledRow(1, f[0]), proverFiledRow(2, f[2]), proverFiledRow(3, f[1]), hold}); err != nil {
		t.Fatal(err)
	}
	r.newProver("filed 4 proofs, filing 3")
	if err := r.reportProver(); err != nil {
		t.Fatalf("RunReport: %v", err)
	}
	if pods := r.cluster.created(); len(pods) != 0 {
		t.Fatalf("pods = %v, want none", pods)
	}
	want := []string{"door stored failed ", "key_log stored missing unrunnable", "reads_calm stored failed ", "size_bound stored failed "}
	if got := r.rowsOf(); !slices.Equal(got, want) {
		t.Fatalf("rows = %q, want %q", got, want)
	}
	stored := r.eventsOf(kernel.EventProofsStored)
	if len(stored) != 1 {
		t.Fatalf("proofs_stored = %+v", stored)
	}
	b, _ := json.Marshal(stored[0].Detail)
	if want := `{"commit":"m0","flagged":[{"criterion":"holdout-4","flag":"unrunnable"}],` +
		`"prover":"t-prove","stored":["holdout-4","size_bound","reads_calm","door"]}`; string(b) != want {
		t.Fatalf("proofs_stored = %s, want %s", b, want)
	}
	if err := r.reportProver(); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if n := len(r.eventsOf(kernel.EventProofsStored)); n != 1 {
		t.Fatalf("proofs_stored %d after the retry; want one", n)
	}
}

func TestAStoreWhoseEventDidNotLandIsKept(t *testing.T) {
	r, _ := newProverRig(t)
	r.seedProver(proverPlan(), "running", policy.ClassCoder, factoryd.PlanProof{Idx: 1, Round: 1, ID: "size_bound", Origin: factoryd.ProofOriginCriterion,
		Criterion: "size_bound", State: factoryd.ProofStored, Path: "proofs/size_bound/size_bound_test.go", Suite: "./proofs/size_bound", Name: "TestSizeBound", Code: "package size_bound"})
	r.newProver("filed one proof")
	if err := r.reportProver(); err != nil || len(r.cluster.created()) != 0 {
		t.Fatalf("err %v, pods %v; want none", err, r.cluster.created())
	}
	if n := len(r.eventsOf(kernel.EventProofsStored)); n != 0 {
		t.Fatalf("proofs_stored = %d, want no second store", n)
	}
}

func TestAProverThatFiledNothingFailsInFactorydsWords(t *testing.T) {
	r, _ := newProverRig(t)
	r.seedProver(proverPlan(), "running", policy.ClassCoder, keyLog())
	r.newProver("the prover filed no proofs")
	err := r.reportProver()
	var app *temporal.ApplicationError
	if err == nil || !errors.As(err, &app) || !app.NonRetryable() || !strings.Contains(app.Message(), "the prover filed no proofs") {
		t.Fatalf("err = %v, want the terminal error in factoryd's words", err)
	}
	if pods := r.cluster.created(); len(pods) != 0 {
		t.Fatalf("pods = %v, want none", pods)
	}
}

// retryRun runs the prover's report as its second attempt with left of its
// time to spare: the first attempt of the wrapper activity fails, the
// second is RunReport under the deadline.
func (r *rig) retryRun(t *testing.T, left time.Duration) error {
	t.Helper()
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterActivityWithOptions(func(ctx context.Context) error {
		if activity.GetInfo(ctx).Attempt == 1 {
			return context.DeadlineExceeded
		}
		_, err := r.runner.RunReport(ctx, proverTaskID, "factory/small", 0, nil, false)
		return err
	}, activity.RegisterOptions{Name: "retry"})
	env.ExecuteWorkflow(func(ctx workflow.Context) error {
		ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: left + 2*time.Minute,
			RetryPolicy: &temporal.RetryPolicy{InitialInterval: time.Millisecond, MaximumAttempts: 2}})
		return workflow.ExecuteActivity(ctx, "retry").Get(ctx, nil)
	})
	return env.GetWorkflowError()
}

func TestARetryWithLittleTimeLeftStoresOrFailsAndWithEnoughRunsItsSession(t *testing.T) {
	r, _ := newProverRig(t)
	r.seedProver(proverPlan(), "running", policy.ClassCoder, keyLog())
	r.newProver("")
	err := r.retryRun(t, 5*time.Minute)
	if err == nil || !strings.Contains(err.Error(), "left, under the 10m0s a session needs, and no filing stands") {
		t.Fatalf("a retry with no filing = %v", err)
	}
	if pods := r.cluster.created(); len(pods) != 0 {
		t.Fatalf("pods = %v, want none", pods)
	}
	if err := r.pg.FilePlanProofs(context.Background(), plan1, []factoryd.PlanProof{proverFiledRow(0, entry("size_bound", "TestSizeBound"))}); err != nil {
		t.Fatal(err)
	}
	if err := r.retryRun(t, 5*time.Minute); err != nil {
		t.Fatalf("a retry with a filing: %v", err)
	}
	if pods := r.cluster.created(); len(pods) != 0 {
		t.Fatalf("pods = %v, want the store alone", pods)
	}
	if n := len(r.eventsOf(kernel.EventProofsStored)); n != 1 {
		t.Fatalf("proofs_stored = %d, want the filing stored", n)
	}
}
