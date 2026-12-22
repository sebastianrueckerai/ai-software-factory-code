package proofs_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/converter"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

const (
	proverSHA = "abcdef0123456789"
	atSHA     = "abcdef0" // ShortSHA of proverSHA, as a finding names it
	noSession = "file_proofs: the task has no session running in factoryd, so no test runs at main: end the session"
	redText   = "Failed\nwant 400, got 404"
)

// filingPlan owes the prover two tests, a judgement and a human proof, and
// a hold-out.
func filingPlan() plans.Plan {
	test := func(id string) plans.PlanCriterion {
		return plans.PlanCriterion{ID: id, Kind: plans.CriterionTest, Claim: "claim of " + id, Inputs: "inputs of " + id, Expected: "expected of " + id}
	}
	return plans.Plan{Summary: "s",
		Spec: &plans.Spec{Outcome: "Sizes over the bound are refused, and every key turn is logged.", Glossary: []string{"bound: the largest size a request may name"}},
		Criteria: []plans.PlanCriterion{test("size_bound"), test("door"),
			{ID: "reads_calm", Kind: plans.CriterionJudgement, Claim: "reads calm.", Inputs: "the page", Prompt: "Does the page read calm? Answer met or unmet."},
			{ID: "pages_ok", Kind: plans.CriterionHuman, Claim: "pages look right", Inputs: "the pages", Expected: "right", Evidence: "a screenshot of each page"},
			{ID: "all_green", Kind: plans.CriterionInvariant, Suite: "./..."}},
		Cards: []plans.PlanCard{
			{Key: "base", Role: kernel.RoleFoundation, Brief: "Lay out internal/server.New, the Store interface in internal/store and the user a handler reads from auth.User.", Acceptance: []plans.PlanItem{{Text: "the contracts compile"}}},
			{Key: "sizes", Role: kernel.RoleFeature, Acceptance: []plans.PlanItem{{Criterion: "size_bound", Text: "sizes"}}},
			{Key: "integ", Role: kernel.RoleIntegration, Acceptance: []plans.PlanItem{{Criterion: "door", Text: "doors"}}},
		}}
}

func filingKeyLog() gateresults.PlanProof {
	return gateresults.PlanProof{Idx: 4, Round: 1, ID: "key_log", Origin: gateresults.ProofOriginHoldout, Claim: "Every key turn lands in the log",
		Inputs: "three turns of key 7", Expected: "three log rows", State: gateresults.ProofOkayed}
}

func filingEntry(id, name string) factoryd.FiledProof {
	return factoryd.FiledProof{Criterion: id, Path: "proofs/" + id + "/" + id + "_test.go", Suite: "./proofs/" + id, Name: name, Code: "package " + id}
}

// filingValid is one valid entry per proof filingPlan owes.
func filingValid() []factoryd.FiledProof {
	calm := filingEntry("reads_calm", "TestReadsCalm")
	calm.Artifact = "reads_calm.html"
	pages := filingEntry("pages_ok", "TestPagesOk")
	pages.Artifact = "pages_ok"
	return []factoryd.FiledProof{filingEntry("size_bound", "TestSizeBound"), filingEntry("door", "TestDoor"), calm, pages, filingEntry("key_log", "TestKeyLog")}
}

// filingSeed files filingPlan with the hold-out and opens the prover task.
func (r *rig) filingSeed() {
	r.t.Helper()
	r.seedPlan(filingPlan(), "running", filingKeyLog())
	if err := r.pg.CreateTask(context.Background(), kernel.Task{ID: r.prover(), Kind: "agent", Track: policy.TrackDirect, Status: "running", Repository: r.repo,
		Source: kernel.SourceProver, Parent: r.plan(), Process: "maintenance", Objective: "size the doors", SHA: proverSHA, RequiredCapabilities: []string{policy.ClassProver}, BudgetEUR: 2}); err != nil {
		r.t.Fatal(err)
	}
}

