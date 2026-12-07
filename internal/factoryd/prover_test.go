package factoryd

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// testProverClassYAML is the infra tree's prover class. The shared test
// policy has none, so the other tests' sweeps open no prover and their
// bounds read the limits alone.
const testProverClassYAML = `  prover:
    session: report
    models: [small, big]
    session_model: big
    supervisor_model: big
    time: {agent_time: 190m, check_in: 0s}
    tools: {file_proofs: {}, manual: {}}
`

// proverPolicy is version 7 of the test policy with the prover class.
func proverPolicy() policy.Version {
	v := testPolicyVersion()
	v.Tree = testTree(strings.Replace(testPolicyYAML, "\nprices:", "\n"+testProverClassYAML+"prices:", 1))
	return v
}

// newProverRunner is newTestRunner under proverPolicy.
func newProverRunner(t *testing.T, task Task, kube *fakeKube, objects ObjectStore) (*Runner, *forgejoHub, *fakeStore) {
	t.Helper()
	r, hub, store := newTestRunner(t, task, kube, objects)
	r.cfg.Policy = proverPolicy
	r.cfg.PolicyVersion = func(_ context.Context, id int64) (policy.Version, bool, error) { return proverPolicy(), id == 7, nil }
	return r, hub, store
}

// proverPlan is the prover tests' plan: two test criteria, a judgement
// and an invariant; a foundation, a feature and the integration card.
func proverPlan() Plan {
	return Plan{
		Spec:    &Spec{Outcome: "Sizes over the bound are refused, and every key turn is logged.", Glossary: []string{"bound: the largest size a request may name"}},
		Summary: "s",
		Criteria: []PlanCriterion{
			{ID: "size_bound", Kind: CriterionTest, Claim: "A size over the bound is refused", Inputs: "POST /api/sizes with 3.75 against a bound of 3.5",
				Expected: "400 and no row in the store"},
			{ID: "door", Kind: CriterionTest, Claim: "A door opens for its key", Inputs: "POST /doors/1/open with key 7", Expected: "200"},
			{ID: "reads_calm", Kind: CriterionJudgement, Claim: "The sizes page reads calm", Inputs: "the sizes page with three sizes",
				Prompt: "Does the page read calm? Answer met or unmet."},
			{ID: "all_green", Kind: CriterionInvariant, Suite: "./..."},
		},
		Cards: []PlanCard{
			{Key: "foundation", Role: RoleFoundation, Title: "t",
				Brief: "Lay out internal/server.New, the Store interface in internal/store and the user a handler reads from auth.User."},
			{Key: "sizes", Role: RoleFeature, Title: "t", Brief: "b"},
			{Key: "integration", Role: RoleIntegration, Title: "t", Brief: "b"},
		},
	}
}

// keyLog is the plan's okayed hold-out.
func keyLog() PlanProof {
	return PlanProof{Idx: 4, Round: 1, ID: "key_log", Origin: ProofOriginHoldout, Claim: "Every key turn lands in the log",
		Inputs: "three turns of key 7", Expected: "three log rows", State: ProofOkayed}
}

// filedEntry is a valid entry for id: its own file and package.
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

// A filing's shape is checked at once, every finding named: per entry in
// filing order, then the proofs missing in due order. No test runs.
func TestProofFindingsCheckTheShape(t *testing.T) {
	due := []proofDue{{"size_bound", CriterionTest, 0}, {"reads_calm", CriterionJudgement, 0}, {"pages_ok", CriterionHuman, 0}, {"key_log", CriterionTest, 4}}
	valid := func() []FiledProof {
		calm := filedEntry("reads_calm", "TestReadsCalm")
		calm.Artifact = "reads_calm.html"
		pages := filedEntry("pages_ok", "TestPagesOk")
		pages.Artifact = "pages_ok.txt"
		return []FiledProof{filedEntry("size_bound", "TestSizeBound"), calm, pages, filedEntry("key_log", "TestKeyLog")}
	}
	if got := proofFindings(due, valid()); got != nil {
		t.Fatalf("the valid filing = %q, want no finding", got)
	}
	const path = `file_proofs: size_bound: path `
	for name, tc := range map[string]struct {
		change func([]FiledProof) []FiledProof
		want   []string
	}{
		"left out": {func(f []FiledProof) []FiledProof { return slices.Delete(f, 2, 3) }, []string{"file_proofs: no proof for pages_ok"}},
		"a ghost": {func(f []FiledProof) []FiledProof { return append(f, filedEntry("ghost", "TestGhost")) },
			[]string{"file_proofs: ghost is no criterion or hold-out of this plan"}},
		"twice": {func(f []FiledProof) []FiledProof { return append(f, f[0]) }, []string{"file_proofs: size_bound is filed twice"}},
		"outside": {func(f []FiledProof) []FiledProof { f[0].Path = "../x_test.go"; return f },
			[]string{path + `"../x_test.go": a relative path inside the repository`}},
		"absolute": {func(f []FiledProof) []FiledProof { f[0].Path = "/abs/x_test.go"; return f },
			[]string{path + `"/abs/x_test.go": a relative path inside the repository`}},
		"a workflow": {func(f []FiledProof) []FiledProof { f[0].Path = ".forgejo/workflows/x_test.go"; return f },
			[]string{path + `".forgejo/workflows/x_test.go": closed to agents, the template owns it`}},
		"a workflow in capitals": {func(f []FiledProof) []FiledProof { f[0].Path = ".GitHub/x_test.go"; return f },
			[]string{path + `".GitHub/x_test.go": closed to agents, the template owns it`}},
		"no test file": {func(f []FiledProof) []FiledProof { f[0].Path = "proofs/size_bound/notes.go"; return f },
			[]string{path + `"proofs/size_bound/notes.go": a test file the project's tools run, its name ending in _test.go, .test.ts or .spec.ts`}},
		"a shared path": {func(f []FiledProof) []FiledProof { f[3].Path = f[0].Path; return f },
			[]string{`file_proofs: key_log: path "proofs/size_bound/size_bound_test.go" is size_bound's too`}},
		"a shared path once cleaned": {func(f []FiledProof) []FiledProof { f[3].Path = "proofs/x/../size_bound/size_bound_test.go"; return f },
			[]string{`file_proofs: key_log: path "proofs/x/../size_bound/size_bound_test.go" is size_bound's too`}},
		"a flag for a suite": {func(f []FiledProof) []FiledProof { f[0].Suite = "-race"; return f },
			[]string{`file_proofs: size_bound: suite "-race": a package path such as ./proofs/size_bound`}},
		"a suite outside": {func(f []FiledProof) []FiledProof { f[0].Suite = "proofs/../.."; return f },
			[]string{`file_proofs: size_bound: suite "proofs/../..": a package path such as ./proofs/size_bound`}},
		"no name": {func(f []FiledProof) []FiledProof { f[0].Name = ""; return f }, []string{"file_proofs: size_bound: name is empty"}},
		"a pattern for a name": {func(f []FiledProof) []FiledProof { f[0].Name = "Test.*|TestOther"; return f },
			[]string{`file_proofs: size_bound: name "Test.*|TestOther": a test's name of letters, digits, _ and the / of a subtest, such as TestSizeBound or TestSizeBound/over`}},
		"no code": {func(f []FiledProof) []FiledProof { f[0].Code = ""; return f }, []string{"file_proofs: size_bound: code is empty"}},
		"too much code": {func(f []FiledProof) []FiledProof { f[0].Code = strings.Repeat("x", 16385); return f },
			[]string{"file_proofs: size_bound: code is 16385 bytes, at most 16384"}},
		"a test's artifact": {func(f []FiledProof) []FiledProof { f[0].Artifact = "x.txt"; return f },
			[]string{"file_proofs: size_bound: a test of kind test writes no artifact"}},
		"a human's artifact elsewhere": {func(f []FiledProof) []FiledProof { f[2].Artifact = "pages_ok/shot.png"; return f },
			[]string{"file_proofs: pages_ok: a human criterion names the file its test writes under CHECK_ARTIFACTS: pages_ok or pages_ok.<ext>"}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := proofFindings(due, tc.change(valid())); !slices.Equal(got, tc.want) {
				t.Fatalf("findings =\n%q\nwant\n%q", got, tc.want)
			}
		})
	}
	for _, artifact := range []string{"", "out/reads_calm.html", "page.html", "reads_calm.", "reads_calm.h-t"} {
		f := valid()
		f[1].Artifact = artifact
		want := []string{"file_proofs: reads_calm: a judgement criterion names the file its test writes under CHECK_ARTIFACTS: reads_calm or reads_calm.<ext>"}
		if got := proofFindings(due, f); !slices.Equal(got, want) {
			t.Errorf("artifact %q: findings = %q, want %q", artifact, got, want)
		}
	}
	f := valid()
	f[1].Artifact = "reads_calm"
	if got := proofFindings(due, f); got != nil {
		t.Errorf("the artifact named by the criterion alone = %q, want no finding", got)
	}
}

// A filing's findings as the plan's timeline holds them name a hold-out by
// its entry id alone, with none of its test's path, suite or name.
func TestProofFindingsLogAHoldoutByItsEntryAlone(t *testing.T) {
	due := []proofDue{{"size_bound", CriterionTest, 0}, {"key_log", CriterionTest, 4}}
	f := []FiledProof{filedEntry("size_bound", "TestSizeBound"), filedEntry("key_log", "TestKeyLog")}
	f[0].Path = f[1].Path
	f[1].Path, f[1].Suite, f[1].Name = "proofs/key_log/key_log.go", "-key_log", "TestKeyLog?"
	var logged []string
	for _, x := range checkProofs(due, append(f, f[1])) {
		logged = append(logged, x.logged)
	}
	want := []string{
		"file_proofs: holdout-4: path: a test file the project's tools run, its name ending in _test.go, .test.ts or .spec.ts",
		"file_proofs: holdout-4: suite: a package path inside the repository",
		"file_proofs: holdout-4: name: a test's name of letters, digits, _ and the / of a subtest, such as TestSizeBound or TestSizeBound/over",
		"file_proofs: holdout-4 is filed twice",
	}
	if !slices.Equal(logged, want) {
		t.Fatalf("logged =\n%q\nwant\n%q", logged, want)
	}
	f = []FiledProof{filedEntry("size_bound", "TestSizeBound"), filedEntry("key_log", "TestKeyLog")}
	f[1].Path = f[0].Path
	got := checkProofs(due, f)
	if len(got) != 1 || got[0].logged != "file_proofs: holdout-4: path is size_bound's too" {
		t.Fatalf("a hold-out on a criterion's path = %+v", got)
	}
	got = checkProofs(due, f[:1])
	if len(got) != 1 || got[0].text != "file_proofs: no proof for key_log" || got[0].logged != "file_proofs: no proof for holdout-4" {
		t.Fatalf("a missing hold-out = %+v", got)
	}
}

