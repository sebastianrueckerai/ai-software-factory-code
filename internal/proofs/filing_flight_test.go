package proofs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
)

// fileCtx is file under ctx, whose end the call answers as still running.
func (r *rig) fileCtx(ctx context.Context, proofs []factoryd.FiledProof) factoryd.ProofsFiled {
	r.t.Helper()
	var got factoryd.ProofsFiled
	await(r.t, "the live session", func() bool {
		var err error
		if got, err = r.runner.FileProofs(ctx, r.prover(), proofs); err != nil {
			r.t.Fatal(err)
		}
		return len(got.Findings) != 1 || got.Findings[0] != noSession
	})
	return got
}

// A file_proofs call waits on its run at main. A call that ends first is
// told the run goes on, and a call with the same tests reattaches to it:
// one run, one filing.
func TestACallThatEndsBeforeItsRunIsToldTheRunGoesOnAndTheNextCallTakesItsAnswer(t *testing.T) {
	r := newRig(t, false)
	r.filingSeed()
	s := r.filingSession()
	defer s.end()
	r.worker.hold()
	r.cluster.script(runs(filingFit(t)))
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan factoryd.ProofsFiled, 1)
	go func() { first <- r.fileCtx(ctx, filingValid()) }()
	await(t, "the list posted to the runner pod", func() bool { return r.worker.posts() > 0 })
	cancel()
	if got, want := <-first, (factoryd.ProofsFiled{Filing: 1, Left: 3, Running: true}); !reflect.DeepEqual(got, want) {
		t.Fatalf("the call that ended = %+v, want %+v", got, want)
	}
	if n := len(r.filings()); n != 0 {
		t.Fatalf("proofs_filed events = %d while the run goes on, want none", n)
	}
	r.worker.release()
	if got := r.file(filingValid()); !reflect.DeepEqual(got, factoryd.ProofsFiled{Filing: 1, Left: 2}) {
		t.Fatalf("the call that reattached = %+v, want filing 1", got)
	}
	if pods, events := r.runnerPods(), r.filings(); len(pods) != 1 || len(events) != 1 {
		t.Fatalf("runner pods %v and events %d, want one run and one filing", pods, len(events))
	}
}

// A call with other tests ends the run in flight, which counts no filing,
// and files its own.
func TestACallWithOtherTestsEndsTheRunInFlightAndFilesItsOwn(t *testing.T) {
	r := newRig(t, false)
	r.filingSeed()
	s := r.filingSession()
	defer s.end()
	r.worker.hold()
	r.cluster.script(runs(filingFit(t)), runs(filingFit(t)))
	first := make(chan factoryd.ProofsFiled, 1)
	go func() { first <- r.file(filingValid()) }()
	await(t, "the list posted to the runner pod", func() bool { return r.worker.posts() > 0 })
	other := filingValid()
	other[0].Code = "package size_bound // other"
	second := make(chan factoryd.ProofsFiled, 1)
	go func() { second <- r.file(other) }()
	want := factoryd.ProofsFiled{Left: 3, Findings: []string{"file_proofs: a later call with other tests ended the run of these tests at main, so they are not filed"}}
	if got := <-first; !reflect.DeepEqual(got, want) {
		t.Fatalf("the call that was ended = %+v, want %+v", got, want)
	}
	r.worker.release()
	if got := <-second; !reflect.DeepEqual(got, factoryd.ProofsFiled{Filing: 1, Left: 2, Replaced: true}) {
		t.Fatalf("the call with other tests = %+v, want filing 1, replaced", got)
	}
	if events := r.filings(); len(events) != 1 || r.filedRows()["size_bound"].Code != other[0].Code {
		t.Fatalf("filings %d and size_bound's code %q, want the one filing with the other tests", len(events), r.filedRows()["size_bound"].Code)
	}
	if !r.deleted(r.runnerPods()[0]) {
		t.Errorf("the ended run's runner pod %s was not deleted", r.runnerPods()[0])
	}
}

// A session that ends during its filing's run at main files nothing, and
// its runner pod goes with it.
func TestASessionThatEndsDuringItsRunAtMainFilesNothing(t *testing.T) {
	r := newRig(t, false)
	r.filingSeed()
	s := r.filingSession()
	defer s.end()
	r.worker.hold()
	r.cluster.script(runs(filingFit(t)))
	got := make(chan factoryd.ProofsFiled, 1)
	go func() { got <- r.file(filingValid()) }()
	await(t, "the list posted to the runner pod", func() bool { return r.worker.posts() > 0 })
	s.end()
	if want := (factoryd.ProofsFiled{Findings: []string{"file_proofs: the session ended during the run at main, so nothing is filed"}}); !reflect.DeepEqual(<-got, want) {
		t.Fatalf("the call = want %+v", want)
	}
	if n := len(r.filings()); n != 0 {
		t.Errorf("proofs_filed events = %d, want none", n)
	}
	if rows := r.filedRows(); len(rows) != 1 {
		t.Errorf("rows = %+v, want the okayed hold-out alone", rows)
	}
	await(t, "the runner pod deleted", func() bool { return r.deleted(r.runnerPods()[0]) })
}

