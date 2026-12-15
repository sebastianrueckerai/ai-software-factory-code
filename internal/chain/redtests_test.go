package chain_test

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
)

const factorydPkg = "github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// redRun is a red head whose check points at run 7 with jobs.
func redRun(t *testing.T, jobs ...forgetest.Job) *gateRig {
	t.Helper()
	r := newGateRig(t, false)
	r.status("failure", "pr / check (pull_request)", "/sf/repo/actions/runs/7/jobs/0")
	r.run(7, jobs...)
	return r
}

// red is a red job of attempt 1 with its log.
func red(id int64, name, status, log string) forgetest.Job {
	j := forgetest.Job{ID: id, Name: name, Status: status, Attempt: 1, Logs: map[string]string{}}
	if log != "" {
		j.Logs["1"] = log
	}
	return j
}

func entries(t *testing.T, spec factoryd.MergeSpec, more int, want ...factoryd.FailedTest) {
	t.Helper()
	if !reflect.DeepEqual(spec.FailedTests, want) || spec.FailedTestsMore != more {
		t.Fatalf("entries %+v (more %d), want %+v (more %d)", spec.FailedTests, spec.FailedTestsMore, want, more)
	}
}

// Every red job of the head is named: a test job by the test its log shows
// failing in its package, its subtest left under it and the timing off the
// package; a job with no go test output as such; a job whose log cannot be
// read as such. Job names go through the scrubber, and a green job is not
// named.
func TestTheMergeRequestNamesEveryRedJob(t *testing.T) {
	r := redRun(t,
		red(12, "check", "failure", fixture(t, "joblog-run3840-test.log")),
		red(21, "job-env-audit", "failure", logLines("credential-shaped variables: X_TOKEN")),
		red(22, "changes", "failure", ""),
		red(23, "deploy Authorization: Bearer abcdef0123456789abcdef0123456789", "failure", logLines("--- FAIL: TestDeploy (0.00s)", "FAIL\texample.com/deploy\t1s")),
		red(24, "lint", "success", logLines("--- FAIL: TestNotRed (0.00s)")))
	entries(t, r.requestApproval(true), 0,
		factoryd.FailedTest{Job: "check", Test: "TestInterimPushRefusesTooLargeWorkBeforeReadingIt", Package: factorydPkg, Kind: "failed"},
		factoryd.FailedTest{Job: "job-env-audit", Kind: "no test failure in its log"},
		factoryd.FailedTest{Job: "changes", Kind: "log not readable"},
		factoryd.FailedTest{Job: "deploy Authorization: Bearer [redacted]", Test: "TestDeploy", Package: "example.com/deploy", Kind: "failed"})
}

// go test's lines name the entries: each failing test in the package its
// FAIL line closes, a package that did not build or set up as "no test
// ran", a failing package without a failing test as "no test named". A
// test or package off the grammar of Go names is dropped, whatever text it
// carries, and a log that ends inside its package leaves that package
// empty.
func TestGoTestsLinesNameTheEntries(t *testing.T) {
	r := redRun(t,
		red(12, "check", "failure", logLines(
			"--- FAIL: TestRefusalNamesTheState (0.00s)",
			"    --- FAIL: TestRefusalNamesTheState/budget (0.00s)",
			"--- FAIL: TestProjectMetricsAnswers403ForNonWriter (0.01s)",
			"FAIL\texample.com/factory/internal/console\t8.213s",
			"FAIL\texample.com/factory/internal/gateway [build failed]",
			"FAIL\texample.com/factory/internal/store [setup failed]",
			"FAIL\texample.com/factory/internal/exits\t0.1s",
			"FAIL",
		)),
		red(13, "names", "failure", logLines(
			"--- FAIL: TestLeak/sk-abcdef0123456789abcdef (0.00s)",
			"--- FAIL: Test-Dash (0.00s)",
			"--- FAIL: TestKept (0.00s)",
			"FAIL\thttps://user:pass@host/factoryd\t3.1s",
			"--- FAIL: TestCut (0.00s)",
		)))
	entries(t, r.requestApproval(true), 0,
		factoryd.FailedTest{Job: "check", Test: "TestRefusalNamesTheState", Package: "example.com/factory/internal/console", Kind: "failed"},
		factoryd.FailedTest{Job: "check", Test: "TestProjectMetricsAnswers403ForNonWriter", Package: "example.com/factory/internal/console", Kind: "failed"},
		factoryd.FailedTest{Job: "check", Package: "example.com/factory/internal/gateway", Kind: "no test ran"},
		factoryd.FailedTest{Job: "check", Package: "example.com/factory/internal/store", Kind: "no test ran"},
		factoryd.FailedTest{Job: "check", Package: "example.com/factory/internal/exits", Kind: "no test named"},
		factoryd.FailedTest{Job: "names", Test: "TestKept", Kind: "failed"},
		factoryd.FailedTest{Job: "names", Test: "TestCut", Kind: "failed"})
}

