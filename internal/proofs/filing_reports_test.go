package proofs_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
)

// reportRun is a run of test entry id whose report file holds raw, gzipped.
func reportRun(t *testing.T, id, raw string) harness.ProofRun {
	return harness.ProofRun{ID: id, Started: true, Report: gz(t, raw)}
}

// outcomes are the filing's outcome of each entry the proofs_filed event names, by the criterion it logs.
func outcomes(t *testing.T, e factoryd.Event) map[string]string {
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
// cut off, over 32 MiB unzipped or not XML is no report.
func TestAFilingReadsEachReportByTheNameOfItsTest(t *testing.T) {
	readReports(t, 0, 3)
}

// A passed test beside a skipped subtest, a test the report lacks, a report past the cap, and one with no root element.
func TestAFilingReadsASubtestSkipAMissingTestAndAnOverlongReport(t *testing.T) {
	readReports(t, 3, 5)
}

func readReports(t *testing.T, from, to int) {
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
		{[]harness.ProofRun{reportRun(t, "size_bound", `<testsuites><testsuite name="a"><testsuite name="b"><testcase name="TestSizeBound"><failure message="F">x</failure></testcase></testsuite></testsuite></testsuites>`),
			reportRun(t, "door", "  \n"), {ID: "holdout-4", Started: true, Report: []byte("not gzip")}},
			map[string]string{"size_bound": "failed", "door": "no report", "holdout-4": "no report"}},
		{[]harness.ProofRun{reportRun(t, "size_bound", `<testsuite><testcase name="TestSizeBound/sub"><skipped message="s"></skipped></testcase><testcase name="TestSizeBound"><skipped message="s"/><failure message="F">x</failure></testcase></testsuite>`+"\nwrote report.xml <<<"),
			reportRun(t, "door", `<testsuites><testcase name="TestDoor">`), {ID: "holdout-4", Started: true, Report: full[:len(full)-4]}},
			map[string]string{"size_bound": "failed", "door": "no report", "holdout-4": "no report"}},
		{[]harness.ProofRun{reportRun(t, "size_bound", junit(`<testcase name="TestSizeBound/sub"><skipped message="s"></skipped></testcase><testcase name="TestSizeBound"></testcase>`)),
			reportRun(t, "door", junit(`<testcase name="TestOther"></testcase>`)), {ID: "holdout-4", Started: true, Report: gz(t, string(make([]byte, 32<<20+1)))}},
			map[string]string{"size_bound": "passed", "door": "missing", "holdout-4": "no report"}},
		{[]harness.ProofRun{reportRun(t, "size_bound", `<?xml version="1.0"?>`), reportRun(t, "door", "<!-- no test --><testsuites><testsuite></testsuite></testsuites>"),
			reportRun(t, "holdout-4", junit(`<testcase name="TestKeyLog"><failure message="Failed">boom</failure></testcase>`))},
			map[string]string{"size_bound": "no report", "door": "missing", "holdout-4": "failed"}},
	}
	for i, f := range all[from:to] {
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
