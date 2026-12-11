package proofs_test

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// filedRow is the row a filed entry leaves: the criterion's text, the
// entry's test, and the result of its run at main.
func filedRow(idx int, e factoryd.FiledProof, result, output string) factoryd.PlanProof {
	pp := factoryd.PlanProof{Idx: idx, Round: 1, ID: e.Criterion, Origin: factoryd.ProofOriginCriterion, Criterion: e.Criterion, State: factoryd.ProofFiled,
		Path: e.Path, Suite: e.Suite, Name: e.Name, Code: e.Code, Artifact: e.Artifact, Result: result, Output: output}
	switch e.Criterion {
	case "reads_calm":
		pp.Claim, pp.Inputs = "reads calm.", "the page"
	case "pages_ok":
		pp.Claim, pp.Inputs, pp.Expected = "pages look right", "the pages", "right"
	default:
		pp.Claim, pp.Inputs, pp.Expected = "claim of "+e.Criterion, "inputs of "+e.Criterion, "expected of "+e.Criterion
	}
	return pp
}

// An accepted filing replaces the earlier one in place; the filings are
// counted from the plan's proofs_filed events, so a runner built anew
// counts on.
func TestAFilingIsKeptInPlaceAndThreeFilingsAreTheMost(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, false)
	r.filingSeed()
	s := r.filingSession()
	defer s.end()
	if got := r.file(filingValid()[:3]); !reflect.DeepEqual(got, factoryd.ProofsFiled{Filing: 1, Left: 2, Findings: []string{"file_proofs: no proof for pages_ok", "file_proofs: no proof for key_log"}}) {
		t.Fatalf("call 1 = %+v", got)
	}
	if rows := r.filedRows(); len(rows) != 1 || rows["key_log"].State != factoryd.ProofOkayed {
		t.Fatalf("rows %+v after a filing of the wrong shape, want the okayed hold-out alone", rows)
	}
	r.cluster.script(runs(filingFit(t)))
	valid := filingValid()
	if got := r.file(valid); !reflect.DeepEqual(got, factoryd.ProofsFiled{Filing: 2, Left: 1}) {
		t.Fatalf("call 2 = %+v", got)
	}
	if pods := r.cluster.created(); len(pods) != 2 {
		t.Fatalf("pods = %v, want the session's and one runner pod", pods)
	}
	want := map[string]factoryd.PlanProof{
		"size_bound": filedRow(5, valid[0], "failed", redText),
		"door":       filedRow(6, valid[1], "failed", redText),
		"reads_calm": filedRow(7, valid[2], "passed", ""),
		"pages_ok":   filedRow(8, valid[3], "passed", ""),
		"key_log":    filingKeyLog(),
	}
	hold := want["key_log"]
	hold.State, hold.Path, hold.Suite, hold.Name, hold.Code, hold.Result, hold.Output = factoryd.ProofFiled, valid[4].Path, valid[4].Suite, valid[4].Name, valid[4].Code, "failed", redText
	want["key_log"] = hold
	if rows := r.filedRows(); !reflect.DeepEqual(rows, want) {
		t.Fatalf("rows after call 2 = %+v, want %+v", rows, want)
	}

	third := filingValid()
	third[0].Code = "package size_bound // v3"
	r.cluster.script(runs(filingFit(t)))
	if got := r.file(third); !reflect.DeepEqual(got, factoryd.ProofsFiled{Filing: 3, Left: 0}) {
		t.Fatalf("call 3 = %+v", got)
	}
	want["size_bound"] = filedRow(5, third[0], "failed", redText)
	if rows := r.filedRows(); !reflect.DeepEqual(rows, want) {
		t.Fatalf("rows after call 3 = %+v, want the first row replaced in place: %+v", rows, want)
	}

	r.build()
	got, err := r.runner.FileProofs(ctx, r.prover(), valid)
	if err != nil || !reflect.DeepEqual(got, factoryd.ProofsFiled{Filing: 3, Left: 0,
		Findings: []string{"file_proofs: the third filing was the last, and filing 3, the last that passed, stands: end the session"}}) {
		t.Fatalf("call 4 = %+v, %v", got, err)
	}
	if rows := r.filedRows(); !reflect.DeepEqual(rows, want) {
		t.Fatalf("rows after the cap = %+v, want them as they were", rows)
	}

	events := r.filings()
	if len(events) != 3 {
		t.Fatalf("proofs_filed events = %d, want three", len(events))
	}
	entry := func(id, name, outcome string) string {
		return fmt.Sprintf(`{"criterion":%q,"name":%q,"outcome":%q,"path":"proofs/%s/%s_test.go","suite":"./proofs/%s"}`, id, name, outcome, id, id, id)
	}
	wantJSON := `{"filing":2,"proofs":[` + entry("size_bound", "TestSizeBound", "failed") + `,` + entry("door", "TestDoor", "failed") + `,` +
		entry("reads_calm", "TestReadsCalm", "passed") + `,` + entry("pages_ok", "TestPagesOk", "passed") + `,{"criterion":"holdout-4","outcome":"failed"}],"prover":"` + r.prover() + `","refusals":[]}`
	if got := filingJSON(t, events[1].Detail); got != wantJSON {
		t.Errorf("filing 2 on the timeline = %s, want %s", got, wantJSON)
	}
	if got, want := filingJSON(t, events[0].Detail["refusals"]), `["file_proofs: no proof for pages_ok","file_proofs: no proof for holdout-4"]`; got != want {
		t.Errorf("filing 1's refusals = %s, want %s", got, want)
	}
}
