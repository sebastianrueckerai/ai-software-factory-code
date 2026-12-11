package factoryd

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// newProverRunner is newTestRunner under proverPolicy.
func newProverRunner(t *testing.T, task Task, kube *fakeKube, objects objects.ObjectStore) (*Runner, *forgejoHub, *fakeStore) {
	t.Helper()
	r, hub, store := newTestRunner(t, task, kube, objects)
	r.cfg.Policy = proverPolicy
	r.cfg.PolicyVersion = func(_ context.Context, id int64) (policy.Version, bool, error) { return proverPolicy(), id == 7, nil }
	return r, hub, store
}

// proverPlan is the prover tests' plan: two test criteria, a judgement
// and an invariant; a foundation, a feature and the integration card.
func filedEntry(id, name string) FiledProof {
	return FiledProof{Criterion: id, Path: "proofs/" + id + "/" + id + "_test.go", Suite: "./proofs/" + id, Name: name, Code: "package " + id}
}

// validFiling is one valid entry per proof proverPlan with keyLog owes.
func validFiling() []FiledProof {
	calm := filedEntry("reads_calm", "TestReadsCalm")
	calm.Artifact = "reads_calm.html"
	return []FiledProof{filedEntry("size_bound", "TestSizeBound"), filedEntry("door", "TestDoor"), calm, filedEntry("key_log", "TestKeyLog")}
}

func planTask() Task {
	return Task{ID: "t-plan", Status: "done", Objective: "size the doors", Repository: "sf/r", SHA: "m0", IssueNumber: 3,
		Track: policy.TrackPlan, Kind: "agent", Source: "webhook", RequiredCapabilities: []string{"planner"}}
}

func proverTask() Task {
	return Task{ID: "t-prove", Status: "running", Objective: "size the doors", Repository: "sf/r", SHA: "m0", Parent: "t-plan", Process: "maintenance",
		Source: SourceProver, Track: policy.TrackDirect, Kind: "agent", RequiredCapabilities: []string{policy.ClassProver}, BudgetEUR: 2}
}

// seedProver files p as t-plan's revision 1 beside rows, with the plan
// task in the store.
func seedProver(t *testing.T, store *fakeStore, p Plan, rows ...PlanProof) {
	t.Helper()
	ctx := context.Background()
	if _, ok, _ := store.Task(ctx, "t-plan"); !ok {
		if err := store.CreateTask(ctx, planTask()); err != nil {
			t.Fatal(err)
		}
	}
	b := mustJSON(p)
	if _, err := store.AddPlanRevision(ctx, "t-plan", b, fmt.Sprintf("%x", sha256.Sum256(b))); err != nil {
		t.Fatal(err)
	}
	if len(rows) > 0 {
		if _, err := store.PutPlanProofs(ctx, "t-plan", 1, rows); err != nil {
			t.Fatal(err)
		}
	}
}

// liveProver registers t-prove's session as running in r, in its
// namespace on kube, until the test ends, its deadline an hour away.
func liveProver(t *testing.T, r *Runner, kube *fakeKube) {
	t.Helper()
	if err := kube.CreateNamespace(context.Background(), r.agentNamespace("t-prove"), nil); err != nil && !errors.Is(err, ErrAlreadyExists) {
		t.Fatal(err)
	}
	_, end := r.liveSession("t-prove", sessionWorker{pod: gateway.SessionPod + "s1", deadline: time.Now().Add(time.Hour)})
	t.Cleanup(end)
}

// fileOnce records a refused filing of t-prove on t-plan's timeline, as
// an earlier call does.
func fileOnce(t *testing.T, r *Runner, filing int) {
	t.Helper()
	r.timeline.recordEvent(context.Background(), "t-plan", EventProofsFiled,
		map[string]any{"prover": "t-prove", "filing": filing, "proofs": []map[string]any{}, "refusals": []string{"file_proofs: no proof for door"}})
}