// One filing per call; an accepted one is the plan's rows in state filed,
// and the next accepted one replaces it in place. The three filings are
// counted from the plan's proofs_filed events, so a runner built anew
// counts on, and no event carries a test's code.
func TestFileProofsKeepsTheFilingAndCountsThree(t *testing.T) {
	ctx := context.Background()
	objects := &fakeObjectStore{}
	kube := newFakeKube()
	r, _, store := newProverRunner(t, proverTask(), kube, objects)
	proofsWorker(t, r)
	liveProver(t, r, kube)
	p := Plan{Summary: "s", Criteria: []PlanCriterion{proverPlan().Criteria[0], proverPlan().Criteria[3]}}
	seedProver(t, store, p)
	if got, err := r.FileProofs(ctx, "t-prove", nil); err != nil ||
		!reflect.DeepEqual(got, ProofsFiled{Filing: 1, Left: 2, Findings: []string{"file_proofs: no proof for size_bound"}}) {
		t.Fatalf("call 1 = %+v, %v", got, err)
	}
	if rows, _ := store.PlanProofs(ctx, "t-plan"); len(rows) != 0 || len(kube.podOrder) != 0 {
		t.Fatalf("rows %+v and %d pods after a filing of the wrong shape, want none", rows, len(kube.podOrder))
	}
	red := proofLines(redRun(t, "size_bound", "TestSizeBound"))
	if got := fileAtMain(t, r, kube, 0, []FiledProof{filedEntry("size_bound", "TestSizeBound")}, red); !reflect.DeepEqual(got, ProofsFiled{Filing: 2, Left: 1}) {
		t.Fatalf("call 2 = %+v", got)
	}
	row := PlanProof{Idx: 1, Round: 1, ID: "size_bound", Origin: ProofOriginCriterion, Criterion: "size_bound", Claim: "A size over the bound is refused",
		Inputs: "POST /api/sizes with 3.75 against a bound of 3.5", Expected: "400 and no row in the store", State: ProofFiled,
		Path: "proofs/size_bound/size_bound_test.go", Suite: "./proofs/size_bound", Name: "TestSizeBound", Code: "package size_bound",
		Result: proofFailed, Output: redMessage}
	if rows, _ := store.PlanProofs(ctx, "t-plan"); !slices.Equal(rows, []PlanProof{row}) {
		t.Fatalf("rows = %+v, want %+v", rows, row)
	}
	third := filedEntry("size_bound", "TestSizeBound")
	third.Code = "package size_bound // v3"
	if got := fileAtMain(t, r, kube, 1, []FiledProof{third}, red); !reflect.DeepEqual(got, ProofsFiled{Filing: 3, Left: 0}) {
		t.Fatalf("call 3 = %+v", got)
	}
	row.Code = third.Code
	if rows, _ := store.PlanProofs(ctx, "t-plan"); !slices.Equal(rows, []PlanProof{row}) {
		t.Fatalf("rows after the third = %+v, want %+v", rows, row)
	}
	r = &Runner{store: store, cfg: r.cfg, timeline: &Timeline{Objects: objects, Events: store, Store: store}}
	liveProver(t, r, kube)
	if got, err := r.FileProofs(ctx, "t-prove", []FiledProof{filedEntry("size_bound", "TestSizeBound")}); err != nil || !reflect.DeepEqual(got, ProofsFiled{Filing: 3, Left: 0,
		Findings: []string{"file_proofs: the third filing was the last, and filing 3, the last that passed, stands: end the session"}}) {
		t.Fatalf("call 4 = %+v, %v", got, err)
	}
	if rows, _ := store.PlanProofs(ctx, "t-plan"); !slices.Equal(rows, []PlanProof{row}) {
		t.Fatalf("rows after the cap = %+v, want them as they were", rows)
	}
	events := planEvents(store, EventProofsFiled)
	if len(events) != 3 {
		t.Fatalf("proofs_filed events = %+v, want three", events)
	}
	for i, e := range events {
		if e.Detail["filing"] != i+1 || e.Detail["prover"] != "t-prove" {
			t.Fatalf("event %d = %+v", i, e.Detail)
		}
		if detail := string(mustJSON(e.Detail)); strings.Contains(detail, "package size_bound") || strings.Contains(detail, "want 400") {
			t.Fatalf("event %d carries the code or the run's output: %s", i, detail)
		}
	}
	if got, want := string(mustJSON(events[0].Detail)),
		`{"filing":1,"proofs":[],"prover":"t-prove","refusals":["file_proofs: no proof for size_bound"]}`; got != want {
		t.Fatalf("filing 1 = %s, want %s", got, want)
	}
	if got, want := string(mustJSON(events[1].Detail)), `{"filing":2,"proofs":[{"criterion":"size_bound","name":"TestSizeBound","outcome":"failed",`+
		`"path":"proofs/size_bound/size_bound_test.go","suite":"./proofs/size_bound"}],"prover":"t-prove","refusals":[]}`; got != want {
		t.Fatalf("filing 2 = %s, want %s", got, want)
	}
}

// Only a running prover of a plan files: a done one, or a task that is no
// prover, is told so and records nothing.
func TestFileProofsRefusesATaskThatIsNoRunningProver(t *testing.T) {
	ctx := context.Background()
	done := proverTask()
	done.Status = "done"
	r, _, store := newProverRunner(t, done, newFakeKube(), &fakeObjectStore{})
	seedProver(t, store, proverPlan())
	if got, err := r.FileProofs(ctx, "t-prove", validFiling()); err != nil ||
		!reflect.DeepEqual(got, ProofsFiled{Findings: []string{"file_proofs: the task is done, not running"}}) {
		t.Fatalf("a done prover = %+v, %v", got, err)
	}
	coder := parentTask()
	coder.Status = "running"
	if err := store.CreateTask(ctx, coder); err != nil {
		t.Fatal(err)
	}
	if got, err := r.FileProofs(ctx, coder.ID, validFiling()); err != nil ||
		!reflect.DeepEqual(got, ProofsFiled{Findings: []string{"file_proofs: the task is no plan's prover"}}) {
		t.Fatalf("a coder task = %+v, %v", got, err)
	}
	if events := planEvents(store, EventProofsFiled); len(events) != 0 {
		t.Fatalf("events = %+v, want none", events)
	}
}

// Outside the prover's brief a hold-out is its entry id alone: the
// filing's event names it holdout-<idx> with its result at main, and
// neither an accepted filing's nor a refused one's detail holds its id,
// its test's name or path, or its claim. Its row takes the test and its
// run, its claim kept.
func TestFileProofsNamesAHoldoutByItsEntryAlone(t *testing.T) {
	ctx := context.Background()
	kube := newFakeKube()
	r, _, store := newProverRunner(t, proverTask(), kube, &fakeObjectStore{})
	proofsWorker(t, r)
	liveProver(t, r, kube)
	seedProver(t, store, Plan{Summary: "s", Criteria: proverPlan().Criteria[:1]}, keyLog())
	refused := []FiledProof{filedEntry("key_log", ""), filedEntry("size_bound", "TestSizeBound"), filedEntry("key_lg", "TestKeyLg")}
	refused[1].Path, refused[1].Suite = refused[0].Path, "-proofs/key_log"
	if got, err := r.FileProofs(ctx, "t-prove", refused); err != nil || len(got.Findings) != 4 ||
		got.Findings[3] != "file_proofs: key_lg is no criterion or hold-out of this plan" {
		t.Fatalf("the refused filing = %+v, %v; want four findings, the prover told the id it filed", got, err)
	}
	filing := []FiledProof{filedEntry("size_bound", "TestSizeBound"), filedEntry("key_log", "TestKeyLog")}
	if got := fileAtMain(t, r, kube, 0, filing, proofLines(redRun(t, "size_bound", "TestSizeBound"), redRun(t, "holdout-4", "TestKeyLog"))); len(got.Findings) != 0 {
		t.Fatalf("the filing = %+v", got)
	}
	events := planEvents(store, EventProofsFiled)
	if len(events) != 2 {
		t.Fatalf("events = %+v", events)
	}
	if got, want := string(mustJSON(events[0].Detail["refusals"])),
		`["file_proofs: holdout-4: name is empty","file_proofs: size_bound: path is holdout-4's too",`+
			`"file_proofs: size_bound: suite: a package path inside the repository","file_proofs: an entry names no criterion or hold-out of this plan"]`; got != want {
		t.Fatalf("the refusals = %s, want %s", got, want)
	}
	if got, want := string(mustJSON(events[0].Detail["proofs"])), `[{"criterion":"holdout-4"},{"criterion":"size_bound"},{}]`; got != want {
		t.Fatalf("the refused entries = %s, want %s: the criterion on the hold-out's path by its id alone", got, want)
	}
	entries := events[1].Detail["proofs"].([]map[string]any)
	if len(entries) != 2 || !reflect.DeepEqual(entries[1], map[string]any{"criterion": "holdout-4", "outcome": proofFailed}) {
		t.Fatalf("entries = %v, want the hold-out as holdout-4 and its result at main", entries)
	}
	for _, e := range events {
		detail := string(mustJSON(e.Detail))
		for _, leak := range []string{"key_log", "key_lg", "TestKeyLog", "proofs/key_log", "Every key turn"} {
			if strings.Contains(detail, leak) {
				t.Fatalf("the detail holds %q: %s", leak, detail)
			}
		}
	}
	rows, _ := store.PlanProofs(ctx, "t-plan")
	i := slices.IndexFunc(rows, func(pp PlanProof) bool { return pp.Idx == 4 })
	want := keyLog()
	want.State, want.Path, want.Suite, want.Name, want.Code = ProofFiled, "proofs/key_log/key_log_test.go", "./proofs/key_log", "TestKeyLog", "package key_log"
	want.Result, want.Output = proofFailed, redMessage
	if i < 0 || rows[i] != want {
		t.Fatalf("rows = %+v, want %+v", rows, want)
	}
}

// The gateway's file_proofs call reaches the runner as filed: the
// gateway's client and factoryd's handler speak one body.
func TestProofsFileHandlerTakesTheGatewaysCall(t *testing.T) {
	kube := newFakeKube()
	r, _, store := newProverRunner(t, proverTask(), kube, &fakeObjectStore{})
	proofsWorker(t, r)
	liveProver(t, r, kube)
	seedProver(t, store, proverPlan(), keyLog())
	srv := httptest.NewServer(ProofsFileHandler(r))
	defer srv.Close()
	var in []gateway.ProofIn
	for _, e := range validFiling() {
		in = append(in, gateway.ProofIn{Criterion: e.Criterion, Path: e.Path, Suite: e.Suite, Name: e.Name, Code: e.Code, Artifact: e.Artifact})
	}
	f := &gateway.Factoryd{BaseURL: srv.URL, HTTP: srv.Client()}
	got := filingAtMain(t, kube, 0, fitLines(t), func() (gateway.ProofsFiled, error) { return f.FileProofs(context.Background(), "t-prove", in) })
	if !reflect.DeepEqual(got, gateway.ProofsFiled{Filing: 1, Left: 2}) {
		t.Fatalf("filed = %+v", got)
	}
	rows, _ := store.PlanProofs(context.Background(), "t-plan")
	if len(rows) != 4 || rows[3].Artifact != "reads_calm.html" || rows[3].Criterion != "reads_calm" || rows[0].Code != "package key_log" {
		t.Fatalf("rows = %+v", rows)
	}
	if _, err := f.FileProofs(context.Background(), "t-none", in); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("an unknown task = %v, want factoryd's 404", err)
	}
}

// The guide is the plan's own values: its spec, one line per criterion and
// hold-out, the foundation's brief. It holds no opening and no rule.
func TestProverGuideHoldsTheCriteriaAndTheFoundation(t *testing.T) {
	foundation := proverPlan().Cards[0]
	g := proverGuide(proverPlan(), []PlanProof{keyLog()}, &foundation)
	if !strings.HasPrefix(g, "Spec: ") || strings.HasSuffix(g, "\n") {
		t.Fatalf("guide = %q", g)
	}
	for _, want := range []string{
		"Spec: Sizes over the bound are refused, and every key turn is logged.\nGlossary:\n- bound: the largest size a request may name\n",
		"- size_bound (test): A size over the bound is refused. Inputs: POST /api/sizes with 3.75 against a bound of 3.5. Expected: 400 and no row in the store.\n",
		"- door (test): A door opens for its key. Inputs: POST /doors/1/open with key 7. Expected: 200.\n",
		"- reads_calm (judgement): The sizes page reads calm. The artifact shows: the sizes page with three sizes. Write it to $CHECK_ARTIFACTS/reads_calm.<ext>.\n",
		"- key_log (hold-out, kind test): Every key turn lands in the log. Inputs: three turns of key 7. Expected: three log rows.\n",
		"The foundation card foundation is on main. Its brief named the contracts every card builds on; read them there:\nLay out internal/server.New, ",
	} {
		if !strings.Contains(g, want) {
			t.Errorf("guide lacks %q:\n%s", want, g)
		}
	}
	for _, leak := range []string{"all_green", "Does the page read calm", "You are the prover", "How to work", "file_proofs"} {
		if strings.Contains(g, leak) {
			t.Errorf("guide holds %q", leak)
		}
	}
	human := Plan{Criteria: []PlanCriterion{{ID: "pages_ok", Kind: CriterionHuman, Claim: "The pages look right.", Evidence: "a screenshot of each page"}}}
	if g := proverGuide(human, nil, nil); strings.Contains(g, "The foundation card") || strings.Contains(g, "Spec:") ||
		!strings.Contains(g, "- pages_ok (human): The pages look right. The artifact shows: a screenshot of each page. Write it to $CHECK_ARTIFACTS/pages_ok.<ext>.") {
		t.Fatalf("guide without a foundation or a spec = %q", g)
	}
}