// go test's own timeout names the tests it killed with its duration, their
// subtests folded in; a package that ran into it with no test named is
// timed out as a whole. A timeout a failing test's message echoes,
// indented, is no timeout of this job.
func TestGoTestsTimeoutNamesTheTestsItKilled(t *testing.T) {
	r := redRun(t,
		red(12, "check", "failure", fixture(t, "gotest-timeout.log")),
		red(13, "whole", "failure", logLines(
			"panic: test timed out after 10m0s",
			"FAIL\texample.com/w\t600.1s",
		)),
		red(14, "echo", "failure", logLines(
			"--- FAIL: TestEchoesASandboxTimeout (0.00s)",
			"    c_test.go:9: the sandbox said:",
			"        panic: test timed out after 10m0s",
			"        \trunning tests:",
			"        \t\tTestSandboxOnly (10m0s)",
			"FAIL\texample.com/c\t0.01s",
		)))
	entries(t, r.requestApproval(true), 0,
		factoryd.FailedTest{Job: "check", Test: "TestFailsFirst", Package: "example.com/to", Kind: "failed"},
		factoryd.FailedTest{Job: "check", Test: "TestSlow", Package: "example.com/to", Kind: "timed out after 1s"},
		factoryd.FailedTest{Job: "whole", Package: "example.com/w", Kind: "timed out after 10m0s"},
		factoryd.FailedTest{Job: "echo", Test: "TestEchoesASandboxTimeout", Package: "example.com/c", Kind: "failed"})
}

// A cancelled job is red like a failed one, with or without a log; a log
// longer than 8 MiB says so, the tests before the cut kept and none named
// from past it; a package that is a token is masked.
func TestCancelledCutAndTokenJobsAreNamed(t *testing.T) {
	big := logLines("--- FAIL: TestBeforeTheCut (0.00s)", "FAIL\texample.com/big\t1s") +
		strings.Repeat("2026-11-10T10:48:40.1723690Z "+strings.Repeat("x", 500)+"\n", (8<<20)/530+1) +
		logLines("--- FAIL: TestPastTheCut (0.00s)", "FAIL\texample.com/big\t1s")
	r := redRun(t,
		red(31, "build", "cancelled", logLines("Job cancelled")),
		red(32, "huge", "failure", big),
		red(33, "tok", "failure", logLines("--- FAIL: TestTok (0.00s)", "FAIL\tsk-abcdef0123456789abcdef0123456789")),
		red(34, "lost", "cancelled", ""))
	entries(t, r.requestApproval(true), 0,
		factoryd.FailedTest{Job: "build", Kind: "cancelled"},
		factoryd.FailedTest{Job: "huge", Test: "TestBeforeTheCut", Package: "example.com/big", Kind: "failed"},
		factoryd.FailedTest{Job: "huge", Kind: "its log is longer than 8 MiB; failures past that are not read"},
		factoryd.FailedTest{Job: "tok", Test: "TestTok", Package: "[redacted]", Kind: "failed"},
		factoryd.FailedTest{Job: "lost", Kind: "cancelled"})
}