// filingAtMain runs file, a filing whose run at main is pod number pod of
// kube, and has that pod print body.
func filingAtMain[T any](t *testing.T, kube *fakeKube, pod int, body string, file func() (T, error)) T {
	t.Helper()
	type filed struct {
		res T
		err error
	}
	ch := make(chan filed, 1)
	go func() {
		res, err := file()
		ch <- filed{res, err}
	}()
	for {
		select {
		case f := <-ch:
			t.Fatalf("the filing ended before its run at main: %+v, %v", f.res, f.err)
		default:
		}
		kube.mu.Lock()
		n := len(kube.podOrder)
		kube.mu.Unlock()
		if n > pod {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	kube.scriptPods(pod, body)
	f := <-ch
	if f.err != nil {
		t.Fatal(f.err)
	}
	return f.res
}

// fileAtMain files proofs as t-prove's session; its run at main is pod
// number pod of kube, which prints body.
func fileAtMain(t *testing.T, r *Runner, kube *fakeKube, pod int, proofs []FiledProof, body string) ProofsFiled {
	t.Helper()
	return filingAtMain(t, kube, pod, body, func() (ProofsFiled, error) { return r.FileProofs(context.Background(), "t-prove", proofs) })
}

// redRun is entry id's run at main of its test name, failing as a proof
// of kind test must.
func redRun(t *testing.T, id, name string) harness.ProofRun {
	return harness.ProofRun{ID: id, Exit: 1, Report: junitGz(t, wrap(`<testcase name="`+name+`"><failure message="Failed">want 400, got 404</failure></testcase>`))}
}

// redMessage is a redRun's output as a row keeps it.
const redMessage = "Failed\nwant 400, got 404"

// fitLines are the runs at main of validFiling, each as its kind must be
// before the feature is built: the tests failing, the judgement passing
// with its artifact.
func fitLines(t *testing.T) string {
	return proofLines(redRun(t, "size_bound", "TestSizeBound"), redRun(t, "door", "TestDoor"),
		harness.ProofRun{ID: "reads_calm", Report: junitGz(t, wrap(`<testcase name="TestReadsCalm"></testcase>`)),
			Artifacts: map[string][]byte{"reads_calm.html": []byte("<p>no page yet</p>")}},
		redRun(t, "holdout-4", "TestKeyLog"))
}

// planEvents are t-plan's events of kind, oldest first.
func planEvents(store *fakeStore, kind string) []Event {
	var out []Event
	for _, e := range store.events {
		if e.TaskID == "t-plan" && e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

func TestFileProofsRunsNoTestBesideALingeringRunnerPod(t *testing.T) {
	ctx := context.Background()
	kube := newFakeKube()
	r, _, store := newProverRunner(t, proverTask(), kube, &fakeObjectStore{})
	proofsWorker(t, r)
	liveProver(t, r, kube)
	seedProver(t, store, proverPlan(), keyLog())
	r.stopWait = 30 * time.Millisecond
	labels := map[string]any{"metadata": map[string]any{"labels": map[string]string{"factory.ai/task": "t-prove"}}}
	for i, name := range []string{"repro-stuck", gateway.SessionPod + "s0"} {
		if err := kube.CreatePod(ctx, r.agentNamespace("t-prove"), name, labels); err != nil {
			t.Fatal(err)
		}
		got, err := r.FileProofs(ctx, "t-prove", validFiling())
		want := ProofsFiled{Filing: i + 1, Left: 2 - i, Findings: []string{"file_proofs: no test ran at main m0: the pod " + name + " held the namespace's room for a runner pod for 30ms and did not end. " +
			"The tests are not at fault: file them again unchanged. The last filing stores them with the result \"not run\"."}}
		if err != nil || !reflect.DeepEqual(got, want) || len(kube.podOrder) != i+1 {
			t.Fatalf("filed beside %s = %+v, %v, %d pods; want %+v and no new pod", name, got, err, len(kube.podOrder), want)
		}
		kube.mu.Lock()
		delete(kube.pods, r.agentNamespace("t-prove")+"/"+name)
		kube.mu.Unlock()
	}
	if !slices.Equal(kube.deletedPods, []string{r.agentNamespace("t-prove") + "/repro-stuck"}) {
		t.Fatalf("deleted pods = %q, want the runner pod alone, never a session's", kube.deletedPods)
	}
}

func TestFileProofsReattachesToItsRunInFlight(t *testing.T) {
	kube := newFakeKube()
	r, _, store := newProverRunner(t, proverTask(), kube, &fakeObjectStore{})
	worker := proofsWorker(t, r)
	liveProver(t, r, kube)
	seedProver(t, store, proverPlan(), keyLog())
	r.proofsWait = 20 * time.Millisecond
	for call := 1; call <= 2; call++ {
		if got, err := r.FileProofs(context.Background(), "t-prove", validFiling()); err != nil || !reflect.DeepEqual(got, ProofsFiled{Filing: 1, Left: 3, Running: true}) {
			t.Fatalf("call %d = %+v, %v; want filing 1 still running", call, got, err)
		}
	}
	if n := len(planEvents(store, EventProofsFiled)); n != 0 {
		t.Fatalf("proofs_filed events = %d while the run goes on, want none", n)
	}
	r.proofsWait = time.Minute
	if got := fileAtMain(t, r, kube, 0, validFiling(), fitLines(t)); !reflect.DeepEqual(got, ProofsFiled{Filing: 1, Left: 2}) {
		t.Fatalf("the call that sees the run end = %+v, want filing 1 standing", got)
	}
	if len(kube.podOrder) != 1 || len(worker.lists) != 1 || len(planEvents(store, EventProofsFiled)) != 1 {
		t.Fatalf("%d pods, %d lists, %d filings; want one each", len(kube.podOrder), len(worker.lists), len(planEvents(store, EventProofsFiled)))
	}
	if got := fileAtMain(t, r, kube, 1, validFiling(), fitLines(t)); !reflect.DeepEqual(got, ProofsFiled{Filing: 2, Left: 1}) {
		t.Fatalf("the same tests again = %+v, want filing 2 standing", got)
	}
}

func TestFileProofsTypesARunnerPodThatDoesNotStart(t *testing.T) {
	ctx := context.Background()
	kube := newFakeKube()
	r, _, store := newProverRunner(t, proverTask(), kube, &fakeObjectStore{})
	proofsWorker(t, r)
	liveProver(t, r, kube)
	seedProver(t, store, proverPlan(), keyLog())
	notRun := func(filing int, why string) ProofsFiled {
		return ProofsFiled{Filing: filing, Left: 3 - filing, Findings: []string{"file_proofs: no test ran at main m0: " + why +
			". The tests are not at fault: file them again unchanged. The last filing stores them with the result \"not run\"."}}
	}
	kube.createPodErr = fmt.Errorf("%w: pods \"repro-x\" is forbidden: exceeded quota: sandbox, requested: pods=1, used: pods=2, limited: pods=2", ErrForbidden)
	if got, err := r.FileProofs(ctx, "t-prove", validFiling()); err != nil ||
		!reflect.DeepEqual(got, notRun(1, "the cluster refused to create the runner pod (the namespace's quota or its permissions)")) {
		t.Fatalf("a pod the quota refuses = %+v, %v", got, err)
	}
	kube.mu.Lock()
	kube.createPodErr = nil
	kube.onCreatePod = func() { kube.podOrder[len(kube.podOrder)-1].phase = "Pending" }
	kube.mu.Unlock()
	r.runnerStart = 30 * time.Millisecond
	if got, err := r.FileProofs(ctx, "t-prove", validFiling()); err != nil ||
		!reflect.DeepEqual(got, notRun(2, "the runner pod waited 30ms to start, for a node or its image, and did not start")) {
		t.Fatalf("a pod that stays Pending = %+v, %v", got, err)
	}
	if len(kube.deletedPods) != 1 || !strings.HasSuffix(kube.deletedPods[0], "/"+kube.podAt(0).name) {
		t.Fatalf("deleted pods = %q, want the Pending one", kube.deletedPods)
	}
	kube.mu.Lock()
	kube.onCreatePod = nil
	kube.mu.Unlock()
	closing, _ := json.Marshal(harness.WorkerEnvelope{Type: "proofs", Proofs: &harness.Proofs{Error: "proofs mode: fetch: FETCH_HEAD is m2, not m0"}})
	if got := fileAtMain(t, r, kube, 1, validFiling(), string(closing)); !reflect.DeepEqual(got, ProofsFiled{Filing: 3, Left: 0}) {
		t.Fatalf("the last filing, its fetch failed = %+v, want it to stand", got)
	}
	rows, _ := store.PlanProofs(ctx, "t-plan")
	if len(rows) != 4 {
		t.Fatalf("rows = %+v, want four", rows)
	}
	for _, pp := range rows {
		if pp.State != ProofFiled || pp.Result != proofNotRun || pp.Flag != ProofFlagUnrunnable ||
			pp.Output != "the runner pod ran no test (start failed: proofs mode: fetch: FETCH_HEAD is m2, not m0)" {
			t.Errorf("row %s = %+v, want it filed not run, flagged, with the fetch's failure", pp.ID, pp)
		}
	}
}