// prover is the rig's prover task.
func (r *rig) prover() string { return "t-prove-" + r.task }

// filingRed is a failing run of the test of entry id, which fits a test.
func filingRed(t *testing.T, id, name string) harness.ProofRun {
	return failedRun(t, id, name, "want 400, got 404")
}

// filingArtifact is a run to a verdict that wrote its artifact.
func filingArtifact(t *testing.T, id, name, artifact string) harness.ProofRun {
	run := passedRun(t, id, name)
	run.Artifacts = map[string][]byte{artifact: []byte("<p>")}
	return run
}

// podPath is the API path of the pod the runner created by name.
func (r *rig) podPath(name string) string {
	r.t.Helper()
	for _, rq := range r.cluster.api.Requests() {
		if rq.Method == "POST" && strings.HasSuffix(rq.Path, "/pods") && strings.Contains(string(rq.Body), `"name":"`+name+`"`) {
			return rq.Path + "/" + name
		}
	}
	r.t.Fatalf("no request created pod %s", name)
	return ""
}

// session is the prover's report session, running until the test ends it.
type session struct {
	r    *rig
	done chan error
	pod  string
	val  converter.EncodedValue // the activity's result, once done sent
}

// filingSession runs the prover's session: a worker pod that stays up.
func (r *rig) filingSession() *session {
	r.t.Helper()
	r.cluster.script(runs(""))
	s := &session{r: r, done: make(chan error, 1)}
	go func() {
		val, err := r.activity(context.Background(), stepnames.ActivityRunReport, r.prover(), "factory/small")
		s.val = val
		s.done <- err
	}()
	r.t.Cleanup(func() { s.end() })
	await(r.t, "the session's pod", func() bool { return len(r.cluster.created()) > 0 })
	s.pod = r.cluster.created()[0]
	return s
}

// sessionWords is the summary the session's model ends with.
const sessionWords = "filed everything"

// end finishes the session's worker, waits for the session to end and
// returns the activity's error.
func (s *session) end() error {
	s.r.t.Helper()
	if s.done == nil {
		return nil
	}
	finished, _ := json.Marshal(harness.WorkerEnvelope{Type: "event", Event: &harness.Event{Kind: harness.EventFinished, Time: time.Now(), Detail: map[string]any{"success": true, "summary": sessionWords}}})
	result, _ := json.Marshal(harness.WorkerEnvelope{Type: "result", Result: &harness.Result{Success: true, Summary: sessionWords}})
	s.r.cluster.api.SetLog(s.r.podPath(s.pod), string(finished)+"\n"+string(result)+"\n")
	defer func() { s.done = nil }()
	select {
	case err := <-s.done:
		return err
	case <-time.After(20 * time.Second):
		s.r.t.Fatal("the session did not end")
		return nil
	}
}

// file is one FileProofs call once the session is live in factoryd: a call
// before that is told the task has no session, and goes again.
func (r *rig) file(proofs []factoryd.FiledProof) factoryd.ProofsFiled {
	r.t.Helper()
	var got factoryd.ProofsFiled
	await(r.t, "the live session", func() bool {
		var err error
		if got, err = r.runner.FileProofs(context.Background(), r.prover(), proofs); err != nil {
			r.t.Fatal(err)
		}
		return len(got.Findings) != 1 || got.Findings[0] != noSession
	})
	return got
}

// filed is the rows the plan holds, by their id.
func (r *rig) filedRows() map[string]gateresults.PlanProof {
	r.t.Helper()
	rows, err := r.pg.PlanProofs(context.Background(), r.plan())
	if err != nil {
		r.t.Fatal(err)
	}
	out := map[string]gateresults.PlanProof{}
	for _, pp := range rows {
		out[pp.ID] = pp
	}
	return out
}