// A run at main reads as its outcome, a judgement's or a human's test
// that wrote no artifact as no artifact. It fits a proof of kind test when
// it failed, one of kind judgement or human when it failed or passed with
// its artifact. Its output is the failure's message, else the tail of the
// check's output, else the message that says why the run has no report.
func TestReadAtMain(t *testing.T) {
	html := map[string][]byte{"a.html": []byte("<p>")}
	for name, tc := range map[string]struct {
		kind     string
		o        proofOutcome
		run      harness.ProofRun
		artifact string
		want     atMain
		fits     bool
	}{
		"a test that fails": {CriterionTest, proofOutcome{proofFailed, "Failed\nwant 400"}, harness.ProofRun{Output: "--- FAIL: TestA"}, "",
			atMain{proofFailed, "Failed\nwant 400"}, true},
		"a test that passes": {CriterionTest, proofOutcome{proofPassed, ""}, harness.ProofRun{Output: "ok  \t./proofs/a\t0.01s"}, "",
			atMain{proofPassed, "ok  \t./proofs/a\t0.01s"}, false},
		"a test that does not build": {CriterionTest, proofOutcome{proofMissing, "no test TestA: [build failed]"},
			harness.ProofRun{Output: "a_test.go:5:2: undefined: server.New\nFAIL\t./proofs/a [build failed]"}, "",
			atMain{proofMissing, "a_test.go:5:2: undefined: server.New\nFAIL\t./proofs/a [build failed]"}, false},
		"a test that is skipped": {CriterionTest, proofOutcome{proofSkipped, "no database"}, harness.ProofRun{Output: "--- SKIP: TestA"}, "",
			atMain{proofSkipped, "no database"}, false},
		"a run with no report": {CriterionTest, proofOutcome{proofNoReport, "check test wrote no report (exit 2)"}, harness.ProofRun{}, "",
			atMain{proofNoReport, "check test wrote no report (exit 2)"}, false},
		"a judgement with its artifact": {CriterionJudgement, proofOutcome{proofPassed, ""}, harness.ProofRun{Artifacts: html, Output: "ok"}, "a.html",
			atMain{proofPassed, "ok"}, true},
		"a judgement that fails with its artifact": {CriterionJudgement, proofOutcome{proofFailed, "Failed"}, harness.ProofRun{Artifacts: html}, "a.html",
			atMain{proofFailed, "Failed"}, true},
		"a judgement without its artifact": {CriterionJudgement, proofOutcome{proofPassed, ""}, harness.ProofRun{Output: "ok"}, "a.html",
			atMain{proofNoArtifact, "ok"}, false},
		"a human's test of another artifact": {CriterionHuman, proofOutcome{proofFailed, "Failed"}, harness.ProofRun{Artifacts: html}, "a.png",
			atMain{proofNoArtifact, "Failed"}, false},
		"a test its own timeout ended": {CriterionTest, proofOutcome{proofNoReport, "check test wrote no report (exit -1)"},
			harness.ProofRun{Started: true, TimedOut: true, Exit: -1, Output: "=== RUN   TestA\n(timed out after 10m0s)"}, "",
			atMain{proofTimedOut, "=== RUN   TestA\n(timed out after 10m0s)"}, false},
		"a test the run's budget cut": {CriterionTest, proofOutcome{proofNoReport, "check test wrote no report (exit -1)"},
			harness.ProofRun{TimedOut: true, Exit: -1, Output: "go: downloading x\n(the run's 35m0s ran out)"}, "",
			atMain{proofTimedOut, "go: downloading x\n(the run's 35m0s ran out)"}, false},
		"a judgement the run's budget never reached": {CriterionJudgement, proofOutcome{proofNoReport, "check test wrote no report (exit -1)"},
			harness.ProofRun{TimedOut: true, Exit: -1, Output: "proofs mode: the run's 35m0s ran out before this entry"}, "a.html",
			atMain{proofTimedOut, "proofs mode: the run's 35m0s ran out before this entry"}, false},
	} {
		got := readAtMain(tc.kind, tc.o, tc.run, tc.artifact)
		if got != tc.want || got.fits(tc.kind) != tc.fits {
			t.Errorf("%s: readAtMain = %+v (fits %v), want %+v (fits %v)", name, got, got.fits(tc.kind), tc.want, tc.fits)
		}
	}
}

