package proofs_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/temporal"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

const (
	proverSHA = "abcdef0123456789"
	atSHA     = "abcdef0" // ShortSHA of proverSHA, as a finding names it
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
	r.proverTask()
}

// proverTask opens the rig's prover task under the seeded plan.
func (r *rig) proverTask() {
	r.t.Helper()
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
	before := len(r.cluster.created())
	s := &session{r: r, done: make(chan error, 1)}
	go func() {
		val, err := r.activity(context.Background(), stepnames.ActivityRunReport, r.prover(), "factory/small")
		s.val = val
		s.done <- err
	}()
	r.t.Cleanup(func() { s.end() })
	await(r.t, "the session's pod", func() bool { return len(r.cluster.created()) > before })
	s.pod = r.cluster.created()[before]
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

// file is one FileProofs call of the rig's prover.
func (r *rig) file(proofs []factoryd.FiledProof) factoryd.ProofsFiled {
	r.t.Helper()
	got, err := r.runner.FileProofs(context.Background(), r.prover(), proofs)
	if err != nil {
		r.t.Fatal(err)
	}
	return got
}

// runFiled runs the prover's stored filing at main, as its workflow does
// once the session has ended.
func (r *rig) runFiled() activityio.FiledRun {
	r.t.Helper()
	val, err := r.activity(context.Background(), stepnames.ActivityRunFiledProofs, r.prover(), true)
	if err != nil {
		r.t.Fatal(err)
	}
	var got activityio.FiledRun
	if err := val.Get(&got); err != nil {
		r.t.Fatal(err)
	}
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

// filings are the plan's proofs_filed events of file_proofs calls, the
// first call first.
func (r *rig) filings() []kernel.Event { return r.proofsFiled("filing", false) }

// ranAtMain are the plan's proofs_filed events of runs at main, the first
// run first.
func (r *rig) ranAtMain() []kernel.Event { return r.proofsFiled("run", true) }

// proofsFiled are the plan's proofs_filed events with a run (ran) or
// without, in the order of their number key.
func (r *rig) proofsFiled(key string, ran bool) []kernel.Event {
	r.t.Helper()
	events, err := r.pg.TaskEventsOfKind(context.Background(), r.plan(), kernel.EventProofsFiled, 100)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []kernel.Event
	for _, e := range events {
		if _, run := e.Detail["run"]; run == ran {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b kernel.Event) int { return int(a.Detail[key].(float64) - b.Detail[key].(float64)) })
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
		r := newRig(t, false)
		r.filingSeed()
		r.cluster.script(runs(proofLines(append(f.runs, passedRun(t, "reads_calm", "TestReadsCalm"), passedRun(t, "pages_ok", "TestPagesOk"))...)))
		r.file(filingValid())
		r.runFiled()
		got := outcomes(t, r.ranAtMain()[0])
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

const (
	openMiss = "If the test is wrong, correct it. If it is right, file it unchanged."
	buildOut = "# x/key_log [x/key_log.test]\nproofs/key_log/key_log_test.go:5:2: undefined: keys.Log\nFAIL\tx/key_log [build failed]\n"
)

// brokenRuns is a run of filingValid's tests at main, or of those of ids,
// that fits only size_bound's and pages_ok's kinds: the test door passed,
// reads_calm wrote no artifact, and key_log's package does not build.
func brokenRuns(t *testing.T, ids ...string) string {
	door := passedRun(t, "door", "TestDoor")
	door.Output = "ok  \t./proofs/door\t0.01s"
	calm := passedRun(t, "reads_calm", "TestReadsCalm")
	calm.Output = "ok  \t./proofs/reads_calm\t0.01s"
	build := harness.ProofRun{ID: "holdout-4", Started: true, Exit: 1, Output: buildOut,
		Report: gz(t, junit(`<testcase classname="" name="TestMain"><failure message="Failed">FAIL&#x9;x/key_log [build failed]&#xA;</failure></testcase>`))}
	all := []harness.ProofRun{filingRed(t, "size_bound", "TestSizeBound"), door, calm, filingArtifact(t, "pages_ok", "TestPagesOk", "pages_ok"), build}
	if len(ids) > 0 {
		all = slices.DeleteFunc(all, func(run harness.ProofRun) bool { return !slices.Contains(ids, run.ID) })
	}
	return proofLines(all...)
}

// filingOf are the entries of filingValid for ids.
func filingOf(ids ...string) []factoryd.FiledProof {
	return slices.DeleteFunc(filingValid(), func(e factoryd.FiledProof) bool { return !slices.Contains(ids, e.Criterion) })
}

// brokenFindings are what the prover's next session reads of a run of
// brokenRuns.
var brokenFindings = []string{
	"door: TestDoor passed at main abcdef0, so it proves nothing. A proof of kind test must fail at main, where the feature is not built yet. " +
		"Change the test so that it fails until the feature is built.",
	"reads_calm: the run of TestReadsCalm at main abcdef0 has the result \"no artifact\": the test wrote no artifact under CHECK_ARTIFACTS. " +
		"A proof of kind judgement must run to a verdict at main and write its artifact reads_calm.html. Its output:\n```\nok  \t./proofs/reads_calm\t0.01s\n```\n" + openMiss,
	"key_log: the run of TestKeyLog at main abcdef0 has the result \"missing\": the report holds no test of that name, as when the package does not build. " +
		"A proof of kind test must fail at main. Its output:\n```\n" + strings.TrimSuffix(buildOut, "\n") + "\n```\n" + openMiss,
}

// The run at main after the session decides each proof on its own. A
// test that fits its kind is stored at once; a test of kind test that
// passes proves nothing, and an unclear run goes back to the prover's next
// session with its output: the row keeps its result and the prover's
// summary goes. Only the proofs sent back are filed again, and a proof's
// third run finds nothing: it stores the row, flagged when its run does
// not fit its kind.
func TestEachRunAtMainDecidesEachProofAndItsThirdRunStoresAMisfitFlagged(t *testing.T) {
	r := newRig(t, false)
	ctx := context.Background()
	r.filingSeed()
	back := []string{"door", "reads_calm", "key_log"}
	runIDs := []string{"door", "reads_calm", "holdout-4"}
	for run := 1; run <= 2; run++ {
		if err := r.pg.SetAgentSummary(ctx, r.prover(), "filed 5 proofs"); err != nil {
			t.Fatal(err)
		}
		want := factoryd.ProofsFiled{Filing: run, Filed: back, Stored: 2}
		filing, script := filingOf(back...), brokenRuns(t, runIDs...)
		if run == 1 {
			want = factoryd.ProofsFiled{Filing: 1, Filed: []string{"size_bound", "door", "reads_calm", "pages_ok", "key_log"}}
			filing, script = filingValid(), brokenRuns(t)
		}
		r.cluster.script(runs(script))
		if got := r.file(filing); !reflect.DeepEqual(got, want) {
			t.Fatalf("filing %d = %+v, want %+v", run, got, want)
		}
		if got := r.runFiled(); got != (activityio.FiledRun{Again: true}) {
			t.Fatalf("run %d = %+v, want the next session", run, got)
		}
		rows := r.filedRows()
		if pp := rows["door"]; pp.State != gateresults.ProofFiled || pp.Result != gateresults.ProofPassed || pp.Flag != "" || rows["key_log"].Result != gateresults.ProofMissing {
			t.Fatalf("rows after run %d = %+v, want each sent back filed with its result, none flagged", run, rows)
		}
		if size, pages := rows["size_bound"], rows["pages_ok"]; size.State != gateresults.ProofStored || size.Result != gateresults.ProofFailed || pages.State != gateresults.ProofStored {
			t.Fatalf("size_bound and pages_ok after run %d = %+v and %+v, want them stored by run 1", run, size, pages)
		}
		if tk, _, _ := r.pg.Task(ctx, r.prover()); tk.AgentSummary != "" {
			t.Fatalf("summary after run %d = %q, want none, so the next run starts a session", run, tk.AgentSummary)
		}
	}
	pod := r.cluster.created()[0]
	env := r.podEnv(pod)
	if budget, err := strconv.Atoi(env["PROOFS_BUDGET"]); env["MODE"] != "proofs" || err != nil || budget != 2100 {
		t.Errorf("the runner pod's MODE %q and PROOFS_BUDGET %q, want proofs and the gate's 2100 seconds", env["MODE"], env["PROOFS_BUDGET"])
	}
	var first, second []harness.Proof
	if len(r.worker.lists) != 2 || json.Unmarshal([]byte(r.worker.lists[0]), &first) != nil || json.Unmarshal([]byte(r.worker.lists[1]), &second) != nil ||
		len(first) != 5 || first[1].ID != "door" || first[4].ID != "holdout-4" || len(second) != 3 || second[0].ID != "door" || second[2].ID != "holdout-4" {
		t.Errorf("posted lists = %q, want the five entries, then the three sent back, the hold-out by its entry id", r.worker.lists)
	}

	r.cluster.script(runs(brokenRuns(t, runIDs...)))
	if got, want := r.file(filingOf(back...)), (factoryd.ProofsFiled{Filing: 3, Filed: back, Stored: 2}); !reflect.DeepEqual(got, want) {
		t.Fatalf("the third filing = %+v, want %+v", got, want)
	}
	if got := r.runFiled(); got != (activityio.FiledRun{}) {
		t.Fatalf("the third run = %+v, want it to store", got)
	}
	rows := r.filedRows()
	for _, tc := range []struct{ id, result, flag string }{
		{"size_bound", "failed", ""}, {"door", "passed", factoryd.ProofFlagUnrunnable}, {"reads_calm", "no artifact", factoryd.ProofFlagUnrunnable},
		{"pages_ok", "passed", ""}, {"key_log", "missing", factoryd.ProofFlagUnrunnable}} {
		if pp := rows[tc.id]; pp.State != gateresults.ProofStored || pp.Result != tc.result || pp.Flag != tc.flag {
			t.Errorf("%s stored as %s %q flagged %q, want %q flagged %q", tc.id, pp.State, pp.Result, pp.Flag, tc.result, tc.flag)
		}
	}
	if got := rows["key_log"].Output; got != buildOut {
		t.Errorf("key_log's output = %q, want the compiler's errors", got)
	}
	ran := r.ranAtMain()
	if len(ran) != 3 {
		t.Fatalf("runs at main on the timeline = %d, want 3", len(ran))
	}
	if got, want := filingJSON(t, ran[0].Detail["refusals"]), `["door: passed at main abcdef0","reads_calm: no artifact at main abcdef0","holdout-4: missing at main abcdef0"]`; got != want {
		t.Errorf("run 1's findings on the timeline = %s, want %s", got, want)
	}
	if got := filingJSON(t, ran[2].Detail["refusals"]); got != "[]" || ran[2].Detail["filing"] != float64(3) || ran[2].Detail["revision"] != float64(1) {
		t.Errorf("run 3 on the timeline = %s, want filing 3 of revision 1 with no finding", filingJSON(t, ran[2].Detail))
	}
	events, err := r.pg.TaskEventsOfKind(ctx, r.plan(), kernel.EventProofsStored, 10)
	if err != nil || len(events) != 2 {
		t.Fatalf("proofs_stored events = %d, %v, want run 1's and run 3's", len(events), err)
	}
	slices.SortFunc(events, func(a, b kernel.Event) int { return int(a.ID - b.ID) })
	if got := filingJSON(t, events[0].Detail["stored"]) + filingJSON(t, events[1].Detail["stored"]); got != `["size_bound","pages_ok"]["door","reads_calm","holdout-4"]` {
		t.Errorf("stored by the two events = %s, want size_bound and pages_ok, then the three sent back", got)
	}
}

// A run whose runner pod the cluster refuses runs no test: it answers
// why, counts no run and leaves the filing waiting, and the next run that
// starts is the filing's first.
func TestARunWhosePodDoesNotStartCountsNothing(t *testing.T) {
	r := newRig(t, false)
	r.filingSeed()
	r.file(filingValid())
	r.cluster.script(podScript{refuse: "exceeded quota: sandbox, requested: pods=1, used: pods=2, limited: pods=2"})
	if got, want := r.runFiled(), (activityio.FiledRun{NotStarted: "the cluster refused to create the runner pod (the namespace's quota or its permissions)"}); got != want {
		t.Fatalf("the refused run = %+v, want %+v", got, want)
	}
	if n := len(r.ranAtMain()); n != 0 {
		t.Fatalf("runs at main on the timeline = %d, want none", n)
	}
	if pp := r.filedRows()["door"]; pp.State != gateresults.ProofFiled || pp.Result != "" {
		t.Fatalf("door = %s %q, want filed with no result", pp.State, pp.Result)
	}
	r.cluster.script(runs(proofLines(filingRed(t, "size_bound", "TestSizeBound"), filingRed(t, "door", "TestDoor"),
		filingArtifact(t, "reads_calm", "TestReadsCalm", "reads_calm.html"), filingArtifact(t, "pages_ok", "TestPagesOk", "pages_ok"), filingRed(t, "holdout-4", "TestKeyLog"))))
	if got := r.runFiled(); got != (activityio.FiledRun{}) {
		t.Fatalf("the run that started = %+v, want it to store", got)
	}
	if ran := r.ranAtMain(); len(ran) != 1 || ran[0].Detail["run"] != float64(1) {
		t.Fatalf("runs at main on the timeline = %d, want one, run 1", len(ran))
	}
	if pp := r.filedRows()["door"]; pp.State != gateresults.ProofStored || pp.Result != gateresults.ProofFailed {
		t.Fatalf("door = %s %q, want stored failed", pp.State, pp.Result)
	}
}

type shapeCase struct {
	change  func([]factoryd.FiledProof) []factoryd.FiledProof
	refused string
	want    []string
}

// refuse is a change to filingValid that refuses the entry of proof
// refused with the findings want, "" for a change that refuses none.
func refuse(change func([]factoryd.FiledProof) []factoryd.FiledProof, refused string, want ...string) shapeCase {
	return shapeCase{change, refused, want}
}

// A filing whose plan closed before its run runs nothing: no pod, the rows
// stay as filed, and the prover's timeline says why none is stored.
func TestAFilingOfAPlanClosedBeforeItsRunRunsNothing(t *testing.T) {
	r := newRig(t, false)
	r.filingSeed()
	r.file(filingValid())
	if err := r.pg.EndClosed(context.Background(), r.plan(), []string{"running"}, "closed by sebastian"); err != nil {
		t.Fatal(err)
	}
	if got := r.runFiled(); got != (activityio.FiledRun{}) {
		t.Fatalf("the run = %+v, want nothing to run", got)
	}
	if n := len(r.cluster.created()); n != 0 || len(r.ranAtMain()) != 0 {
		t.Fatalf("pods %d, runs at main %d; want none", n, len(r.ranAtMain()))
	}
	if pp := r.filedRows()["door"]; pp.State != gateresults.ProofFiled || pp.Result != "" {
		t.Fatalf("door = %s %q, want filed with no result", pp.State, pp.Result)
	}
	if got := r.step(r.prover(), "proofs_not_stored")["reason"]; got != "plan "+r.plan()+" is closed" {
		t.Fatalf("proofs_not_stored reason = %v, want the plan's close", got)
	}
}

// nodes is a cluster of one node with memory GiB free of its 16.
type nodes struct{ memory int64 }

func (n nodes) NodeStorage(context.Context) ([]kube.NodeStorage, []kube.PodRequest, error) {
	return []kube.NodeStorage{{Name: "n1", Allocatable: 100 << 30, AllocatableCPU: 8000, AllocatableMemory: 16 << 30, RequestedMemory: (16 - n.memory) << 30}}, nil, nil
}

// A filing's run takes its runner pod's room as a session's pod does:
// with no node room for it the run creates no pod and fails as room lost,
// so the workflow waits for room again and counts no run; with room it
// runs on the node its room was taken on, n1.
func TestAFilingsRunWithNoRoomCreatesNoPodAndLosesItsRoom(t *testing.T) {
	r := newRig(t, false)
	r.filingSeed()
	r.file(filingValid())
	r.runner.Placer = &factoryd.Placer{Kube: nodes{memory: 2}, Repos: func(context.Context) ([]factoryd.CIRepo, error) { return nil, nil },
		Need: r.runner.TrackNeed, Namespace: r.runner.SessionNamespace}
	_, err := r.activity(context.Background(), stepnames.ActivityRunFiledProofs, r.prover(), true)
	var app *temporal.ApplicationError
	if !errors.As(err, &app) || app.Type() != sessionfacts.ErrRoomLost || !strings.Contains(app.Message(), "no node has 4Gi of memory free") {
		t.Fatalf("the run with no room = %v, want the room lost on 4Gi of memory", err)
	}
	if n := len(r.cluster.created()); n != 0 || len(r.ranAtMain()) != 0 {
		t.Fatalf("pods %d, runs at main %d; want none", n, len(r.ranAtMain()))
	}
	r.runner.Placer.Kube = nodes{memory: 8}
	r.cluster.script(runs(proofLines(filingRed(t, "size_bound", "TestSizeBound"), filingRed(t, "door", "TestDoor"),
		filingArtifact(t, "reads_calm", "TestReadsCalm", "reads_calm.html"), filingArtifact(t, "pages_ok", "TestPagesOk", "pages_ok"), filingRed(t, "holdout-4", "TestKeyLog"))))
	if got := r.runFiled(); got != (activityio.FiledRun{}) || len(r.cluster.created()) != 1 {
		t.Fatalf("the run with room = %+v with %d pods, want it to store on one pod", got, len(r.cluster.created()))
	}
	if aff, want := r.cluster.podSpec(r.cluster.created()[0])["affinity"], kube.PinnedTo("n1"); !reflect.DeepEqual(aff, want) {
		t.Fatalf("the runner pod's affinity = %v, want it pinned to n1", aff)
	}
}

// Each entry of a filing is checked for its shape on its own: a refused
// entry changes no row and names its proof among those still owed, and
// each other entry is filed for its run at main with no result. An empty
// filing files nothing and refuses nothing, and leaves every proof owed.
// No runner pod starts while the session lives. Each case files as a
// prover of its own.
func TestEachEntryOfAFilingIsCheckedForItsShapeOnItsOwn(t *testing.T) {
	const path = `file_proofs: size_bound: path `
	const noTest = "a test file the project's tools run, its name ending in _test.go, .test.ts or .spec.ts"
	const calmOK = "file_proofs: reads_calm: a judgement criterion names the file its test writes under CHECK_ARTIFACTS: reads_calm or reads_calm.<ext>"
	all := []string{"size_bound", "door", "reads_calm", "pages_ok", "key_log"}
	calm := func(artifact string) func([]factoryd.FiledProof) []factoryd.FiledProof {
		return func(f []factoryd.FiledProof) []factoryd.FiledProof { f[2].Artifact = artifact; return f }
	}
	cases := map[string]shapeCase{
		"an empty filing": refuse(func([]factoryd.FiledProof) []factoryd.FiledProof { return nil }, ""),
		"outside":         refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof { f[0].Path = "../x_test.go"; return f }, "size_bound", path+`"../x_test.go": a relative path inside the repository`),
		"a workflow": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof {
			f[0].Path = ".forgejo/workflows/x_test.go"
			return f
		}, "size_bound",
			path+`".forgejo/workflows/x_test.go": closed to agents, the template owns it`),
		"a shared path once cleaned": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof {
			f[4].Path = "proofs/x/../size_bound/size_bound_test.go"
			return f
		}, "key_log",
			`file_proofs: key_log: path "proofs/x/../size_bound/size_bound_test.go" is size_bound's too`),
		"two dots": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof { f[0].Path = ".."; return f }, "size_bound", path+`"..": `+noTest),
		"a file that is no test": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof {
			f[0].Path = "proofs/size_bound/notes.md"
			return f
		}, "size_bound",
			path+`"proofs/size_bound/notes.md": `+noTest),
		"a pattern for a name": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof { f[0].Name = "Test.*|TestOther"; return f }, "size_bound",
			`file_proofs: size_bound: name "Test.*|TestOther": a test's name of letters, digits, _ and the / of a subtest, such as TestSizeBound or TestSizeBound/over`),
		"a judgement's artifact left out": refuse(calm(""), "reads_calm", calmOK),
		"code of the size bound":          refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof { f[0].Code = strings.Repeat("a", 16<<10); return f }, ""),
		"code a byte past the size bound": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof {
			f[0].Code = strings.Repeat("a", 16<<10+1)
			return f
		}, "size_bound",
			`file_proofs: size_bound: path "proofs/size_bound/size_bound_test.go": the file is over 16384 bytes: split its test`),
		"no code, as from a path the sandbox could not read": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof { f[0].Code = ""; return f }, "size_bound",
			`file_proofs: size_bound: path "proofs/size_bound/size_bound_test.go" holds no readable file in your workspace: write the test there, then file again`),
		"an artifact with a digit in its extension": refuse(calm("reads_calm.mp4"), ""),
		"an artifact with an empty extension":       refuse(calm("reads_calm."), "reads_calm", calmOK),
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, false)
			r.filingSeed()
			entries := tc.change(filingValid())
			want := factoryd.ProofsFiled{Filing: 1, Findings: tc.want}
			for _, e := range entries {
				if e.Criterion != tc.refused {
					want.Filed = append(want.Filed, e.Criterion)
				}
			}
			for _, id := range all {
				if !slices.Contains(want.Filed, id) {
					want.Owed = append(want.Owed, id)
				}
			}
			got, err := r.runner.FileProofs(context.Background(), r.prover(), entries)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("filed = %+v, %v, want %+v", got, err, want)
			}
			rows := r.filedRows()
			for _, id := range all {
				pp, filed := rows[id], slices.Contains(want.Filed, id)
				if filed && (pp.State != gateresults.ProofFiled || pp.Result != "") || !filed && pp.State == gateresults.ProofFiled {
					t.Errorf("%s = %s %q, want it filed with no result: %t", id, pp.State, pp.Result, filed)
				}
			}
			if n := len(r.cluster.created()); n != 0 {
				t.Errorf("pods = %d, want none", n)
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
	want := factoryd.ProofsFiled{Filing: 1, Findings: []string{
		"file_proofs: key_log: name is empty",
		`file_proofs: size_bound: path "proofs/key_log/key_log_test.go" is key_log's too`,
		`file_proofs: size_bound: suite "-race": a package path such as ./proofs/size_bound`,
		"file_proofs: ghost is no criterion or extra promise of this plan"},
		Filed: []string{"door", "reads_calm", "pages_ok"}, Owed: []string{"size_bound", "key_log"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("filed = %+v, %v, want %+v", got, err, want)
	}
	events := r.filings()
	if len(events) != 1 {
		t.Fatalf("proofs_filed events = %d, want 1", len(events))
	}
	if got, want := filingJSON(t, events[0].Detail["refusals"]), `["file_proofs: holdout-4: name is empty","file_proofs: size_bound: path is holdout-4's too",`+
		`"file_proofs: size_bound: suite: a package path inside the repository","file_proofs: an entry names no criterion or extra promise of this plan"]`; got != want {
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
	want := factoryd.ProofsFiled{Filing: 1, Findings: []string{
		`file_proofs: key_log: suite "-race": a package path such as ./proofs/key_log`,
		`file_proofs: key_log: name "Test.*": ` + name,
		`file_proofs: door: suite "-race": a package path such as ./proofs/door`,
		`file_proofs: reads_calm: name "Test.*": ` + name},
		Filed: []string{"size_bound", "pages_ok"}, Owed: []string{"door", "reads_calm", "key_log"}}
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
	if got, err := r.runner.FileProofs(ctx, r.task, filingValid()); err != nil || !reflect.DeepEqual(got, factoryd.ProofsFiled{Findings: []string{"file_proofs: the task is no plan's prover"}, Gated: true}) {
		t.Errorf("a card filed = %+v, %v", got, err)
	}
	if err := r.pg.TransitionTask(ctx, r.prover(), []string{"running"}, "done"); err != nil {
		t.Fatal(err)
	}
	if got, err := r.runner.FileProofs(ctx, r.prover(), filingValid()); err != nil || !reflect.DeepEqual(got, factoryd.ProofsFiled{Findings: []string{"file_proofs: the task is done, not running: end the session"}, Gated: true}) {
		t.Errorf("a finished prover filed = %+v, %v", got, err)
	}

	r = newRig(t, false)
	r.filingSeed()
	if err := r.pg.EndClosed(ctx, r.plan(), []string{"running"}, "closed by sebastian"); err != nil {
		t.Fatal(err)
	}
	want := factoryd.ProofsFiled{Findings: []string{"file_proofs: plan " + r.plan() + " is closed, so no proof of it is filed: end the session"}, Gated: true}
	if got, err := r.runner.FileProofs(ctx, r.prover(), filingValid()); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("a closed plan's prover filed = %+v, %v, want %+v", got, err, want)
	}
	if n := len(r.filings()); n != 0 {
		t.Errorf("proofs_filed events = %d, want none", n)
	}
}

// The prover's guide lists the proofs the filing owes and no others: not a
// test criterion a card carries (it names its suite and its test), not an
// invariant.
func TestTheProversGuideListsExactlyTheProofsTheFilingOwes(t *testing.T) {
	p := filingPlan()
	p.Criteria = append(p.Criteria, plans.PlanCriterion{ID: "carried", Kind: plans.CriterionTest, Claim: "c", Inputs: "i", Expected: "e", Suite: "./internal/x", Name: "TestCarried"})
	var listed []string
	for _, line := range strings.Split(factoryd.ProverGuide(p, []gateresults.PlanProof{filingKeyLog()}, nil), "\n") {
		if id, _, ok := strings.Cut(strings.TrimPrefix(line, "- "), " ("); ok && strings.HasPrefix(line, "- ") {
			listed = append(listed, id)
		}
	}
	want := []string{"size_bound", "door", "reads_calm", "pages_ok", "key_log"}
	if !slices.Equal(listed, want) {
		t.Fatalf("the guide lists %v, want %v", listed, want)
	}
}