// filings are the plan's proofs_filed events, the first filing first.
func (r *rig) filings() []kernel.Event {
	r.t.Helper()
	events, err := r.pg.TaskEventsOfKind(context.Background(), r.plan(), kernel.EventProofsFiled, 100)
	if err != nil {
		r.t.Fatal(err)
	}
	out := make([]kernel.Event, len(events))
	for _, e := range events {
		out[int(e.Detail["filing"].(float64))-1] = e
	}
	return out
}

func filingJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// reportRun is a run of test entry id whose report file holds raw, gzipped.
func reportRun(t *testing.T, id, raw string) harness.ProofRun {
	return harness.ProofRun{ID: id, Started: true, Report: gz(t, raw)}
}

// outcomes are the filing's outcome of each entry the proofs_filed event names, by the criterion it logs.
func outcomes(t *testing.T, e kernel.Event) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, p := range e.Detail["proofs"].([]any) {
		entry := p.(map[string]any)
		out[entry["criterion"].(string)], _ = entry["outcome"].(string)
	}
	return out
}

// The run's JUnit report is read by the name of the test the filing asked for: a failure or an error is a failed
// test, a skip a skipped one, a name the report lacks a missing one, and a report that is empty, not a gzip stream,
// cut off or over 32 MiB unzipped is no report.
func TestAFilingReadsEachReportByTheNameOfItsTest(t *testing.T) {
	r := newRig(t, false)
	r.filingSeed()
	s := r.filingSession()
	defer s.end()
	buildFailure := reportRun(t, "holdout-4", junit(`<testcase name="TestMain"><failure message="Failed">FAIL&#x9;x/b [build failed]&#xA;</failure></testcase>`))
	full := gz(t, junit(`<testcase name="TestKeyLog"></testcase>`))
	type filing struct {
		runs []harness.ProofRun
		want map[string]string
	}
	all := []filing{
		{[]harness.ProofRun{reportRun(t, "size_bound", junit(`<testcase name="TestSizeBound"><error message="panic: boom"></error></testcase>`)),
			reportRun(t, "door", junit(`<testcase name="TestDoor"><skipped message="no node"></skipped></testcase>`)), buildFailure},
			map[string]string{"size_bound": "failed", "door": "skipped", "holdout-4": "missing"}},
		{[]harness.ProofRun{reportRun(t, "size_bound", `<testsuite><testcase name="TestSizeBound/sub"><skipped message="s"></skipped></testcase><testcase name="TestSizeBound"><skipped message="s"/><failure message="F">x</failure></testcase></testsuite>`+"\nwrote report.xml <<<"),
			reportRun(t, "door", `<testsuites><testcase name="TestDoor">`), {ID: "holdout-4", Started: true, Report: full[:len(full)-4]}},
			map[string]string{"size_bound": "failed", "door": "no report", "holdout-4": "no report"}},
		{[]harness.ProofRun{reportRun(t, "size_bound", junit(`<testcase name="TestSizeBound/sub"><skipped message="s"></skipped></testcase><testcase name="TestSizeBound"></testcase>`)),
			reportRun(t, "door", junit(`<testcase name="TestOther"></testcase>`)), {ID: "holdout-4", Started: true, Report: gz(t, string(make([]byte, 32<<20+1)))}},
			map[string]string{"size_bound": "passed", "door": "missing", "holdout-4": "no report"}},
	}
	for i, f := range all {
		r.cluster.script(runs(proofLines(append(f.runs, passedRun(t, "reads_calm", "TestReadsCalm"), passedRun(t, "pages_ok", "TestPagesOk"))...)))
		r.file(filingValid())
		got := outcomes(t, r.filings()[i])
		for id, want := range f.want {
			if got[id] != want {
				t.Errorf("filing %d: %s's outcome = %q, want %q", i+1, id, got[id], want)
			}
		}
	}
}