// The run at main decides each proof: one that fits its kind stands, a
// test of kind test that passes is refused in every filing, and an unclear
// result goes back to the prover with its output, except in the last
// filing, which keeps it flagged. Every row keeps its run; the timeline's
// refusal names a hold-out by its entry id and holds no output.
func TestJudgeAtMain(t *testing.T) {
	due := []proofDue{{"size_bound", CriterionTest, 0}, {"door", CriterionTest, 0}, {"reads_calm", CriterionJudgement, 0}, {"key_log", CriterionTest, 4}}
	rows := func() []PlanProof {
		return []PlanProof{{Name: "TestSizeBound"}, {Name: "TestDoor"}, {Name: "TestReadsCalm", Artifact: "reads_calm.html"}, {Idx: 4, Name: "TestKeyLog"}}
	}
	ran := []atMain{{proofFailed, redMessage}, {proofPassed, "ok"}, {proofNoArtifact, "ok"}, {proofMissing, "undefined: server.New"}}
	passed := proofFinding{
		text: "file_proofs: door: TestDoor passed at main m0, so it proves nothing. A proof of kind test must fail at main, where the feature is not built yet. " +
			"Change the test so that it fails until the feature is built.",
		logged: "file_proofs: door: passed at main m0"}
	filed := rows()
	got := judgeAtMain(due, filed, ran, "m0", false)
	want := []proofFinding{passed,
		{text: "file_proofs: reads_calm: the run of TestReadsCalm at main m0 has the result \"no artifact\": the test wrote no artifact under CHECK_ARTIFACTS. " +
			"A proof of kind judgement must run to a verdict at main and write its artifact reads_calm.html. Its output:\n```\nok\n```\n" +
			"If the test is wrong, correct it and file again. If the test is right, file it again unchanged. The last filing stores it with this result and its output.",
			logged: "file_proofs: reads_calm: no artifact at main m0"},
		{text: "file_proofs: key_log: the run of TestKeyLog at main m0 has the result \"missing\": the report holds no test of that name, " +
			"as when the package does not build. A proof of kind test must fail at main. Its output:\n" +
			"```\nundefined: server.New\n```\n" +
			"If the test is wrong, correct it and file again. If the test is right, file it again unchanged. The last filing stores it with this result and its output.",
			logged: "file_proofs: holdout-4: missing at main m0"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("findings =\n%q\nwant\n%q", got, want)
	}
	for i, pp := range filed {
		if pp.Result != ran[i].result || pp.Output != ran[i].output || pp.Flag != "" {
			t.Errorf("row %d = %+v, want its run and no flag", i, pp)
		}
	}
	filed = rows()
	if got := judgeAtMain(due, filed, ran, "m0", true); len(got) != 0 {
		t.Fatalf("the last filing's findings = %q, want none", got)
	}
	var stored []string
	for _, pp := range filed {
		stored = append(stored, pp.Result+" "+pp.Flag)
	}
	if want := []string{"failed ", "passed unrunnable", "no artifact unrunnable", "missing unrunnable"}; !slices.Equal(stored, want) {
		t.Fatalf("the last filing's results and flags = %q, want %q", stored, want)
	}
}

// A run that hit its budget is unclear: its test goes back to the prover
// with its output. A runner pod that did not start ran no test: one
// finding says why and that the tests are not at fault. The last filing
// stores both flagged, each under its result.
func TestJudgeAtMainTypesTimedOutAndNotRun(t *testing.T) {
	due := []proofDue{{"size_bound", CriterionTest, 0}, {"reads_calm", CriterionJudgement, 0}}
	rows := func() []PlanProof {
		return []PlanProof{{Name: "TestSizeBound"}, {Name: "TestReadsCalm", Artifact: "reads_calm.html"}}
	}
	const cut = "proofs mode: the run's 35m0s ran out before this entry"
	timedOut := []atMain{{proofFailed, redMessage}, {proofTimedOut, cut}}
	got := judgeAtMain(due, rows(), timedOut, "m0", false)
	want := []proofFinding{{
		text: "file_proofs: reads_calm: the run of TestReadsCalm at main m0 has the result \"timed out\": the run ran out of time before the test ended. " +
			"A proof of kind judgement must run to a verdict at main and write its artifact reads_calm.html. Its output:\n```\n" + cut + "\n```\n" +
			"If the test is wrong, correct it and file again. If the test is right, file it again unchanged. The last filing stores it with this result and its output.",
		logged: "file_proofs: reads_calm: timed out at main m0"}}
	if !slices.Equal(got, want) {
		t.Fatalf("a run that timed out = %q, want %q", got, want)
	}
	const why = "the runner pod waited 10m0s to start, for a node or its image, and did not start"
	notRun := []atMain{{proofNotRun, why}, {proofNotRun, why}}
	got = judgeAtMain(due, rows(), notRun, "m0", false)
	want = []proofFinding{{
		text: "file_proofs: no test ran at main m0: " + why + ". The tests are not at fault: file them again unchanged. " +
			"The last filing stores them with the result \"not run\".",
		logged: "file_proofs: not run at main m0"}}
	if !slices.Equal(got, want) {
		t.Fatalf("a run that did not start = %q, want %q", got, want)
	}
	for name, ran := range map[string][]atMain{"timed out": timedOut, "not run": notRun} {
		filed := rows()
		if got := judgeAtMain(due, filed, ran, "m0", true); len(got) != 0 {
			t.Fatalf("%s: the last filing's findings = %q, want none", name, got)
		}
		for i, pp := range filed {
			if pp.Result != ran[i].result || pp.Output != ran[i].output || (pp.Flag == "") != (ran[i].result == proofFailed) {
				t.Errorf("%s: the last filing's row %d = %+v, want its run, flagged unless it failed", name, i, pp)
			}
		}
	}
}

// The filing's tests run at main in one runner pod in the session's
// namespace, posted their list, fetched at main's head and checked out at
// the commit the session read, its budget the gate's inside the session's
// time left less the pod's start. A test that passes there is refused and
// nothing is filed; a test that does not build goes back with its
// compiler's lines. The third filing stores every row: that one and a
// test that passes there flagged, each with its result and output.
func TestFileProofsRunsEachTestAtMain(t *testing.T) {
	kube := newFakeKube()
	r, hub, store := newProverRunner(t, proverTask(), kube, &fakeObjectStore{})
	hub.mainHead = "m1"
	worker := proofsWorker(t, r)
	liveProver(t, r, kube)
	seedProver(t, store, proverPlan(), keyLog())
	green := proofLines(redRun(t, "size_bound", "TestSizeBound"), harness.ProofRun{ID: "door", Report: junitGz(t, wrap(`<testcase name="TestDoor"></testcase>`))},
		harness.ProofRun{ID: "reads_calm", Report: junitGz(t, wrap(`<testcase name="TestReadsCalm"></testcase>`)),
			Artifacts: map[string][]byte{"reads_calm.html": []byte("<p>")}},
		redRun(t, "holdout-4", "TestKeyLog"))
	got := fileAtMain(t, r, kube, 0, validFiling(), green)
	want := ProofsFiled{Filing: 1, Left: 2, Findings: []string{"file_proofs: door: TestDoor passed at main m0, so it proves nothing. " +
		"A proof of kind test must fail at main, where the feature is not built yet. Change the test so that it fails until the feature is built."}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("a filing with a test that passes = %+v, want %+v", got, want)
	}
	pod := kube.podAt(0)
	if pod.ns != r.agentNamespace("t-prove") || podEnv(pod)["MODE"] != "proofs" {
		t.Fatalf("pod %s with env %v, want the proofs pod in the session's namespace", pod.ns, podEnv(pod))
	}
	fetch := containerEnv(initContainer(t, pod.spec["spec"].(map[string]any), "fetch"))
	if fetch["PR_REF"] != "m1" || fetch["REPO_SHA"] != "m1" || fetch["CHECKOUT_SHA"] != "m0" {
		t.Fatalf("fetch env = %v, want main's head m1 fetched by itself, checked out at m0", fetch)
	}
	if budget := podEnv(pod)["PROOFS_BUDGET"]; budget != "2100" {
		t.Fatalf("PROOFS_BUDGET = %s, want the gate's 35 minutes, inside the session's hour less the start's 2 minutes", budget)
	}
	var list []harness.Proof
	if len(worker.lists) != 1 || json.Unmarshal([]byte(worker.lists[0]), &list) != nil || len(list) != 4 || list[1].ID != "door" || list[3].ID != "holdout-4" {
		t.Fatalf("posted lists = %q", worker.lists)
	}
	if rows, _ := store.PlanProofs(context.Background(), "t-plan"); len(rows) != 1 || rows[0].State != ProofOkayed {
		t.Fatalf("rows = %+v, want the hold-out alone, okayed", rows)
	}
	broken := proofLines(redRun(t, "size_bound", "TestSizeBound"), redRun(t, "door", "TestDoor"),
		harness.ProofRun{ID: "reads_calm", Report: junitGz(t, wrap(`<testcase name="TestReadsCalm"></testcase>`)),
			Artifacts: map[string][]byte{"reads_calm.html": []byte("<p>")}},
		harness.ProofRun{ID: "holdout-4", Exit: 1, Report: junitGz(t, wrap(`<testcase classname="" name="TestMain"><failure message="Failed">FAIL&#x9;x/key_log [build failed]&#xA;</failure></testcase>`)),
			Output: "# x/key_log [x/key_log.test]\nproofs/key_log/key_log_test.go:5:2: undefined: keys.Log\nFAIL\tx/key_log [build failed]\n"})
	got = fileAtMain(t, r, kube, 1, validFiling(), broken)
	const output = "# x/key_log [x/key_log.test]\nproofs/key_log/key_log_test.go:5:2: undefined: keys.Log\nFAIL\tx/key_log [build failed]\n"
	want = ProofsFiled{Filing: 2, Left: 1, Findings: []string{"file_proofs: key_log: the run of TestKeyLog at main m0 has the result \"missing\": " +
		"the report holds no test of that name, as when the package does not build. A proof of kind test must fail at main. Its output:\n```\n" + strings.TrimSuffix(output, "\n") + "\n```\n" +
		"If the test is wrong, correct it and file again. If the test is right, file it again unchanged. The last filing stores it with this result and its output."}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("a filing with a test that does not build = %+v, want %+v", got, want)
	}
	brokenAndGreen := proofLines(redRun(t, "size_bound", "TestSizeBound"), harness.ProofRun{ID: "door", Report: junitGz(t, wrap(`<testcase name="TestDoor"></testcase>`))},
		harness.ProofRun{ID: "reads_calm", Report: junitGz(t, wrap(`<testcase name="TestReadsCalm"></testcase>`)),
			Artifacts: map[string][]byte{"reads_calm.html": []byte("<p>")}},
		harness.ProofRun{ID: "holdout-4", Exit: 1, Report: junitGz(t, wrap(`<testcase classname="" name="TestMain"><failure message="Failed">FAIL&#x9;x/key_log [build failed]&#xA;</failure></testcase>`)),
			Output: output})
	if got := fileAtMain(t, r, kube, 2, validFiling(), brokenAndGreen); !reflect.DeepEqual(got, ProofsFiled{Filing: 3, Left: 0}) {
		t.Fatalf("the third filing = %+v, want it to stand", got)
	}
	rows, _ := store.PlanProofs(context.Background(), "t-plan")
	var at []string
	for _, pp := range rows {
		at = append(at, pp.ID+" "+pp.State+" "+pp.Result+" "+pp.Flag)
	}
	if want := []string{"key_log filed missing unrunnable", "size_bound filed failed ", "door filed passed unrunnable", "reads_calm filed passed "}; !slices.Equal(at, want) {
		t.Fatalf("rows = %q, want %q", at, want)
	}
	if rows[0].Output != output {
		t.Fatalf("the hold-out's output = %q, want %q", rows[0].Output, output)
	}
	refusals := planEvents(store, EventProofsFiled)[0].Detail["refusals"]
	if got, want := string(mustJSON(refusals)), `["file_proofs: door: passed at main m0"]`; got != want {
		t.Fatalf("the first filing's refusals = %s, want %s", got, want)
	}
}

// A runner pod that ended before it reported every test counts no
// filing and files nothing: the refusal says how far it came, and the
// prover files again.
func TestFileProofsCountsNoFilingWhoseRunDidNotFinish(t *testing.T) {
	kube := newFakeKube()
	r, _, store := newProverRunner(t, proverTask(), kube, &fakeObjectStore{})
	proofsWorker(t, r)
	liveProver(t, r, kube)
	seedProver(t, store, proverPlan(), keyLog())
	lines := strings.Split(fitLines(t), "\n")
	got := fileAtMain(t, r, kube, 0, validFiling(), strings.Join(lines[:len(lines)-2], "\n"))
	want := ProofsFiled{Left: 3, Findings: []string{"file_proofs: the run at main did not finish: the runner pod ended before it reported every test (1 of 4 unreported). " +
		"This filing does not count: file it again."}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("filed = %+v, want %+v", got, want)
	}
	if rows, _ := store.PlanProofs(context.Background(), "t-plan"); len(rows) != 1 || rows[0].State != ProofOkayed {
		t.Fatalf("rows = %+v, want the hold-out alone, okayed", rows)
	}
	if n := len(planEvents(store, EventProofsFiled)); n != 0 {
		t.Fatalf("proofs_filed events = %d, want none", n)
	}
}

// A session that ends during its filing's run at main files nothing: the
// run stops and its pod is deleted. A task with no live session runs no
// test, nor does a session whose deadline leaves no time for the run.
func TestFileProofsStopsWithItsSession(t *testing.T) {
	kube := newFakeKube()
	r, _, store := newProverRunner(t, proverTask(), kube, &fakeObjectStore{})
	proofsWorker(t, r)
	seedProver(t, store, proverPlan(), keyLog())
	if got, err := r.FileProofs(context.Background(), "t-prove", validFiling()); err != nil || !reflect.DeepEqual(got, ProofsFiled{Findings: []string{
		"file_proofs: the task has no session running in factoryd, so no test runs at main: end the session"}}) || len(kube.podOrder) != 0 {
		t.Fatalf("filed with no live session = %+v, %v, %d pods", got, err, len(kube.podOrder))
	}
	if err := kube.CreateNamespace(context.Background(), r.agentNamespace("t-prove"), nil); err != nil {
		t.Fatal(err)
	}
	_, end := r.liveSession("t-prove", sessionWorker{deadline: time.Now().Add(90 * time.Second)})
	if got, err := r.FileProofs(context.Background(), "t-prove", validFiling()); err != nil || !reflect.DeepEqual(got, ProofsFiled{Left: 3, Findings: []string{
		"file_proofs: the session ends in 1m30s, before a run at main could start and report: end the session"}}) || len(kube.podOrder) != 0 {
		t.Fatalf("filed near the session's deadline = %+v, %v, %d pods", got, err, len(kube.podOrder))
	}
	end()
	_, end = r.liveSession("t-prove", sessionWorker{deadline: time.Now().Add(time.Hour)})
	type filed struct {
		res ProofsFiled
		err error
	}
	ch := make(chan filed, 1)
	go func() {
		res, err := r.FileProofs(context.Background(), "t-prove", validFiling())
		ch <- filed{res, err}
	}()
	awaitPods(t, kube, nil, 1)
	end()
	f := <-ch
	if f.err != nil || !reflect.DeepEqual(f.res, ProofsFiled{Findings: []string{"file_proofs: the session ended during the run at main, so nothing is filed"}}) {
		t.Fatalf("filed = %+v, %v; want the run ended with the session", f.res, f.err)
	}
	if len(kube.deletedPods) != 1 || !strings.HasSuffix(kube.deletedPods[0], "/"+kube.podAt(0).name) {
		t.Fatalf("deleted pods = %q, want the run's", kube.deletedPods)
	}
	if rows, _ := store.PlanProofs(context.Background(), "t-plan"); len(rows) != 1 || rows[0].State != ProofOkayed {
		t.Fatalf("rows = %+v, want the hold-out alone, okayed", rows)
	}
	if n := len(planEvents(store, EventProofsFiled)); n != 0 {
		t.Fatalf("proofs_filed events = %d, want none", n)
	}
}

// A file_proofs call waits on its run at main up to its wait. A run that
// goes on past it answers that it still runs, and a call with the same
// tests waits on that run again, with no second pod: the run files once.
// Its answer given, a call with the same tests is the next filing.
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

// A call with other tests ends the run in flight, which counts no filing
// and whose pod is deleted, and runs its own tests: its answer says it
// replaced a run. The call that waited on the ended run hears so.
func TestFileProofsWithOtherTestsEndsTheRunInFlight(t *testing.T) {
	kube := newFakeKube()
	r, _, store := newProverRunner(t, proverTask(), kube, &fakeObjectStore{})
	worker := proofsWorker(t, r)
	liveProver(t, r, kube)
	seedProver(t, store, proverPlan(), keyLog())
	first := make(chan ProofsFiled, 1)
	go func() {
		res, err := r.FileProofs(context.Background(), "t-prove", validFiling())
		if err != nil {
			t.Error(err)
		}
		first <- res
	}()
	awaitPods(t, kube, nil, 1)
	kube.scriptPods(0, hangLogs)
	other := validFiling()
	other[1].Code = "package door // v2"
	if got := fileAtMain(t, r, kube, 1, other, fitLines(t)); !reflect.DeepEqual(got, ProofsFiled{Filing: 1, Left: 2, Replaced: true}) {
		t.Fatalf("the call with other tests = %+v, want filing 1 standing, the earlier run replaced", got)
	}
	if got, want := <-first, (ProofsFiled{Left: 3, Findings: []string{"file_proofs: a later call with other tests ended the run of these tests at main, so they are not filed"}}); !reflect.DeepEqual(got, want) {
		t.Fatalf("the call whose run was ended = %+v, want %+v", got, want)
	}
	if len(kube.deletedPods) != 1 || !strings.HasSuffix(kube.deletedPods[0], "/"+kube.podAt(0).name) {
		t.Fatalf("deleted pods = %q, want the ended run's", kube.deletedPods)
	}
	var list []harness.Proof
	if len(worker.lists) != 2 || json.Unmarshal([]byte(worker.lists[1]), &list) != nil || list[1].File == nil || list[1].File.Content != "package door // v2" {
		t.Fatalf("posted lists = %q, want the other tests second", worker.lists)
	}
	if events := planEvents(store, EventProofsFiled); len(events) != 1 || events[0].Detail["filing"] != 1 {
		t.Fatalf("proofs_filed events = %+v, want filing 1 alone", events)
	}
}

// A runner pod that cannot start runs no test: the cluster refuses it, as
// the namespace's quota does, or it waits for a node past its start's
// allowance and is deleted, or its fetch fails. Each filing counts, its
// answer says no test ran and why, and the last stores every test under
// the result "not run", flagged.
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

// A run that hits its budget times out the test it cut and each test it
// did not reach, as the worker reports them, and a test its own timeout
// ended: a test that ran keeps its result. They go back to the prover as
// unclear, and the last filing stores them flagged, each under the result
// "timed out".
func TestFileProofsTypesTheTestsARunsBudgetCut(t *testing.T) {
	kube := newFakeKube()
	r, _, store := newProverRunner(t, proverTask(), kube, &fakeObjectStore{})
	proofsWorker(t, r)
	liveProver(t, r, kube)
	seedProver(t, store, proverPlan(), keyLog())
	const own, cut, never = "=== RUN   TestDoor\n(timed out after 10m0s)", "go: downloading x\n(the run's 35m0s ran out)", "proofs mode: the run's 35m0s ran out before this entry"
	lines := proofLines(redRun(t, "size_bound", "TestSizeBound"),
		harness.ProofRun{ID: "door", Started: true, TimedOut: true, Exit: -1, Output: own},
		harness.ProofRun{ID: "reads_calm", TimedOut: true, Exit: -1, Output: cut},
		harness.ProofRun{ID: "holdout-4", TimedOut: true, Exit: -1, Output: never})
	got := fileAtMain(t, r, kube, 0, validFiling(), lines)
	if got.Filing != 1 || got.Left != 2 || len(got.Findings) != 3 ||
		!strings.HasPrefix(got.Findings[0], "file_proofs: door: the run of TestDoor at main m0 has the result \"timed out\": the run ran out of time before the test ended.") ||
		!strings.HasPrefix(got.Findings[1], "file_proofs: reads_calm: the run of TestReadsCalm at main m0 has the result \"timed out\"") ||
		!strings.HasPrefix(got.Findings[2], "file_proofs: key_log: the run of TestKeyLog at main m0 has the result \"timed out\"") {
		t.Fatalf("filing 1 = %+v, want the three tests that timed out back with their output", got)
	}
	fileOnce(t, r, 2)
	if got := fileAtMain(t, r, kube, 1, validFiling(), lines); !reflect.DeepEqual(got, ProofsFiled{Filing: 3, Left: 0}) {
		t.Fatalf("the last filing = %+v, want it to stand", got)
	}
	rows, _ := store.PlanProofs(context.Background(), "t-plan")
	var at []string
	for _, pp := range rows {
		at = append(at, pp.ID+" "+pp.Result+" "+pp.Flag+" "+pp.Output)
	}
	if want := []string{"key_log timed out unrunnable " + never, "size_bound failed  " + redMessage, "door timed out unrunnable " + own,
		"reads_calm timed out unrunnable " + cut}; !slices.Equal(at, want) {
		t.Fatalf("rows = %q, want %q", at, want)
	}
}

// After a restart factoryd holds no run: the next call starts a new one,
// which first deletes the runner pod the earlier factoryd left and waits
// until it is gone, as the namespace's quota holds one beside the
// session's pod, which stays, as does a runner pod that ended. The filing
// counts once.
func TestFileProofsEndsAnEarlierRunnerPodFirst(t *testing.T) {
	ctx := context.Background()
	kube := newFakeKube()
	r, _, store := newProverRunner(t, proverTask(), kube, &fakeObjectStore{})
	proofsWorker(t, r)
	liveProver(t, r, kube)
	seedProver(t, store, proverPlan(), keyLog())
	ns := r.agentNamespace("t-prove")
	labels := map[string]any{"metadata": map[string]any{"labels": map[string]string{"factory.ai/task": "t-prove"}}}
	for _, name := range []string{"repro-old", "repro-done", gateway.SessionPod + "s1"} {
		if err := kube.CreatePod(ctx, ns, name, labels); err != nil {
			t.Fatal(err)
		}
	}
	kube.podAt(1).phase = "Succeeded"
	var early []string
	kube.mu.Lock()
	kube.onDeletePod = func() {
		go func() {
			time.Sleep(30 * time.Millisecond)
			kube.mu.Lock()
			defer kube.mu.Unlock()
			delete(kube.pods, ns+"/repro-old")
		}()
	}
	kube.onCreatePod = func() {
		if _, ok := kube.pods[ns+"/repro-old"]; ok {
			early = append(early, kube.podOrder[len(kube.podOrder)-1].name)
		}
	}
	kube.mu.Unlock()
	if got := fileAtMain(t, r, kube, 3, validFiling(), fitLines(t)); !reflect.DeepEqual(got, ProofsFiled{Filing: 1, Left: 2}) {
		t.Fatalf("the first call after a restart = %+v, want filing 1 standing", got)
	}
	kube.mu.Lock()
	defer kube.mu.Unlock()
	if !slices.Equal(kube.deletedPods, []string{ns + "/repro-old"}) || len(early) != 0 {
		t.Fatalf("deleted pods %q, pods created while repro-old was there %q; want repro-old deleted and gone first", kube.deletedPods, early)
	}
	if n := len(planEvents(store, EventProofsFiled)); n != 1 {
		t.Fatalf("proofs_filed events = %d, want one", n)
	}
}

// A pod beside the session's that does not end within the wait, as a
// runner pod that outlives its grace or the session's earlier pod still
// ending, leaves no room for a runner pod: the filing runs no test and
// says which pod. factoryd deletes a runner pod, never a session's.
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

// The prover's report session gets its guide and writes its role on its
// lines; its filing runs at main during the session, in a pod beside the
// session's. Its summary is factoryd's words, never the model's last
// message, and the store after the session starts no pod.
func TestRunReportOfTheProverHandsTheSessionItsGuideAndRole(t *testing.T) {
	kube := newFakeKube()
	objects := &fakeObjectStore{}
	r, _, store := newProverRunner(t, proverTask(), kube, objects)
	proofsWorker(t, r)
	seedProver(t, store, proverPlan(), keyLog())
	ctx := context.Background()
	if err := store.CreateTask(ctx, Task{ID: "t-found", Status: "done", Repository: "sf/r", Kind: "agent", Source: SourcePlan, Parent: "t-plan",
		PlanKey: "foundation", Track: policy.TrackDirect, MergeCommit: "f1"}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error)
	go func() {
		_, err := execActivity(t, r, ActivityRunReport, "t-prove", "factory/small")
		done <- err
	}()
	awaitPod(t, kube, done)
	for _, _, live := r.sessionEnd("t-prove"); !live; _, _, live = r.sessionEnd("t-prove") {
		select {
		case err := <-done:
			t.Fatalf("the activity ended before its session ran: %v", err)
		case <-time.After(5 * time.Millisecond):
		}
	}
	if got := fileAtMain(t, r, kube, 1, validFiling(), fitLines(t)); len(got.Findings) != 0 {
		t.Fatalf("the filing = %+v", got)
	}
	if ns, name, _ := r.sandboxPod("t-prove"); ns+"/"+name != kube.podAt(0).ns+"/"+kube.podAt(0).name {
		t.Fatalf("the sandbox pod named = %s/%s, want the session's", ns, name)
	}
	const last = "filed four proofs: key_log in proofs/key_log, package key_log"
	kube.scriptPods(0, envLine(harness.Event{Kind: harness.EventFinished, Time: time.Now(), Detail: map[string]any{"success": true, "summary": last}})+
		"\n"+resultLine(true, last))
	if err := <-done; err != nil {
		t.Fatalf("RunReport: %v", err)
	}
	if guide := podEnv(kube.podAt(0))["REPORT_GUIDE"]; !strings.Contains(guide, "- size_bound (test): ") || strings.Contains(guide, "You are the prover") {
		t.Fatalf("REPORT_GUIDE = %q", guide)
	}
	if len(kube.podOrder) != 2 {
		t.Fatalf("pods = %d, want the session's and its filing's run", len(kube.podOrder))
	}
	for _, step := range []string{"session_start", "session_end"} {
		if role := timelineStep(t, objects, "t-prove", step)["role"]; role != "prover" {
			t.Errorf("%s role = %v, want prover", step, role)
		}
	}
	const summary = "filed 4 proofs, filing 1"
	if got, _, _ := store.Task(ctx, "t-prove"); got.AgentSummary != summary {
		t.Fatalf("AgentSummary = %q, want %q", got.AgentSummary, summary)
	}
	if got := timelineStep(t, objects, "t-prove", "session_end")["summary"]; got != summary {
		t.Fatalf("session_end summary = %v, want %q", got, summary)
	}
	b, _ := objects.Get(ctx, "sessions/t-prove/timeline.jsonl")
	if strings.Contains(string(b), `"step":"report"`) || strings.Contains(string(b), "key_log") || strings.Contains(string(b), "four proofs") {
		t.Fatalf("the prover's timeline holds a report line or the model's words: %s", b)
	}
	if n := len(planEvents(store, EventProofsStored)); n != 1 {
		t.Fatalf("proofs_stored events = %d, want 1", n)
	}
}

// After the session the last accepted filing's rows are stored as filed,
// each with its run at main and its flag, with no pod. A retry stores
// nothing twice.
func TestRunReportOfTheProverStoresTheFiling(t *testing.T) {
	kube := newFakeKube()
	task := proverTask()
	task.AgentSummary = "filed 4 proofs, filing 3"
	r, _, store := newProverRunner(t, task, kube, &fakeObjectStore{})
	filed := func(idx int, e FiledProof) PlanProof {
		return PlanProof{Idx: idx, Round: 1, ID: e.Criterion, Origin: ProofOriginCriterion, Criterion: e.Criterion, State: ProofFiled,
			Path: e.Path, Suite: e.Suite, Name: e.Name, Code: e.Code, Artifact: e.Artifact, Result: proofFailed, Output: redMessage}
	}
	f := validFiling()
	hold := keyLog()
	hold.State, hold.Path, hold.Suite, hold.Name, hold.Code = ProofFiled, f[3].Path, f[3].Suite, f[3].Name, f[3].Code
	hold.Result, hold.Output, hold.Flag = proofMissing, "undefined: keys.Log", ProofFlagUnrunnable
	seedProver(t, store, proverPlan(), filed(1, f[0]), filed(2, f[2]), filed(3, f[1]), hold)
	if _, err := execActivity(t, r, ActivityRunReport, "t-prove", "factory/small"); err != nil {
		t.Fatalf("RunReport: %v", err)
	}
	if len(kube.podOrder) != 0 {
		t.Fatalf("pods = %d, want none", len(kube.podOrder))
	}
	rows, _ := store.PlanProofs(context.Background(), "t-plan")
	var got []string
	for _, pp := range rows {
		got = append(got, pp.ID+" "+pp.State+" "+pp.Result+" "+pp.Flag)
	}
	if want := []string{"size_bound stored failed ", "reads_calm stored failed ", "door stored failed ", "key_log stored missing unrunnable"}; !slices.Equal(got, want) {
		t.Fatalf("rows = %q, want %q", got, want)
	}
	stored := planEvents(store, EventProofsStored)
	if len(stored) != 1 {
		t.Fatalf("proofs_stored = %+v", stored)
	}
	if got, want := string(mustJSON(stored[0].Detail)), `{"commit":"m0","flagged":[{"criterion":"holdout-4","flag":"unrunnable"}],`+
		`"prover":"t-prove","stored":["size_bound","reads_calm","door","holdout-4"]}`; got != want {
		t.Fatalf("proofs_stored = %s, want %s", got, want)
	}
	if _, err := execActivity(t, r, ActivityRunReport, "t-prove", "factory/small"); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if len(planEvents(store, EventProofsStored)) != 1 {
		t.Fatalf("proofs_stored %d after the retry; want one", len(planEvents(store, EventProofsStored)))
	}
}

// A store that went through before its event landed is not stored twice:
// the retry finds no filed row, stored ones, and ends with no pod.
func TestRunReportOfTheProverKeepsAStoreWhoseEventDidNotLand(t *testing.T) {
	kube := newFakeKube()
	task := proverTask()
	task.AgentSummary = "filed one proof"
	r, _, store := newProverRunner(t, task, kube, &fakeObjectStore{})
	row := PlanProof{Idx: 1, Round: 1, ID: "size_bound", Origin: ProofOriginCriterion, Criterion: "size_bound", State: ProofStored,
		Path: "proofs/size_bound/size_bound_test.go", Suite: "./proofs/size_bound", Name: "TestSizeBound", Code: "package size_bound"}
	seedProver(t, store, proverPlan(), row)
	if _, err := execActivity(t, r, ActivityRunReport, "t-prove", "factory/small"); err != nil || len(kube.podOrder) != 0 {
		t.Fatalf("err %v, pods %d; want none", err, len(kube.podOrder))
	}
}

// A prover that filed nothing fails in factoryd's words, with no pod.
func TestRunReportOfTheProverWithoutAFilingFails(t *testing.T) {
	kube := newFakeKube()
	task := proverTask()
	task.AgentSummary = "the prover filed no proofs"
	r, _, store := newProverRunner(t, task, kube, &fakeObjectStore{})
	seedProver(t, store, proverPlan(), keyLog())
	_, err := execActivity(t, r, ActivityRunReport, "t-prove", "factory/small")
	if err == nil || !isTerminal(err) || errMessage(err) != "the prover filed no proofs" {
		t.Fatalf("err = %v, want the terminal error in factoryd's words", err)
	}
	if len(kube.podOrder) != 0 {
		t.Fatalf("pods = %d, want none", len(kube.podOrder))
	}
}

// A first attempt runs its session. A retry with under 10 minutes left
// goes to the store with a filing that stands, and with none fails,
// naming the times; a retry with time enough runs its session.
func TestProverSessionDueOnAFirstAttemptAndARetry(t *testing.T) {
	ctx := context.Background()
	r, _, store := newProverRunner(t, proverTask(), newFakeKube(), &fakeObjectStore{})
	seedProver(t, store, proverPlan(), keyLog())
	// 5 minutes left once the grace is kept
	bound := time.Now().Add(5*time.Minute + sessionGrace)
	if due, err := r.sessionDue(ctx, proverTask(), 1, bound); err != nil || !due {
		t.Fatalf("the first attempt = %v, %v; want its session", due, err)
	}
	_, err := r.sessionDue(ctx, proverTask(), 2, bound)
	if err == nil || !isTerminal(err) || !strings.Contains(errMessage(err), "left, under the 10m0s a session needs, and no filing stands") {
		t.Fatalf("a retry with no filing = %v", err)
	}
	if due, err := r.sessionDue(ctx, proverTask(), 2, time.Now().Add(40*time.Minute)); err != nil || !due {
		t.Fatalf("a retry with 40 minutes left = %v, %v; want its session", due, err)
	}
	if err := store.FilePlanProofs(ctx, "t-plan", []PlanProof{{Round: 1, ID: "size_bound", Origin: ProofOriginCriterion, Criterion: "size_bound",
		Path: "proofs/size_bound/size_bound_test.go", Suite: "./proofs/size_bound", Name: "TestSizeBound", Code: "package size_bound"}}); err != nil {
		t.Fatal(err)
	}
	if due, err := r.sessionDue(ctx, proverTask(), 2, bound); err != nil || due {
		t.Fatalf("a retry with a filing = %v, %v; want the store alone", due, err)
	}
}

// seedProverCards files t-plan's card tasks for keys, queued, the
// foundation's of status foundation.
func seedProverCards(t *testing.T, store *fakeStore, foundation string, keys ...string) {
	t.Helper()
	for _, k := range keys {
		c := Task{ID: "t-" + k, Status: "queued", Repository: "sf/r", Kind: "agent", Source: SourcePlan, Parent: "t-plan", PlanKey: k, Track: policy.TrackDirect}
		if k == "foundation" {
			c.Status = foundation
		}
		if err := store.CreateTask(context.Background(), c); err != nil {
			t.Fatal(err)
		}
	}
}

// The prover opens once the foundation card is done, merged or not: a
// card done with no push (its work on main already) counts.
func TestProverPassOpensTheProverOnceTheFoundationIsDone(t *testing.T) {
	ctx := context.Background()
	open := planTask()
	open.Status = "done"
	r, _, store := newProverRunner(t, open, newFakeKube(), &fakeObjectStore{})
	seedProver(t, store, proverPlan())
	seedProverCards(t, store, "in-review", "foundation", "sizes", "integration")
	wf := r.cfg.Workflows.(*fakeWorkflows)
	r.proverPass(ctx)
	if _, ok, _ := store.ReportOf(ctx, "t-plan", SourceProver); ok || len(wf.started) != 0 {
		t.Fatalf("a prover before the foundation is done; started %v", wf.started)
	}
	found := store.tasks["t-foundation"]
	found.Status = "done"
	store.tasks["t-foundation"] = found
	r.proverPass(ctx)
	r.proverPass(ctx)
	got, ok, _ := store.ReportOf(ctx, "t-plan", SourceProver)
	if !ok || got.Parent != "t-plan" || !slices.Equal(got.RequiredCapabilities, []string{policy.ClassProver}) || got.Track != policy.TrackDirect ||
		got.SHA != "m0" || got.Status != "queued" || got.Source != SourceProver {
		t.Fatalf("prover = %+v, %v", got, ok)
	}
	if !slices.Equal(wf.started, []string{got.ID}) {
		t.Fatalf("started = %v, want the prover once", wf.started)
	}
}

// The prover waits on the foundation key's card: a foundation card that
// failed into a successor that is done has the prover due, and the
// criteria gate counts the plan's proofs as still to come.
func TestTheProverWaitsOnTheFoundationKeysCard(t *testing.T) {
	ctx := context.Background()
	r, _, store := newProverRunner(t, planTask(), newFakeKube(), &fakeObjectStore{})
	seedProver(t, store, proverPlan())
	seedProverCards(t, store, "failed", "foundation", "sizes", "integration")
	if err := store.CreateSuccessor(ctx, "t-foundation", Task{ID: SuccessorID("t-foundation"), Status: "done", Repository: "sf/r", Kind: "agent",
		Source: SourceSuccessor, Parent: "t-plan", PlanKey: "foundation", Track: policy.TrackDirect}); err != nil {
		t.Fatal(err)
	}
	if due, err := r.proverDue(ctx, planTask()); err != nil || !due {
		t.Fatalf("proverDue = %v, %v; want the prover due once the foundation's successor is done", due, err)
	}
	if pending, err := r.proofsPending(ctx, proverTask(), nil, proverPlan()); err != nil || !pending {
		t.Fatalf("proofsPending = %v, %v; want the proofs still to come", pending, err)
	}
}

func TestProverPassOpensAtConfirmationWithoutAFoundation(t *testing.T) {
	ctx := context.Background()
	r, _, store := newProverRunner(t, planTask(), newFakeKube(), &fakeObjectStore{})
	p := proverPlan()
	p.Cards = p.Cards[1:]
	seedProver(t, store, p)
	seedProverCards(t, store, "", "sizes", "integration")
	r.CriteriaPass(ctx)
	if got, ok, _ := store.ReportOf(ctx, "t-plan", SourceProver); !ok || got.Status != "queued" {
		t.Fatalf("prover = %+v, %v; want one queued on the first pass", got, ok)
	}
}

func TestProverPassLeavesAPlanItCannotServe(t *testing.T) {
	ctx := context.Background()
	r, _, store := newProverRunner(t, planTask(), newFakeKube(), &fakeObjectStore{})
	invariants := proverPlan()
	invariants.Criteria = invariants.Criteria[3:]
	seedProver(t, store, invariants)
	seedProverCards(t, store, "done", "foundation", "sizes", "integration")
	r.proverPass(ctx)
	if _, ok, _ := store.ReportOf(ctx, "t-plan", SourceProver); ok {
		t.Fatal("a prover for a plan that owes no proof")
	}
	seedProver(t, store, proverPlan())
	var logs strings.Builder
	defer log.SetOutput(log.Writer())
	log.SetOutput(&logs)
	r.cfg.Policy = testPolicyVersion
	r.proverPass(ctx)
	if _, ok, _ := store.ReportOf(ctx, "t-plan", SourceProver); ok || len(r.cfg.Workflows.(*fakeWorkflows).started) != 0 {
		t.Fatal("a prover under a policy that cannot run one")
	}
	if want := "prover pass: plan t-plan waits for its prover: the policy has no prover class of session report\n"; !strings.Contains(logs.String(), want) {
		t.Fatalf("logs =\n%s\nwant the line %q", logs.String(), want)
	}
}

// Three refused filings are the limit too, and the refusal says none
// passed.
func TestFileProofsCapNamesNoFilingThatPassed(t *testing.T) {
	kube := newFakeKube()
	r, _, store := newProverRunner(t, proverTask(), kube, &fakeObjectStore{})
	liveProver(t, r, kube)
	seedProver(t, store, proverPlan(), keyLog())
	for range 3 {
		if got, err := r.FileProofs(context.Background(), "t-prove", nil); err != nil || len(got.Findings) == 0 {
			t.Fatalf("a refused filing = %+v, %v", got, err)
		}
	}
	got, err := r.FileProofs(context.Background(), "t-prove", validFiling())
	if want := (ProofsFiled{Filing: 3, Findings: []string{"file_proofs: the third filing was the last, and none passed: end the session"}}); err != nil ||
		!reflect.DeepEqual(got, want) {
		t.Fatalf("the fourth = %+v, %v; want %+v", got, err, want)
	}
}

// A hold-out whose id a later criterion holds is its entry id in the
// prover's brief and filing: the criterion's test never stands for it.
func TestProofsDueNamesAHoldoutACriterionShadowsByItsEntry(t *testing.T) {
	kube := newFakeKube()
	r, _, store := newProverRunner(t, proverTask(), kube, &fakeObjectStore{})
	proofsWorker(t, r)
	liveProver(t, r, kube)
	p := Plan{Summary: "s", Criteria: []PlanCriterion{{ID: "key_log", Kind: CriterionTest, Claim: "A key turn is logged", Inputs: "one turn", Expected: "one row"}}}
	seedProver(t, store, p, keyLog())
	rows, _ := store.PlanProofs(context.Background(), "t-plan")
	if due := proofsDue(p, rows); !reflect.DeepEqual(due, []proofDue{{"key_log", CriterionTest, 0}, {"holdout-4", CriterionTest, 4}}) {
		t.Fatalf("due = %+v", due)
	}
	if g := proverGuide(p, rows, nil); !strings.Contains(g, "- holdout-4 (hold-out, kind test): Every key turn lands in the log.") {
		t.Fatalf("guide = %s", g)
	}
	if got, _ := r.FileProofs(context.Background(), "t-prove", []FiledProof{filedEntry("key_log", "TestKeyLog")}); !slices.Equal(got.Findings, []string{"file_proofs: no proof for holdout-4"}) {
		t.Fatalf("the criterion's test alone = %+v, want the hold-out missing", got)
	}
	hold := filedEntry("holdout-4", "TestHoldout4")
	hold.Path, hold.Suite = "proofs/holdout4/holdout4_test.go", "./proofs/holdout4"
	both := proofLines(redRun(t, "key_log", "TestKeyLog"), redRun(t, "holdout-4", "TestHoldout4"))
	if got := fileAtMain(t, r, kube, 0, []FiledProof{filedEntry("key_log", "TestKeyLog"), hold}, both); len(got.Findings) != 0 {
		t.Fatalf("both = %+v", got)
	}
	rows, _ = store.PlanProofs(context.Background(), "t-plan")
	i := slices.IndexFunc(rows, func(pp PlanProof) bool { return pp.Idx == 4 })
	if i < 0 || rows[i].ID != "key_log" || rows[i].Name != "TestHoldout4" || rows[i].State != ProofFiled {
		t.Fatalf("rows = %+v, want the hold-out's own test on idx 4", rows)
	}
}

// A plan whose criteria are all carried tests (kind test naming their
// suite and their test's name) owes the prover nothing: no proof is due,
// nothing is pending and no prover opens, so a missing test reaches the
// plan only as the criteria gate's finding and row evidence naming it,
// never a proofsNotStored ask. A kind test criterion that names neither
// (filed before a kind test criterion named them) keeps the prover path:
// due, and pending with no row stored.
func TestCarriedTestCriteriaOweTheProverNothing(t *testing.T) {
	ctx := context.Background()
	carried := func(id string) PlanCriterion {
		return PlanCriterion{ID: id, Kind: CriterionTest, Claim: "claim of " + id, Inputs: "inputs of " + id,
			Expected: "expected of " + id, Suite: "internal/doors", Name: "TestDoorOpen"}
	}
	p := Plan{Summary: "s", Criteria: []PlanCriterion{carried("door_open"), carried("group_open")}}
	r, _, store := newProverRunner(t, planTask(), newFakeKube(), &fakeObjectStore{})
	seedProver(t, store, p)
	rows, _ := store.PlanProofs(ctx, "t-plan")
	if due := proofsDue(p, rows); len(due) != 0 {
		t.Fatalf("due = %+v, want none", due)
	}
	if stored, wanted := planProofCounts(p, rows); stored != 0 || wanted != 0 {
		t.Fatalf("counts = %d of %d, want 0 of 0", stored, wanted)
	}
	if due, err := r.proverDue(ctx, planTask()); err != nil || due {
		t.Fatalf("proverDue = %v, %v; want no prover due", due, err)
	}
	if pending, err := r.proofsPending(ctx, proverTask(), rows, p); err != nil || pending {
		t.Fatalf("proofsPending = %v, %v; want no wait for a plan that owes no proof", pending, err)
	}
	r.proverPass(ctx)
	if _, ok, _ := store.ReportOf(ctx, "t-plan", SourceProver); ok {
		t.Fatal("a prover opened for a plan that owes no proof")
	}

	legacy := p
	legacy.Criteria = append(slices.Clone(p.Criteria), PlanCriterion{ID: "legacy_door", Kind: CriterionTest, Claim: "c", Inputs: "i", Expected: "e"})
	if due := proofsDue(legacy, nil); !reflect.DeepEqual(due, []proofDue{{"legacy_door", CriterionTest, 0}}) {
		t.Fatalf("due = %+v, want legacy_door's alone", due)
	}
	if pending, err := r.proofsPending(ctx, proverTask(), nil, legacy); err != nil || !pending {
		t.Fatalf("proofsPending = %v, %v; want the wait for the suiteless criterion", pending, err)
	}
}

// The missing test of an all-carried plan asks for no proof gap: with the
// plan's cards done, its integration card's pull request merged, and its
// one carried criterion's gate row unmet, the
// evidence naming the test, the close check asks the human only as unmet
// work - the ordinary criteria ask - never one that names a stored-proof
// gap.
func TestACarriedTestsMissingTestAsksNoProofGap(t *testing.T) {
	ctx := context.Background()
	s := newFakeStore()
	p := Plan{Summary: "s", Criteria: []PlanCriterion{{ID: "door_open", Kind: CriterionTest, Claim: "a door opens for its key",
		Inputs: "POST /doors/1/open with key 7", Expected: "200", Suite: "internal/doors", Name: "TestDoorOpen"}},
		Cards: []PlanCard{{Key: "integration", Role: RoleIntegration, Title: "t"}}}
	if _, err := s.AddPlanRevision(ctx, "t-plan", mustJSON(p), "sha"); err != nil {
		t.Fatal(err)
	}
	s.tasks["t-plan"] = Task{ID: "t-plan", Repository: "sf/code", IssueNumber: 7, Track: policy.TrackPlan, Kind: "agent", Source: SourceChat, Status: "done"}
	s.tasks["t-int"] = Task{ID: "t-int", Repository: "sf/code", Parent: "t-plan", Source: SourcePlan, PlanKey: "integration", Kind: "agent", Track: policy.TrackDirect, Status: "done",
		PRNumber: 9, MergeCommit: "abc"}
	mergedAtJudgedHead(s, "t-int", time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC))
	if err := s.PutCriteriaVerdicts(ctx, "t-int", CriteriaSourceGate, FactoryDecider, []CriterionVerdict{
		{Criterion: "door_open", Verdict: "unmet", Evidence: "criterion door_open: no test TestDoorOpen in ./internal/doors", Kind: CriterionTest}}); err != nil {
		t.Fatal(err)
	}
	r := &Runner{cfg: RunnerConfig{Policy: proverPolicy}, store: s, forgejo: planIssues(t), timeline: &Timeline{Objects: &fakeObjectStore{}}}
	r.CriteriaPass(ctx)
	pending, _ := s.ApprovalRequests(ctx, "pending")
	if len(pending) != 1 || pending[0].Kind != ApprovalCriteria || pending[0].TaskID != "t-plan" ||
		pending[0].Reason != "criteria not met once every card of the plan ended: door_open" {
		t.Fatalf("pending = %+v, want the one unmet-work ask naming door_open", pending)
	}
}

