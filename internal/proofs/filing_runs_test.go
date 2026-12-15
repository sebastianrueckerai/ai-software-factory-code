package proofs_test

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
)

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

// posts is how many lists the worker has been handed.
func (w *workerEndpoint) posts() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.lists)
}

// endPod is the cluster ending pod name: its log is whole, and it ran.
func (r *rig) endPod(name string) {
	r.t.Helper()
	r.cluster.api.Put(r.podPath(name), `{"metadata":{"name":"`+name+`"},"status":{"phase":"Succeeded"}}`)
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
		if rows := r.filedRows(); len(rows) != 1 || rows["key_log"].State != factoryd.ProofOkayed {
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
		if pp := rows[tc.id]; pp.State != factoryd.ProofFiled || pp.Result != tc.result || pp.Flag != tc.flag {
			t.Errorf("%s stored as %s %q flagged %q, want %q flagged %q", tc.id, pp.State, pp.Result, pp.Flag, tc.result, tc.flag)
		}
	}
	if got := rows["key_log"].Output; got != buildOut {
		t.Errorf("key_log's output = %q, want the compiler's errors", got)
	}
	refusals := r.filings()[0].Detail["refusals"]
	if got, want := filingJSON(t, refusals), `["file_proofs: door: passed at main abcdef0","file_proofs: reads_calm: no artifact at main abcdef0","file_proofs: holdout-4: missing at main abcdef0"]`; got != want {
		t.Errorf("filing 1's refusals on the timeline = %s, want %s", got, want)
	}
}

// A runner pod that ended before it reported every test counts no filing
// and files nothing: the refusal says how far it came.
func TestARunWhoseRunnerPodEndedEarlyCountsNoFiling(t *testing.T) {
	r := newRig(t, false)
	r.filingSeed()
	s := r.filingSession()
	defer s.end()
	lines := strings.Split(strings.TrimSpace(filingFit(t)), "\n")
	r.cluster.script(runs(strings.Join(lines[:len(lines)-2], "\n") + "\n"))
	answer := make(chan factoryd.ProofsFiled, 1)
	go func() { answer <- r.file(filingValid()) }()
	await(t, "the list posted to the runner pod", func() bool { return r.worker.posts() == 1 })
	r.endPod(r.runnerPods()[0])
	got := <-answer
	want := factoryd.ProofsFiled{Left: 3, Findings: []string{"file_proofs: the run at main did not finish: the runner pod ended before it reported every test (1 of 5 unreported). " +
		"This filing does not count: file it again."}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("filed = %+v, want %+v", got, want)
	}
	if n := len(r.filings()); n != 0 {
		t.Errorf("proofs_filed events = %d, want none", n)
	}
	if rows := r.filedRows(); len(rows) != 1 {
		t.Errorf("rows = %+v, want the okayed hold-out alone", rows)
	}
	r.cluster.script(runs(filingFit(t)))
	if got := r.file(filingValid()); !reflect.DeepEqual(got, factoryd.ProofsFiled{Filing: 1, Left: 2}) {
		t.Errorf("the next call = %+v, want it to be filing 1", got)
	}
}