// podEnv is the environment the runner posted for pod name.
func (r *rig) podEnv(name string) map[string]string {
	r.t.Helper()
	var spec struct {
		Containers []struct {
			Env []struct{ Name, Value string }
		}
	}
	b, _ := json.Marshal(r.cluster.podSpec(name))
	if err := json.Unmarshal(b, &spec); err != nil || len(spec.Containers) == 0 {
		r.t.Fatalf("pod %s spec %s: %v", name, b, err)
	}
	env := map[string]string{}
	for _, e := range spec.Containers[0].Env {
		env[e.Name] = e.Value
	}
	return env
}

// runnerPods are the pods the runner created beside the session's, in order.
func (r *rig) runnerPods() []string { return r.cluster.created()[1:] }

const (
	openMiss = "If the test is wrong, correct it and file again. If the test is right, file it again unchanged. The last filing stores it with this result and its output."
	buildOut = "# x/key_log [x/key_log.test]\nproofs/key_log/key_log_test.go:5:2: undefined: keys.Log\nFAIL\tx/key_log [build failed]\n"
)

// brokenRuns is a run of filingValid's tests at main that fits none of its
// kinds but the first: the test door passed, reads_calm wrote no artifact,
// and key_log's package does not build.
func brokenRuns(t *testing.T) string {
	door := passedRun(t, "door", "TestDoor")
	door.Output = "ok  \t./proofs/door\t0.01s"
	calm := passedRun(t, "reads_calm", "TestReadsCalm")
	calm.Output = "ok  \t./proofs/reads_calm\t0.01s"
	build := harness.ProofRun{ID: "holdout-4", Started: true, Exit: 1, Output: buildOut,
		Report: gz(t, junit(`<testcase classname="" name="TestMain"><failure message="Failed">FAIL&#x9;x/key_log [build failed]&#xA;</failure></testcase>`))}
	return proofLines(filingRed(t, "size_bound", "TestSizeBound"), door, calm, filingArtifact(t, "pages_ok", "TestPagesOk", "pages_ok"), build)
}