// The same under the plan close's rule: the integration card closed with
// its pull request unmerged, so no row of its judges main, and the gate
// runs on main's head m1, where the carried test is missing. Its unmet row
// asks the one unmet-work question naming door_open, and the sweep opens
// no prover card for the plan under a policy that runs one: a carried test
// owes the prover nothing.
func TestACarriedTestMissingOnMainAsksNoProofGap(t *testing.T) {
	ctx := context.Background()
	r, s, calls := mainGatePlan(t, nil, integrationAs("closed", 2085, ""), func(_ int, s *fakeStore, taskID string) (CriteriaResult, error) {
		return CriteriaResult{}, s.PutCriteriaVerdicts(ctx, taskID, CriteriaSourceGate, FactoryDecider, []CriterionVerdict{
			{Criterion: "door_open", Verdict: "unmet", Evidence: "criterion door_open: no test TestDoorOpen in ./internal/doors", Kind: CriterionTest}})
	})
	r.cfg.Policy = proverPolicy
	s.criteriaVerdicts["t-int"] = nil
	plan := s.tasks["t-plan"]
	plan.Track = policy.TrackPlan
	s.tasks["t-plan"] = plan
	newRevision(t, s, "t-plan", Plan{Summary: "s", Criteria: []PlanCriterion{{ID: "door_open", Kind: CriterionTest, Claim: "a door opens for its key",
		Inputs: "POST /doors/1/open with key 7", Expected: "200", Suite: "internal/doors", Name: "TestDoorOpen"}},
		Cards: []PlanCard{{Key: "foundation", Role: RoleFeature, Title: "f"}, {Key: "integration", Role: RoleIntegration, Title: "t"}}})
	sweep(ctx, r)
	r.CriteriaPass(ctx)
	if !slices.Equal(*calls, []string{"t-int#0@m1:"}) {
		t.Fatalf("gate calls %v, want the one run on main's head", *calls)
	}
	pending, _ := s.ApprovalRequests(ctx, "pending")
	if len(pending) != 1 || pending[0].Kind != ApprovalCriteria || pending[0].TaskID != "t-plan" ||
		pending[0].Reason != "criteria not met once every card of the plan ended: door_open" {
		t.Fatalf("pending = %+v, want the one unmet-work ask naming door_open", pending)
	}
	for _, task := range s.tasks {
		if task.Source == SourceProver {
			t.Fatalf("prover card %+v, want none: the carried test owes the prover nothing", task)
		}
	}
}