// A runner pod an earlier run left in the namespace is ended before the
// next run starts, so the namespace's quota holds room for one.
func TestARunnerPodAnEarlierRunLeftIsEndedBeforeTheNextRunStarts(t *testing.T) {
	r := newRig(t, false)
	r.filingSeed()
	s := r.filingSession()
	defer s.end()
	ns := "factory-agents-" + r.prover()
	left := map[string]any{"metadata": map[string]any{"labels": map[string]string{"factory.ai/task": r.prover()}}}
	if err := r.cluster.kube.CreatePod(context.Background(), ns, "repro-left", left); err != nil {
		t.Fatal(err)
	}
	r.cluster.script(runs(filingFit(t)))
	if got := r.file(filingValid()); !reflect.DeepEqual(got, factoryd.ProofsFiled{Filing: 1, Left: 2}) {
		t.Fatalf("filed = %+v, want filing 1", got)
	}
	if !r.deleted("repro-left") {
		t.Errorf("the earlier runner pod was not deleted: %v", r.cluster.created())
	}
}

// Three filings are the most. After the third the call names the last one
// that passed, or says none did.
func TestAFilingAfterTheThirdNamesNoFilingThatPassed(t *testing.T) {
	r := newRig(t, false)
	r.filingSeed()
	ghost := []factoryd.FiledProof{filingEntry("ghost", "TestGhost")}
	for i := 1; i <= 3; i++ {
		if got, err := r.runner.FileProofs(context.Background(), r.prover(), ghost); err != nil || got.Filing != i {
			t.Fatalf("refused filing %d = %+v, %v", i, got, err)
		}
	}
	got, err := r.runner.FileProofs(context.Background(), r.prover(), filingValid())
	want := factoryd.ProofsFiled{Filing: 3, Findings: []string{"file_proofs: the third filing was the last, and none passed: end the session"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("filed after the third = %+v, %v, want %+v", got, err, want)
	}
}

// The gateway's file_proofs call reaches the runner as filed, and its
// errors keep their status.
func TestTheProofsHandlerTakesTheGatewaysCall(t *testing.T) {
	r := newRig(t, false)
	r.filingSeed()
	s := r.filingSession()
	defer s.end()
	srv := httptest.NewServer(factoryd.ProofsFileHandler(r.runner))
	defer srv.Close()
	f := &gateway.Factoryd{BaseURL: srv.URL, HTTP: srv.Client()}
	var in []gateway.ProofIn
	for _, e := range filingValid() {
		in = append(in, gateway.ProofIn{Criterion: e.Criterion, Path: e.Path, Suite: e.Suite, Name: e.Name, Code: e.Code, Artifact: e.Artifact})
	}
	r.cluster.script(runs(filingFit(t)))
	var got gateway.ProofsFiled
	await(t, "the live session", func() bool {
		var err error
		if got, err = f.FileProofs(context.Background(), r.prover(), in); err != nil {
			t.Fatal(err)
		}
		return len(got.Findings) != 1 || got.Findings[0] != noSession
	})
	if !reflect.DeepEqual(got, gateway.ProofsFiled{Filing: 1, Left: 2, Findings: []string{}}) && !reflect.DeepEqual(got, gateway.ProofsFiled{Filing: 1, Left: 2}) {
		t.Fatalf("the gateway's call = %+v, want filing 1", got)
	}
	if rows := r.filedRows(); rows["size_bound"].State != factoryd.ProofFiled {
		t.Errorf("size_bound = %+v, want it filed", rows["size_bound"])
	}
	if _, err := f.FileProofs(context.Background(), "t-none", in); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("a task the store does not know = %v, want the 404", err)
	}
	post := func(body string) int {
		resp, err := http.Post(srv.URL, "application/json", bytes.NewReader([]byte(body)))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}
	if got := post("{"); got != http.StatusBadRequest {
		t.Errorf("a body that is no JSON = %d, want 400", got)
	}
	if got := post(`{"proofs":[]}`); got != http.StatusBadRequest {
		t.Errorf("a call with no task_id = %d, want 400", got)
	}
	b, _ := json.Marshal(map[string]any{"task_id": r.prover(), "proofs": []any{}})
	if got := post(string(b)); got != http.StatusOK {
		t.Errorf("an empty filing = %d, want 200", got)
	}
}

// The prover's session gets its guide: the spec, one line per criterion
// and hold-out, and the foundation's contracts, and no judgement prompt.
func TestTheProversSessionIsHandedTheCriteriaAndTheFoundation(t *testing.T) {
	r := newRig(t, false)
	r.filingSeed()
	s := r.filingSession()
	defer s.end()
	guide := r.podEnv(r.cluster.created()[0])["REPORT_GUIDE"]
	if !strings.HasPrefix(guide, "Spec: ") || strings.HasSuffix(guide, "\n") {
		t.Fatalf("guide = %q", guide)
	}
	for _, want := range []string{
		"Spec: Sizes over the bound are refused, and every key turn is logged.\nGlossary:\n- bound: the largest size a request may name\n",
		"- size_bound (test): claim of size_bound. Inputs: inputs of size_bound. Expected: expected of size_bound.\n",
		"- reads_calm (judgement): reads calm. The artifact shows: the page. Write it to $CHECK_ARTIFACTS/reads_calm.<ext>.\n",
		"- pages_ok (human): pages look right. The artifact shows: a screenshot of each page. Write it to $CHECK_ARTIFACTS/pages_ok.<ext>.\n",
		"- key_log (hold-out, kind test): Every key turn lands in the log. Inputs: three turns of key 7. Expected: three log rows.\n",
		"The foundation card base is on main. Its brief named the contracts every card builds on; read them there:\nLay out internal/server.New, ",
	} {
		if !strings.Contains(guide, want) {
			t.Errorf("guide lacks %q:\n%s", want, guide)
		}
	}
	for _, leak := range []string{"all_green", "Does the page read calm", "file_proofs"} {
		if strings.Contains(guide, leak) {
			t.Errorf("guide holds %q", leak)
		}
	}
}