// The run at main decides each proof. A test of kind test that passes proves
// nothing, and an unclear run goes back to the prover with its output. The
// last filing refuses nothing: it stores every row, flagged when its run
// does not fit its kind.
func TestEachFilingRunsItsTestsAtMainAndTheLastStoresTheMisfitsFlagged(t *testing.T) {
	r := newRig(t, false)
	r.filingSeed()
	s := r.filingSession()
	defer s.end()
	want := []string{
		"file_proofs: door: TestDoor passed at main abcdef0, so it proves nothing. A proof of kind test must fail at main, where the feature is not built yet. " +
			"Change the test so that it fails until the feature is built.",
		"file_proofs: reads_calm: the run of TestReadsCalm at main abcdef0 has the result \"no artifact\": the test wrote no artifact under CHECK_ARTIFACTS. " +
			"A proof of kind judgement must run to a verdict at main and write its artifact reads_calm.html. Its output:\n```\nok  \t./proofs/reads_calm\t0.01s\n```\n" + openMiss,
		"file_proofs: key_log: the run of TestKeyLog at main abcdef0 has the result \"missing\": the report holds no test of that name, as when the package does not build. " +
			"A proof of kind test must fail at main. Its output:\n```\n" + strings.TrimSuffix(buildOut, "\n") + "\n```\n" + openMiss,
	}
	for filing := 1; filing <= 2; filing++ {
		r.cluster.script(runs(brokenRuns(t)))
		if got := r.file(filingValid()); !reflect.DeepEqual(got, factoryd.ProofsFiled{Filing: filing, Left: 3 - filing, Findings: want}) {
			t.Fatalf("filing %d = %+v, want %q", filing, got, want)
		}
		if rows := r.filedRows(); len(rows) != 1 || rows["key_log"].State != gateresults.ProofOkayed {
			t.Fatalf("rows after the refused filing %d = %+v, want the okayed hold-out alone", filing, rows)
		}
	}
	pod := r.runnerPods()[0]
	env := r.podEnv(pod)
	if budget, err := strconv.Atoi(env["PROOFS_BUDGET"]); env["MODE"] != "proofs" || err != nil || budget <= 0 || budget > 2100 {
		t.Errorf("the runner pod's MODE %q and PROOFS_BUDGET %q, want proofs and a budget of seconds within the worker's", env["MODE"], env["PROOFS_BUDGET"])
	}
	var list []harness.Proof
	if len(r.worker.lists) != 2 || json.Unmarshal([]byte(r.worker.lists[0]), &list) != nil || len(list) != 5 || list[1].ID != "door" || list[4].ID != "holdout-4" {
		t.Errorf("posted lists = %q, want the five entries, the hold-out by its entry id", r.worker.lists)
	}

	r.cluster.script(runs(brokenRuns(t)))
	if got := r.file(filingValid()); !reflect.DeepEqual(got, factoryd.ProofsFiled{Filing: 3, Left: 0}) {
		t.Fatalf("the last filing = %+v, want it to stand", got)
	}
	rows := r.filedRows()
	for _, tc := range []struct{ id, result, flag string }{
		{"size_bound", "failed", ""}, {"door", "passed", factoryd.ProofFlagUnrunnable}, {"reads_calm", "no artifact", factoryd.ProofFlagUnrunnable},
		{"pages_ok", "passed", ""}, {"key_log", "missing", factoryd.ProofFlagUnrunnable}} {
		if pp := rows[tc.id]; pp.State != gateresults.ProofFiled || pp.Result != tc.result || pp.Flag != tc.flag {
			t.Errorf("%s stored as %s %q flagged %q, want %q flagged %q", tc.id, pp.State, pp.Result, pp.Flag, tc.result, tc.flag)
		}
	}
	if got := rows["key_log"].Output; got != buildOut {
		t.Errorf("key_log's output = %q, want the compiler's errors", got)
	}
	fourth, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	got, err := r.runner.FileProofs(fourth, r.prover(), filingValid())
	if want := (factoryd.ProofsFiled{Filing: 3, Findings: []string{"file_proofs: the third filing was the last, and filing 3, the last that passed, stands: end the session"}}); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("a fourth filing = %+v, %v, want %+v", got, err, want)
	}
	refusals := r.filings()[0].Detail["refusals"]
	if got, want := filingJSON(t, refusals), `["file_proofs: door: passed at main abcdef0","file_proofs: reads_calm: no artifact at main abcdef0","file_proofs: holdout-4: missing at main abcdef0"]`; got != want {
		t.Errorf("filing 1's refusals on the timeline = %s, want %s", got, want)
	}
}

type shapeCase struct {
	change func([]factoryd.FiledProof) []factoryd.FiledProof
	want   []string
}

func refuse(change func([]factoryd.FiledProof) []factoryd.FiledProof, want ...string) shapeCase {
	return shapeCase{change, want}
}