// A closed plan takes no filing and no store: the prover is told why, and
// the store leaves a line that says so, with no pod.
func TestProverStopsAtAClosedPlan(t *testing.T) {
	ctx := context.Background()
	kube := newFakeKube()
	objects := &fakeObjectStore{}
	task := proverTask()
	task.AgentSummary = "filed 1 proof, filing 1"
	r, _, store := newProverRunner(t, task, kube, objects)
	seedProver(t, store, Plan{Summary: "s", Criteria: proverPlan().Criteria[:1]}, PlanProof{Idx: 1, Round: 1, ID: "size_bound", Origin: ProofOriginCriterion,
		Criterion: "size_bound", State: ProofFiled, Path: "proofs/size_bound/size_bound_test.go", Suite: "./proofs/size_bound", Name: "TestSizeBound", Code: "package size_bound"})
	for name, close := range map[string]func(){
		"plan_closed":      func() { store.closed["t-plan"] = time.Now() },
		"a person's close": func() { plan := store.tasks["t-plan"]; plan.Status = "closed"; store.tasks["t-plan"] = plan },
	} {
		delete(store.closed, "t-plan")
		plan := store.tasks["t-plan"]
		plan.Status = "done"
		store.tasks["t-plan"] = plan
		close()
		if got, err := r.FileProofs(ctx, "t-prove", []FiledProof{filedEntry("size_bound", "TestSizeBound")}); err != nil ||
			!slices.Equal(got.Findings, []string{"file_proofs: plan t-plan is closed, so no proof of it is filed: end the session"}) {
			t.Fatalf("%s: the filing = %+v, %v", name, got, err)
		}
		if _, err := execActivity(t, r, ActivityRunReport, "t-prove", "factory/small"); err != nil {
			t.Fatalf("%s: RunReport: %v", name, err)
		}
		if line := timelineStep(t, objects, "t-prove", "proofs_not_stored"); line["reason"] != "plan t-plan is closed" {
			t.Fatalf("%s: line = %v", name, line)
		}
	}
	if len(kube.podOrder) != 0 || len(planEvents(store, EventProofsFiled)) != 0 || len(planEvents(store, EventProofsStored)) != 0 {
		t.Fatalf("pods %d, events %+v; want none", len(kube.podOrder), store.events)
	}
	if rows, _ := store.PlanProofs(ctx, "t-plan"); rows[0].State != ProofFiled {
		t.Fatalf("rows = %+v, want the filing as it was", rows)
	}
}

