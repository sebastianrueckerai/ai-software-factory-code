package gates_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// g5Carry is a carried test criterion of suite and test name.
func g5Carry(id, suite, name string) plans.PlanCriterion { return carriedCriterion(id, suite, name) }

// A bare path is a directory of the repository, never a standard library package; a path that starts with a dash cannot pass for a flag.

// g5reading is one entry of the reading test: the criterion, what the pod reported of it, and the line and finding it leaves.
type g5reading struct {
	id, suite, name string
	run             *harness.ProofRun // nil: the pod reported nothing of the entry
	line            string
	met             bool
}

// The gate reads each run by its report: only a pass meets its criterion; the line is the outcome and its evidence in one line of at
// most 200 characters, cut on a character boundary.
func TestTheGateReadsEachRunByItsReportAndOnlyAPassMeetsItsCriterion(t *testing.T) {
	broken := proofGzip(t, proofJunit(`<testcase classname="" name="TestMain"><failure message="Failed">FAIL&#x9;x/b [build failed]&#xA;</failure></testcase>`))
	start := "pg-test.sh: postgres (PostgreSQL) 17.6 on /tmp/tmp.k3Jq\n" +
		"go: downloading gotest.tools/gotestsum v1.13.0\n" +
		"go: downloading github.com/dnephin/pflag v1.0.7\n"
	summary := start + "✖  x/b\n\n=== Failed\n=== FAIL: x/b  (0.00s)\nFAIL\tx/b [build failed]\n\n=== Errors\n" +
		"b/b_test.go:5:32: undefined: Door\nb/b_test.go:6:2: undefined: Lock\n\n\nDONE 0 tests, 1 failure, 1 error in 0.000s\n"
	plain := start + "# x/b [x/b.test]\nb/b_test.go:5:32: undefined: Door\nFAIL\tx/b [build failed]\n"
	busy := "another bash check (pid 7) runs in this checkout: wait for it to end, then run this one again"
	var many []string
	for i := range 22 {
		many = append(many, fmt.Sprintf("b/b.go:%d:1: undefined: x%d", i+1, i))
	}
	long := start + "=== Errors\n" + strings.Join(many, "\n") + "\n\nDONE 0 tests, 1 error in 0.000s\n"
	pass := proofGzip(t, proofJunit(`<testcase name="TestPass"></testcase>`))
	reading := []g5reading{
		{"t_pass", "p", "TestPass", &harness.ProofRun{Started: true, Report: pass}, "criterion t_pass: TestPass in ./p passed", true},
		{"t_fail", "p", "TestFail", &harness.ProofRun{Started: true, Exit: 1, Report: proofGzip(t, proofJunit(`<testcase name="TestFail"><failure message="Failed">=== RUN   TestFail&#xA;    p_test.go:9: want 3, got 2&#xA;--- FAIL: TestFail (0.00s)</failure></testcase>`))},
			"criterion t_fail: TestFail in ./p failed: Failed === RUN TestFail p_test.go:9: want 3, got 2 --- FAIL: TestFail (0.00s)", false},
		{"t_missing", "p", "TestMissing", &harness.ProofRun{Started: true, Exit: 1, Report: pass}, "criterion t_missing: no test TestMissing in ./p", false},
		{"t_gomod", "p", "TestGoMod", &harness.ProofRun{Started: true, Exit: 1, Report: proofGzip(t, `<testsuites tests="0" failures="0" errors="2" time="0.004857"></testsuites>`),
			Output: "=== Errors\ngo: errors parsing go.mod:\ngo.mod:3: unknown directive: bogus\n\nDONE 0 tests, 2 errors in 0.003s\n"},
			"criterion t_gomod: no test TestGoMod in ./p: the run itself failed: its report counts 2 errors go: errors parsing go.mod: go.mod:3: unknown directive: bogus", false},
		{"t_late", "p", "TestLate", &harness.ProofRun{Started: true, TimedOut: true, Exit: -1, Report: proofGzip(t, `<testsuites tests="0" failures="0" errors="0"></testsuites>`)},
			"criterion t_late: no test TestLate in ./p: the run ran out of time", false},
		{"t_sub", "p", "TestStore/keeps_order", &harness.ProofRun{Started: true, Report: proofGzip(t, proofJunit(`<testcase name="TestStore"><skipped message="store_test.go:3: no database"></skipped></testcase>`))},
			"criterion t_sub: TestStore/keeps_order in ./p skipped: store_test.go:3: no database", false},
		{"t_skip", "p", "TestSkip", &harness.ProofRun{Started: true, Report: proofGzip(t, proofJunit(`<testcase name="TestSkip"><skipped message="p_test.go:31: FACTORYD_TEST_DATABASE_URL not set"></skipped></testcase>`))},
			"criterion t_skip: TestSkip in ./p skipped: p_test.go:31: FACTORYD_TEST_DATABASE_URL not set", false},
		{"t_noreport", "p", "TestNoReport", &harness.ProofRun{Started: true, Exit: 1}, "criterion t_noreport: TestNoReport in ./p: check test wrote no report (exit 1)", false},
		{"t_busy", "p", "TestBusy", &harness.ProofRun{Started: true, Exit: 1, Output: "go: downloading x\n" + busy + "\n"},
			"criterion t_busy: TestBusy in ./p: check test wrote no report (exit 1): " + busy, false},
		{"t_exit", "p", "TestExit", &harness.ProofRun{Exit: -1}, "criterion t_exit: TestExit in ./p: check test wrote no report (exit -1)", false},
		{"t_lost", "p", "TestLost", nil, "criterion t_lost: TestLost in ./p: the run reported nothing for this entry", false},
		{"t_long", "p", "TestLong", &harness.ProofRun{Started: true, Exit: 1, Report: proofGzip(t, proofJunit(`<testcase name="TestLong"><failure message="Failed">`+strings.Repeat("a", 250)+`</failure></testcase>`))},
			"criterion t_long: TestLong in ./p failed: Failed " + strings.Repeat("a", 193) + "...", false},
		{"t_utf", "p", "TestUtf", &harness.ProofRun{Started: true, Exit: 1, Report: proofGzip(t, proofJunit(`<testcase name="TestUtf"><failure message="`+"a"+strings.Repeat("é", 150)+`"></failure></testcase>`))},
			"criterion t_utf: TestUtf in ./p failed: a" + strings.Repeat("é", 99) + "...", false},
		{"b_summary", "b", "TestB", &harness.ProofRun{Started: true, Exit: 1, Report: broken, Output: summary},
			"criterion b_summary: no test TestB in ./b: Failed FAIL x/b [build failed] b/b_test.go:5:32: undefined: Door b/b_test.go:6:2: undefined: Lock", false},
		{"b_plain", "b", "TestB", &harness.ProofRun{Started: true, Exit: 1, Report: broken, Output: plain},
			"criterion b_plain: no test TestB in ./b: Failed FAIL x/b [build failed] # x/b [x/b.test] b/b_test.go:5:32: undefined: Door FAIL x/b [build failed]", false},
		{"b_long", "b", "TestB", &harness.ProofRun{Started: true, Exit: 1, Report: broken, Output: long}, "", false},
		{"b_bare", "b", "TestB", &harness.ProofRun{Started: true, Exit: 1, Report: broken}, "criterion b_bare: no test TestB in ./b: Failed FAIL x/b [build failed]", false},
	}
	var criteria []plans.PlanCriterion
	var runs []harness.ProofRun
	for _, rd := range reading {
		criteria = append(criteria, g5Carry(rd.id, rd.suite, rd.name))
		if rd.run != nil {
			run := *rd.run
			run.ID = rd.id
			runs = append(runs, run)
		}
	}
	r := newGateRig(t, gateRigCriteria(criteria...))
	r.cluster.script(podRuns(proofLog(runs...)))
	res, err := r.gate()
	if err != nil {
		t.Fatal(err)
	}
	proofs := r.g5proofsOf()
	if len(proofs) != len(reading) {
		t.Fatalf("proofs = %v, want one per criterion", proofs)
	}
	rows := r.verdicts("t1")
	var wantFindings []string
	met := 0
	for i, rd := range reading {
		line := rd.line
		if rd.id == "b_long" {
			evidence := strings.Join(strings.Fields("Failed\nFAIL\tx/b [build failed]\n"+strings.Join(many[:20], "\n")), " ")
			line = "criterion b_long: no test TestB in ./b: " + evidence[:200] + "..."
			if got := proofs[i]["message"]; got != "Failed\nFAIL\tx/b [build failed]\n"+strings.Join(many[:20], "\n") {
				t.Errorf("b_long's message = %q, want the first 20 compiler lines", got)
			}
		}
		if proofs[i]["line"] != line || proofs[i]["met"] != rd.met {
			t.Errorf("proof %s = %v, want line %q met %v", rd.id, proofs[i], line, rd.met)
		}
		i2 := slices.IndexFunc(rows, func(v gateresults.CriterionVerdict) bool { return v.Criterion == rd.id })
		verdict := "unmet"
		if rd.met {
			verdict, met = "met", met+1
		} else {
			finding := line
			if rd.id == "t_missing" {
				finding += ". The runner of this suite found no test of that name. " +
					"Write a test with exactly the name TestMissing where the runner of ./p finds it, to the criterion's inputs and expected numbers, and make it pass. " +
					"If that runner can never find such a name there, the criterion is at fault and not your work: say so with `escalate`, and the card's judge can send the plan back to the planner.\n" +
					"The criterion: claim of t_missing. Inputs: inputs of t_missing. Expected: expected of t_missing."
			}
			if got := proofs[i]["not_found"] == true; got != (rd.id == "t_missing") {
				t.Errorf("proof %s not_found = %v", rd.id, got)
			}
			wantFindings = append(wantFindings, finding)
		}
		if i2 < 0 {
			t.Errorf("row %s is missing", rd.id)
		} else if rows[i2].Verdict != verdict || rows[i2].Evidence != line {
			t.Errorf("row %s = %+v, want %s on %q", rd.id, rows[i2], verdict, line)
		}
	}
	if !slices.Equal(res.Findings, wantFindings) || len(res.Card) != 0 {
		t.Fatalf("findings =\n%q\nwant\n%q", res.Findings, wantFindings)
	}
	if c := r.comments(); len(c) != 1 || !strings.Contains(c[0], fmt.Sprintf("%d of %d criteria met", met, len(reading))) {
		t.Fatalf("comments = %q", c)
	}
}