// A filing is refused for its shape before any test runs, and no session
// is needed for that: a filing of the right shape meets the missing
// session instead. Every refusal counts a filing, so each case files as
// a prover of its own.
func TestAFilingIsRefusedForItsShapeBeforeAnyTestRuns(t *testing.T) {
	const path = `file_proofs: size_bound: path `
	const noTest = "a test file the project's tools run, its name ending in _test.go, .test.ts or .spec.ts"
	const calmOK = "file_proofs: reads_calm: a judgement criterion names the file its test writes under CHECK_ARTIFACTS: reads_calm or reads_calm.<ext>"
	calm := func(artifact string) func([]factoryd.FiledProof) []factoryd.FiledProof {
		return func(f []factoryd.FiledProof) []factoryd.FiledProof { f[2].Artifact = artifact; return f }
	}
	cases := map[string]shapeCase{
		"an empty filing": refuse(func([]factoryd.FiledProof) []factoryd.FiledProof { return nil },
			"file_proofs: no proof for size_bound", "file_proofs: no proof for door", "file_proofs: no proof for reads_calm", "file_proofs: no proof for pages_ok", "file_proofs: no proof for key_log"),
		"outside": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof { f[0].Path = "../x_test.go"; return f }, path+`"../x_test.go": a relative path inside the repository`),
		"a workflow": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof {
			f[0].Path = ".forgejo/workflows/x_test.go"
			return f
		},
			path+`".forgejo/workflows/x_test.go": closed to agents, the template owns it`),
		"a shared path once cleaned": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof {
			f[4].Path = "proofs/x/../size_bound/size_bound_test.go"
			return f
		},
			`file_proofs: key_log: path "proofs/x/../size_bound/size_bound_test.go" is size_bound's too`),
		"two dots": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof { f[0].Path = ".."; return f }, path+`"..": `+noTest),
		"a file that is no test": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof {
			f[0].Path = "proofs/size_bound/notes.md"
			return f
		},
			path+`"proofs/size_bound/notes.md": `+noTest),
		"a pattern for a name": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof { f[0].Name = "Test.*|TestOther"; return f },
			`file_proofs: size_bound: name "Test.*|TestOther": a test's name of letters, digits, _ and the / of a subtest, such as TestSizeBound or TestSizeBound/over`),
		"a judgement's artifact left out": refuse(calm(""), calmOK),
		"code of the size bound":          refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof { f[0].Code = strings.Repeat("a", 16<<10); return f }),
		"code a byte past the size bound": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof {
			f[0].Code = strings.Repeat("a", 16<<10+1)
			return f
		},
			`file_proofs: size_bound: path "proofs/size_bound/size_bound_test.go": the file is over 16384 bytes: split its test`),
		"no code, as from a path the sandbox could not read": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof { f[0].Code = ""; return f },
			`file_proofs: size_bound: path "proofs/size_bound/size_bound_test.go" holds no readable file in your workspace: write the test there, then file again`),
		"an artifact with a digit in its extension": refuse(calm("reads_calm.mp4")),
		"an artifact with an empty extension":       refuse(calm("reads_calm."), calmOK),
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, false)
			r.filingSeed()
			got, err := r.runner.FileProofs(context.Background(), r.prover(), tc.change(filingValid()))
			want := factoryd.ProofsFiled{Filing: 1, Left: 2, Findings: tc.want}
			if len(tc.want) == 0 {
				want = factoryd.ProofsFiled{Findings: []string{noSession}}
			}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("filed = %+v, %v, want %+v", got, err, want)
			}
		})
	}
	r := newRig(t, false)
	if got, err := r.runner.FileProofs(context.Background(), "never", filingValid()); err == nil || got.Findings != nil {
		t.Errorf("a task the store does not hold = %+v, %v, want an error", got, err)
	}
}