// A prover whose plan closed before its session runs none: it ends in
// factoryd's words with no pod and a line that says why. A retry of a
// prover that stored its proofs before the plan closed writes no such
// line: the store ran.
func TestProverRunsNoSessionForAClosedPlan(t *testing.T) {
	ctx := context.Background()
	kube := newFakeKube()
	objects := &fakeObjectStore{}
	r, _, store := newProverRunner(t, proverTask(), kube, objects)
	seedProver(t, store, proverPlan(), keyLog())
	store.closed["t-plan"] = time.Now()
	if _, err := execActivity(t, r, ActivityRunReport, "t-prove", "factory/small"); err != nil {
		t.Fatalf("RunReport: %v", err)
	}
	if got, _, _ := store.Task(ctx, "t-prove"); got.AgentSummary != "plan t-plan is closed: no proof of it is stored" || len(kube.podOrder) != 0 {
		t.Fatalf("AgentSummary %q, pods %d; want factoryd's words and no pod", got.AgentSummary, len(kube.podOrder))
	}
	if line := timelineStep(t, objects, "t-prove", "proofs_not_stored"); line["reason"] != "plan t-plan is closed" {
		t.Fatalf("line = %v", line)
	}

	task := proverTask()
	task.ID, task.Parent, task.AgentSummary = "t-prove-s", "t-plan-s", "filed 1 proof, filing 1"
	if err := store.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	plan := planTask()
	plan.ID = "t-plan-s"
	if err := store.CreateTask(ctx, plan); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddPlanRevision(ctx, "t-plan-s", mustJSON(proverPlan()), "sha-s"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PutPlanProofs(ctx, "t-plan-s", 1, []PlanProof{{Idx: 1, ID: "size_bound", Origin: ProofOriginCriterion, Criterion: "size_bound",
		State: ProofStored, Path: "proofs/size_bound/size_bound_test.go", Suite: "./proofs/size_bound", Name: "TestSizeBound", Code: "package size_bound"}}); err != nil {
		t.Fatal(err)
	}
	store.closed["t-plan-s"] = time.Now()
	if _, err := execActivity(t, r, ActivityRunReport, "t-prove-s", "factory/small"); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if b, _ := objects.Get(ctx, "sessions/t-prove-s/timeline.jsonl"); strings.Contains(string(b), "proofs_not_stored") {
		t.Fatalf("a stored plan's retry wrote that nothing was stored: %s", b)
	}
}

// The prover is a report task no work slot bounds: it starts through the
// work bound with every slot of its project taken, and it files no issue.
func TestProverPassStartsTheProverPastTheWorkBound(t *testing.T) {
	ctx := context.Background()
	r, _, store := newProverRunner(t, planTask(), newFakeKube(), &fakeObjectStore{})
	p := proverPlan()
	p.Cards = p.Cards[1:]
	seedProver(t, store, p)
	seedProverCards(t, store, "", "sizes", "integration")
	if err := store.CreateTask(ctx, Task{ID: "t-busy", Status: "running", Repository: "sf/r", Kind: "agent", Source: "webhook", Track: policy.TrackDirect,
		IssueNumber: 9}); err != nil {
		t.Fatal(err)
	}
	rec := &recordingWorkflows{}
	r.cfg.Workflows = BoundedWorkflows{Workflows: rec, Store: store, Policy: func() policy.Tree {
		return policy.Tree{Projects: map[string]policy.ProjectConfig{"r": {Repository: "sf/r", WorkInProgress: 1}}}
	}}
	r.proverPass(ctx)
	got, ok, _ := store.ReportOf(ctx, "t-plan", SourceProver)
	if !ok || got.IssueNumber != 0 || !slices.Equal(rec.starts, []string{got.ID}) {
		t.Fatalf("prover %+v (%v), starts %v; want it started with no issue", got, ok, rec.starts)
	}
	if n, _ := store.CountAdmitted(ctx, "sf/r"); n != 1 {
		t.Fatalf("admitted = %d, want the running card's slot alone", n)
	}
}

// A row's run at main reads as one sentence: a failure as the state a
// proof must show, a pass as nothing proved when the last filing flagged
// it, else as a judgement's run with its artifact; a row with no run
// reads as nothing.
func TestPlanProofAtMainReadsAsASentence(t *testing.T) {
	for _, tc := range []struct {
		result, flag, want string
	}{
		{proofFailed, "", "It failed at main, as a proof must before the work."},
		{proofPassed, "", "It ran at main and wrote its artifact, as it must before the work."},
		{proofPassed, ProofFlagUnrunnable, "It passed at main before the work, so it proves nothing."},
		{proofMissing, ProofFlagUnrunnable, "At main its run found no test of its name, as when the test does not build."},
		{proofSkipped, ProofFlagUnrunnable, "It skipped itself at main."},
		{proofNoReport, ProofFlagUnrunnable, "Its run at main wrote no report."},
		{proofNoArtifact, ProofFlagUnrunnable, "It ran at main but wrote no artifact."},
		{proofTimedOut, ProofFlagUnrunnable, "Its run at main ran out of time."},
		{proofNotRun, ProofFlagUnrunnable, "It did not run at main: the factory could not start its run."},
		{"", "", ""},
	} {
		if got := (PlanProof{Result: tc.result, Flag: tc.flag}).AtMain(); got != tc.want {
			t.Errorf("%q, flag %q: AtMain = %q, want %q", tc.result, tc.flag, got, tc.want)
		}
	}
}

// A replan that added a criterion leaves the plan a promise with no
// test: the prover runs again at main's head for that revision, its
// counters back at zero, once for each revision and never while it runs.
// The plan's other stored proofs stand.
func TestProverPassRunsTheProverAgainForAReplannedCriterion(t *testing.T) {
	ctx := context.Background()
	done := planTask()
	done.Status = "done"
	r, _, store := newProverRunner(t, done, newFakeKube(), &fakeObjectStore{})
	first := proverPlan()
	first.Criteria = first.Criteria[:1]
	seedProver(t, store, first)
	seedProverCards(t, store, "done", "foundation", "sizes", "integration")
	wf := r.cfg.Workflows.(*fakeWorkflows)
	r.proverPass(ctx)
	prover, ok, _ := store.ReportOf(ctx, "t-plan", SourceProver)
	if !ok || prover.PlanRevision != 1 {
		t.Fatalf("prover = %+v, %v; want one of revision 1", prover, ok)
	}
	if err := store.FilePlanProofs(ctx, "t-plan", []PlanProof{{Round: 1, ID: "size_bound", Origin: ProofOriginCriterion, Criterion: "size_bound",
		Path: "proofs/size_bound/size_bound_test.go", Suite: "./proofs/size_bound", Name: "TestSizeBound", Code: "package size_bound",
		Result: proofFailed, Output: redMessage}}); err != nil {
		t.Fatal(err)
	}
	if err := store.StorePlanProofs(ctx, "t-plan"); err != nil {
		t.Fatal(err)
	}
	// its run ends, and a replan files a revision with one more criterion
	if err := store.TransitionTask(ctx, prover.ID, []string{"queued"}, "done"); err != nil {
		t.Fatal(err)
	}
	r.proverPass(ctx)
	if got, _, _ := store.ReportOf(ctx, "t-plan", SourceProver); got.Status != "done" {
		t.Fatalf("the prover is %s with every proof stored, want it left at rest", got.Status)
	}
	seedProver(t, store, proverPlan())
	r.proverPass(ctx)
	r.proverPass(ctx)
	got, _, _ := store.ReportOf(ctx, "t-plan", SourceProver)
	if got.Status != "queued" || got.PlanRevision != 2 || got.SHA != "m0" {
		t.Fatalf("prover = %+v; want it queued again for revision 2 at main's head", got)
	}
	if want := []reopenCall{{taskID: prover.ID}}; !reflect.DeepEqual(wf.reopens, want) {
		t.Fatalf("reopens = %+v, want the prover once", wf.reopens)
	}
	rows, err := store.PlanProofs(ctx, "t-plan")
	if err != nil || len(rows) != 1 || rows[0].State != ProofStored {
		t.Fatalf("rows = %+v, %v; want the stored proof of the first round kept", rows, err)
	}
}

// A judgment lost to its activity's deadline, to a provider's refusal or
// to an answer the ladder refuses leaves every row as the run at main
// stored it, settles nothing, says so on the plan's timeline, and the
// next prover pass judges the plan.
func TestAJudgmentLostToAnyCauseIsJudgedOnTheNextProverPass(t *testing.T) {
	ctx := context.Background()
	const judged = `{"proofs":[{"proof":"size_bound","judgment":"can_pass","reason":"The sizes card adds the bound."}]}`
	// no proof of the plan, which the ladder refuses on every rung
	const strange = `{"proofs":[{"proof":"door","judgment":"can_pass","reason":"The door card opens it."}]}`
	for _, tc := range []struct {
		name  string
		lost  *fakeLiteLLM
		wait  time.Duration // the activity's time left, 0 for an hour
		calls int           // the calls the lost judgment reaches the provider with
	}{
		{"the activity ran out of time", &fakeLiteLLM{content: judged}, judgedMargin / 2, 0},
		{"the provider refused the call", &fakeLiteLLM{content: judged, statuses: []int{http.StatusTooManyRequests},
			decision: policy.RefusedBudget}, 0, 1},
		{"the ladder refused every answer", &fakeLiteLLM{content: strange}, 0, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			done := planTask()
			done.Status = "done"
			r, _, store := newProverRunner(t, done, newFakeKube(), &fakeObjectStore{})
			seedProver(t, store, proverPlan())
			seedProverCards(t, store, "done", "foundation", "sizes", "integration")
			plan := store.tasks["t-plan"]
			plan.RequiredCapabilities = []string{policy.ClassCoder}
			store.tasks["t-plan"] = plan
			store.proofs = map[string][]PlanProof{"t-plan": {storedRow(1, "size_bound", proofFailed, redMessage)}}
			r.supervisor = testSupervisorModel(tc.lost.srv(t).URL)
			activity, cancel := context.WithTimeout(ctx, cmp.Or(tc.wait, time.Hour))
			defer cancel()
			if err := r.judgeProofs(activity, store.tasks["t-plan"]); err != nil {
				t.Fatal(err)
			}
			if got := judgedOf(t, store); !slices.Equal(got, []string{"size_bound   "}) {
				t.Fatalf("rows = %q, want the stored proof as the run at main left it", got)
			}
			if len(tc.lost.chats) != tc.calls {
				t.Fatalf("%d calls of the lost judgment, want %d", len(tc.lost.chats), tc.calls)
			}
			if n := len(planEvents(store, EventProofsJudged)); n != 0 {
				t.Fatalf("%d proofs_judged events, want none: nothing is settled", n)
			}
			if tl := timelineOf(t, r, "t-plan"); !strings.Contains(string(tl), `"step":"proofs_not_judged"`) {
				t.Fatalf("the plan's timeline lacks proofs_not_judged: %s", tl)
			}
			ll := &fakeLiteLLM{content: judged}
			r.supervisor = testSupervisorModel(ll.srv(t).URL)
			r.proverPass(ctx)
			if got := judgedOf(t, store); !slices.Equal(got, []string{"size_bound can_pass  "}) {
				t.Fatalf("rows after the pass = %q, want the proof judged can_pass", got)
			}
			if len(ll.chats) != 1 || len(planEvents(store, EventProofsJudged)) != 1 {
				t.Fatalf("%d calls and %d events in the pass, want one of each", len(ll.chats), len(planEvents(store, EventProofsJudged)))
			}
		})
	}
}

// A judgment that never ran, because the prover's activity ran out of
// time or the provider refused, is not lost: the prover pass judges the
// plan's stored proofs that carry no judgment, and calls no model once
// every row carries one.
func TestProverPassJudgesTheProofsNoJudgmentReached(t *testing.T) {
	ctx := context.Background()
	done := planTask()
	done.Status = "done"
	r, _, store := newProverRunner(t, done, newFakeKube(), &fakeObjectStore{})
	seedProver(t, store, proverPlan())
	seedProverCards(t, store, "done", "foundation", "sizes", "integration")
	plan := store.tasks["t-plan"]
	plan.RequiredCapabilities = []string{policy.ClassCoder}
	store.tasks["t-plan"] = plan
	store.proofs = map[string][]PlanProof{"t-plan": {storedRow(1, "size_bound", proofFailed, redMessage)}}
	ll := &fakeLiteLLM{contents: []string{`{"proofs":[{"proof":"size_bound","judgment":"can_pass","reason":"The sizes card adds the bound."}]}`}}
	r.supervisor = testSupervisorModel(ll.srv(t).URL)
	r.proverPass(ctx)
	r.proverPass(ctx)
	rows, err := store.PlanProofs(ctx, "t-plan")
	if err != nil || len(rows) != 1 || rows[0].Judgment != JudgmentCanPass {
		t.Fatalf("rows = %+v, %v; want the stored proof judged", rows, err)
	}
	if len(ll.chats) != 1 {
		t.Fatalf("calls = %d, want one: the second pass judges nothing again", len(ll.chats))
	}
}