// A refusal on the plan's timeline names a hold-out by its entry id alone,
// with none of its test's path, suite or name, and an entry that shares one
// of these with a hold-out is logged as masked as the hold-out is. The
// prover reads the full text.
func TestAFilingsRefusalsOnTheTimelineNameAHoldoutByItsEntryAlone(t *testing.T) {
	r := newRig(t, false)
	r.filingSeed()
	v := filingValid()
	hold, mine := v[4], v[0]
	hold.Name = ""
	mine.Path, mine.Suite = hold.Path, "-race"
	f := []factoryd.FiledProof{hold, mine, v[1], v[2], v[3], filingEntry("ghost", "TestGhost")}
	got, err := r.runner.FileProofs(context.Background(), r.prover(), f)
	want := factoryd.ProofsFiled{Filing: 1, Left: 2, Findings: []string{
		"file_proofs: key_log: name is empty",
		`file_proofs: size_bound: path "proofs/key_log/key_log_test.go" is key_log's too`,
		`file_proofs: size_bound: suite "-race": a package path such as ./proofs/size_bound`,
		"file_proofs: ghost is no criterion or hold-out of this plan"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("filed = %+v, %v, want %+v", got, err, want)
	}
	events := r.filings()
	if len(events) != 1 {
		t.Fatalf("proofs_filed events = %d, want 1", len(events))
	}
	if got, want := filingJSON(t, events[0].Detail["refusals"]), `["file_proofs: holdout-4: name is empty","file_proofs: size_bound: path is holdout-4's too",`+
		`"file_proofs: size_bound: suite: a package path inside the repository","file_proofs: an entry names no criterion or hold-out of this plan"]`; got != want {
		t.Errorf("the refusals logged = %s, want %s", got, want)
	}
	var entries []map[string]any
	if err := json.Unmarshal([]byte(filingJSON(t, events[0].Detail["proofs"])), &entries); err != nil || len(entries) != 6 {
		t.Fatalf("the entries logged = %v, %v, want six", entries, err)
	}
	logged := []map[string]any{{"criterion": "holdout-4"}, {"criterion": "size_bound"},
		{"criterion": "door", "name": "TestDoor", "path": "proofs/door/door_test.go", "suite": "./proofs/door"}}
	if !reflect.DeepEqual(entries[:3], logged) || !reflect.DeepEqual(entries[5], map[string]any{}) {
		t.Errorf("the entries logged = %v, want the hold-out and its sharer by criterion alone, the ghost bare", entries)
	}
	if log := filingJSON(t, events[0].Detail); strings.Contains(log, "key_log") || strings.Contains(log, "TestKeyLog") {
		t.Errorf("the timeline names the hold-out's test: %s", log)
	}
}

// A call with the tests of the run that goes on waits on that run; a call
// with other tests ends it and starts its own.
func TestAFilingCallWaitsOnTheRunOfTheSameTestsAndReplacesTheRunOfOtherTests(t *testing.T) {
	r := newRig(t, false)
	r.filingSeed()
	s := r.filingSession()
	defer s.end()
	r.cluster.script(runs(""))
	call := func(proofs []factoryd.FiledProof) factoryd.ProofsFiled {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		got, err := r.runner.FileProofs(ctx, r.prover(), proofs)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	first := filingValid()
	var got factoryd.ProofsFiled
	await(t, "the live session", func() bool { got = call(first); return len(got.Findings) != 1 || got.Findings[0] != noSession })
	if want := (factoryd.ProofsFiled{Filing: 1, Left: 3, Running: true}); !reflect.DeepEqual(got, want) {
		t.Fatalf("the first call = %+v, want %+v", got, want)
	}
	if got, want := call(first), (factoryd.ProofsFiled{Filing: 1, Left: 3, Running: true}); !reflect.DeepEqual(got, want) {
		t.Errorf("the same tests again = %+v, want the same run %+v", got, want)
	}
	if n := len(r.runnerPods()); n != 1 {
		t.Errorf("runner pods after the same tests again = %d, want 1", n)
	}
	other := filingValid()
	other[0].Code += "\n"
	r.cluster.script(runs(""))
	if got, want := call(other), (factoryd.ProofsFiled{Filing: 1, Left: 3, Running: true, Replaced: true}); !reflect.DeepEqual(got, want) {
		t.Errorf("other tests = %+v, want %+v", got, want)
	}
	if n := len(r.runnerPods()); n != 2 {
		t.Errorf("runner pods after other tests = %d, want 2", n)
	}
}

// A session with less than a run at main needs left cannot file: the call
// is told when the session ends and no pod is made for the run.
func TestAFilingIsRefusedWhenTheSessionEndsBeforeARunCouldStart(t *testing.T) {
	r := newRigWithin(t, false, repoFull, 90*time.Second)
	r.filingSeed()
	s := r.filingSession()
	defer s.end()
	got := r.file(filingValid())
	if len(got.Findings) != 1 || !strings.HasPrefix(got.Findings[0], "file_proofs: the session ends in ") ||
		!strings.HasSuffix(got.Findings[0], ", before a run at main could start and report: end the session") || got.Running {
		t.Fatalf("filed = %+v, want the session's end named, nothing running", got)
	}
	if n := len(r.runnerPods()); n != 0 {
		t.Errorf("runner pods = %d, want 0", n)
	}
}

// An entry that shares only a suite, or only a name, with a hold-out is
// logged as masked as the hold-out is: its refusal names neither word.
func TestAnEntryThatSharesASuiteOrANameWithAHoldoutIsLoggedMasked(t *testing.T) {
	r := newRig(t, false)
	r.filingSeed()
	v := filingValid()
	hold, door, calm := v[4], v[1], v[2]
	hold.Suite, hold.Name = "-race", "Test.*"
	door.Suite = "-race"
	calm.Name = "Test.*"
	const name = "a test's name of letters, digits, _ and the / of a subtest, such as TestSizeBound or TestSizeBound/over"
	got, err := r.runner.FileProofs(context.Background(), r.prover(), []factoryd.FiledProof{hold, door, calm, v[0], v[3]})
	want := factoryd.ProofsFiled{Filing: 1, Left: 2, Findings: []string{
		`file_proofs: key_log: suite "-race": a package path such as ./proofs/key_log`,
		`file_proofs: key_log: name "Test.*": ` + name,
		`file_proofs: door: suite "-race": a package path such as ./proofs/door`,
		`file_proofs: reads_calm: name "Test.*": ` + name}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("filed = %+v, %v, want %+v", got, err, want)
	}
	events := r.filings()
	if len(events) != 1 {
		t.Fatalf("proofs_filed events = %d, want 1", len(events))
	}
	if got, want := filingJSON(t, events[0].Detail["refusals"]), `["file_proofs: holdout-4: suite: a package path inside the repository",`+
		`"file_proofs: holdout-4: name: `+name+`","file_proofs: door: suite: a package path inside the repository",`+
		`"file_proofs: reads_calm: name: `+name+`"]`; got != want {
		t.Errorf("the refusals logged = %s, want %s", got, want)
	}
	if log := filingJSON(t, events[0].Detail); strings.Contains(log, "-race") || strings.Contains(log, "Test.*") {
		t.Errorf("the timeline names the hold-out's suite or name: %s", log)
	}
}

// Only a running prover files, and only while its plan takes proofs.
func TestAFilingOfATaskThatIsNoRunningProverIsRefused(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, false)
	r.filingSeed()
	if got, err := r.runner.FileProofs(ctx, r.task, filingValid()); err != nil || !reflect.DeepEqual(got, factoryd.ProofsFiled{Findings: []string{"file_proofs: the task is no plan's prover"}}) {
		t.Errorf("a card filed = %+v, %v", got, err)
	}
	if err := r.pg.TransitionTask(ctx, r.prover(), []string{"running"}, "done"); err != nil {
		t.Fatal(err)
	}
	if got, err := r.runner.FileProofs(ctx, r.prover(), filingValid()); err != nil || !reflect.DeepEqual(got, factoryd.ProofsFiled{Findings: []string{"file_proofs: the task is done, not running"}}) {
		t.Errorf("a finished prover filed = %+v, %v", got, err)
	}

	r = newRig(t, false)
	r.filingSeed()
	if err := r.pg.EndClosed(ctx, r.plan(), []string{"running"}, "closed by sebastian"); err != nil {
		t.Fatal(err)
	}
	want := factoryd.ProofsFiled{Findings: []string{"file_proofs: plan " + r.plan() + " is closed, so no proof of it is filed: end the session"}}
	if got, err := r.runner.FileProofs(ctx, r.prover(), filingValid()); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("a closed plan's prover filed = %+v, %v, want %+v", got, err, want)
	}
	if n := len(r.filings()); n != 0 {
		t.Errorf("proofs_filed events = %d, want none", n)
	}
}
